// Client for the chatgpt-agent service API. Pure: fetch and the token source
// are injected, so it runs in the background script and under node --test.

/** Error answered by the service (or a network failure: status 0, code "network"). */
export class ApiError extends Error {
  constructor(status, code, reason) {
    super(reason ? `${code} (${reason})` : code);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    if (reason) this.reason = reason;
  }
}

/** Delay before reconnecting the event stream. */
export const EVENTS_RETRY_MS = 3000;

const enc = encodeURIComponent;

/**
 * Incremental Server-Sent Events parser. push() takes decoded text chunks;
 * onEvent(event, data) is called for each complete frame with data. Comments
 * (": ping") and frames without data are ignored.
 */
export function createSseParser(onEvent) {
  let buf = "";
  let event = "";
  let data = [];

  function line(l) {
    if (l === "") {
      if (data.length > 0) onEvent(event || "message", data.join("\n"));
      event = "";
      data = [];
      return;
    }
    if (l.startsWith(":")) return;
    const i = l.indexOf(":");
    const field = i < 0 ? l : l.slice(0, i);
    let value = i < 0 ? "" : l.slice(i + 1);
    if (value.startsWith(" ")) value = value.slice(1);
    if (field === "event") event = value;
    else if (field === "data") data.push(value);
  }

  return {
    push(chunk) {
      buf += chunk;
      for (;;) {
        const m = /\r\n|\r|\n/.exec(buf);
        // A trailing "\r" may be the first half of "\r\n": wait for more.
        if (!m || (m[0] === "\r" && m.index === buf.length - 1)) break;
        line(buf.slice(0, m.index));
        buf = buf.slice(m.index + m[0].length);
      }
    },
  };
}

function isApiPath(path) {
  if (typeof path !== "string" || !path.startsWith("/api/")) return false;
  // No scheme-relative URL, no dot segments, no backslash tricks.
  return !/(^|\/)\.\.?(\/|$)|\\|\/\//.test(path) && !/%2e/i.test(path);
}

function safeName(name) {
  // Last path segment, no control characters.
  const clean = name.replace(/[\u0000-\u001f\u007f]/g, "").replace(/\\/g, "/");
  const base = clean.slice(clean.lastIndexOf("/") + 1).trim();
  return base === "." || base === ".." ? "" : base;
}

/**
 * File name from a Content-Disposition header ("" when absent). Handles the
 * forms Go's mime.FormatMediaType writes: filename=token, filename="quoted"
 * and RFC 5987 filename*=utf-8''percent-encoded (preferred when present).
 */
export function filenameFromDisposition(header) {
  if (typeof header !== "string") return "";
  const ext = /;\s*filename\*\s*=\s*([^']*)'[^']*'([^;\s]+)/i.exec(header);
  if (ext && /^utf-8$/i.test(ext[1])) {
    try {
      const n = safeName(decodeURIComponent(ext[2]));
      if (n) return n;
    } catch {
      // malformed percent-encoding: try filename=
    }
  }
  const m = /;\s*filename\s*=\s*(?:"((?:[^"\\]|\\.)*)"|([^;\s]+))/i.exec(header);
  if (!m) return "";
  return safeName(m[1] !== undefined ? m[1].replace(/\\(.)/g, "$1") : m[2]);
}

function defaultSleep(ms, signal) {
  return new Promise((resolve) => {
    const t = setTimeout(resolve, ms);
    signal?.addEventListener(
      "abort",
      () => {
        clearTimeout(t);
        resolve();
      },
      { once: true },
    );
  });
}

/**
 * createApi({baseUrl, getToken, fetch}): every method resolves with the
 * decoded JSON (or undefined for 204) and rejects with ApiError.
 */
export function createApi({ baseUrl, getToken, fetch }) {
  async function send(method, path, { body, signal, headers: extra } = {}) {
    const token = await getToken();
    const headers = new Headers(extra);
    headers.set("Authorization", `Bearer ${token}`);
    const init = { method, headers, signal };
    if (body !== undefined) {
      headers.set("Content-Type", "application/json");
      init.body = JSON.stringify(body);
    }
    let res;
    try {
      res = await fetch(baseUrl + path, init);
    } catch (err) {
      if (err?.name === "AbortError") throw err;
      throw new ApiError(0, "network");
    }
    if (!res.ok) {
      let code = `http_${res.status}`;
      let reason;
      try {
        const j = await res.json();
        if (j && typeof j.error === "string") code = j.error;
        if (j && typeof j.reason === "string") reason = j.reason;
      } catch {
        // non-JSON error body (proxy page…): keep http_<status>
      }
      throw new ApiError(res.status, code, reason);
    }
    return res;
  }

  async function json(method, path, body) {
    const res = await send(method, path, { body });
    if (res.status === 204) return undefined;
    const text = await res.text();
    return text ? JSON.parse(text) : undefined;
  }

  /** GET an API file: {type, bytes: ArrayBuffer, name} (name may be ""). */
  async function fileBlob(path) {
    if (!isApiPath(path)) throw new Error(`invalid API path: ${path}`);
    const res = await send("GET", path);
    const type = (res.headers.get("Content-Type") || "").split(";")[0].trim().toLowerCase();
    const name = filenameFromDisposition(res.headers.get("Content-Disposition"));
    return { type, bytes: await res.arrayBuffer(), name };
  }

  /**
   * Reads /api/events until signal aborts, reconnecting EVENTS_RETRY_MS after
   * each end or error. onEvent(kind, data) gets parsed JSON; opts.onOpen() is
   * called on every (re)connection — the service then sends the current
   * "cart" and "phone" views first; opts.onError(err) on failures. When
   * onError returns a promise (a token refresh), the next attempt waits for it.
   */
  async function events(onEvent, signal, { onOpen, onError, sleep = defaultSleep } = {}) {
    while (!signal?.aborted) {
      try {
        const res = await send("GET", "/api/events", { signal, headers: { Accept: "text/event-stream" } });
        onOpen?.();
        const parser = createSseParser((kind, data) => {
          let parsed;
          try {
            parsed = JSON.parse(data);
          } catch {
            return;
          }
          onEvent(kind, parsed);
        });
        const reader = res.body.getReader();
        const decoder = new TextDecoder();
        try {
          for (;;) {
            const { done, value } = await reader.read();
            if (done) break;
            parser.push(decoder.decode(value, { stream: true }));
            if (signal?.aborted) break;
          }
          // Flush a multi-byte character split at the very end of the stream.
          if (!signal?.aborted) parser.push(decoder.decode());
        } finally {
          reader.cancel().catch(() => {});
        }
      } catch (err) {
        if (signal?.aborted) break;
        try {
          await onError?.(err);
        } catch (e) {
          console.warn("chatgpt-agent: events onError", e);
        }
      }
      if (signal?.aborted) break;
      await sleep(EVENTS_RETRY_MS, signal);
    }
  }

  const p = (path, id) => `${path}/${enc(id)}`;

  return {
    immichPeople: (page = 1) => json("GET", `/api/immich/people?page=${enc(page)}`),
    searchImmichPeople: (q) => json("GET", `/api/immich/people/search?q=${enc(q)}`),
    people: () => json("GET", "/api/people"),
    addPerson: (immichId, name) => json("POST", "/api/people", { immichId, name }),
    removePerson: (id) => json("DELETE", p("/api/people", id)),
    personAssets: (id, page = 1) => json("GET", `${p("/api/people", id)}/assets?page=${enc(page)}`),
    saved: (personId) => json("GET", `${p("/api/people", personId)}/saved`),
    save: (personId, assetId) => json("PUT", `${p("/api/people", personId)}/saved/${enc(assetId)}`),
    unsave: (personId, assetId) => json("DELETE", `${p("/api/people", personId)}/saved/${enc(assetId)}`),
    cart: () => json("GET", "/api/cart"),
    addToCart: (kind, ref) => json("POST", "/api/cart", { kind, ref }),
    removeFromCart: (id) => json("DELETE", p("/api/cart", id)),
    clearCart: () => json("DELETE", "/api/cart"),
    phone: () => json("GET", "/api/phone"),
    deletePhone: (id) => json("DELETE", p("/api/phone", id)),
    uploadToken: () => json("POST", "/api/upload-tokens"),
    personThumbnail: (id) => fileBlob(`${p("/api/immich/people", id)}/thumbnail`),
    assetThumbnail: (id) => fileBlob(`${p("/api/assets", id)}/thumbnail`),
    fileBlob,
    events,
  };
}

const MESSAGES = {
  immich_unavailable: "Immich injoignable",
  unauthorized: "Reconnecte-toi",
  signed_out: "Reconnecte-toi",
  forbidden: "Accès refusé",
  cart_full: "Panier plein",
  no_fullsize: "Photo non convertible",
  not_found: "Introuvable",
  network: "Service injoignable",
};

/** French text for an error ({status, code} or ApiError) shown in the sidebar. */
export function errorMessage(err) {
  if (!err) return "Erreur";
  if (err.status === 401) return MESSAGES.unauthorized;
  if (MESSAGES[err.code]) return MESSAGES[err.code];
  return `Erreur (${err.code || err.message || "inconnue"})`;
}
