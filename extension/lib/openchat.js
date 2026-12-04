// "Ouvrir dans ChatGPT": fetches every cart photo, opens a new chatgpt.com
// tab, has the content script attach the photos, then removes the photos sent
// from the cart (photos added meanwhile stay). Pure:
// the API and the tab operations are injected (background.js gives the
// browser ones), so it runs under node --test.

import { errorMessage } from "./api.js";

export const CHATGPT_URL = "https://chatgpt.com/";

/** Host permission needed to inject the content script into ChatGPT. */
export const CHATGPT_ORIGINS = { origins: ["https://chatgpt.com/*"] };

/**
 * True once a tab has finished loading ChatGPT itself. A new tab first
 * reports status "complete" for about:blank, before navigating: injecting
 * then fails with "Missing host permission for the tab".
 */
export function isChatGPTLoaded(tab) {
  return tab?.status === "complete" && typeof tab.url === "string" && tab.url.startsWith(CHATGPT_URL);
}
/** ChatGPT's per-image limit (the service's MaxSendBytes). */
export const MAX_PHOTO_BYTES = 20 * 1024 * 1024;
/** Cart size assumed when the service does not give it. */
const DEFAULT_CART_MAX = 10;

/** Largest total accepted for a cart: one full-size photo per slot. */
export function maxTotalBytes(cart) {
  const max = Number.isInteger(cart?.max) && cart.max > 0 ? cart.max : DEFAULT_CART_MAX;
  return max * MAX_PHOTO_BYTES;
}

/** French text for a cart over its total size limit (in bytes). */
export function tooLargeMessage(limit) {
  return `Photos trop volumineuses (${Math.round(limit / (1024 * 1024))} Mo max au total)`;
}

export const MESSAGES = {
  busy: "Ouverture déjà en cours",
  empty: "Panier vide",
  attachFailed: "Impossible de joindre les photos dans ChatGPT (page modifiée ?)",
  noPermission: "Autorise l'extension à accéder à chatgpt.com pour pouvoir y joindre les photos.",
  notCleared: "Photos jointes, mais elles n'ont pas pu être retirées du panier",
};

const EXT = { "image/jpeg": "jpg", "image/png": "png", "image/webp": "webp", "image/gif": "gif" };

/** Makes names unique: "a.jpg", "a.jpg" → "a.jpg", "a (2).jpg". */
export function uniqueNames(names) {
  const seen = new Set();
  return names.map((name) => {
    let candidate = name;
    const dot = name.lastIndexOf(".");
    const [stem, ext] = dot > 0 ? [name.slice(0, dot), name.slice(dot)] : [name, ""];
    for (let n = 2; seen.has(candidate.toLowerCase()); n++) candidate = `${stem} (${n})${ext}`;
    seen.add(candidate.toLowerCase());
    return candidate;
  });
}

/** French text for a failed cart photo (index is 1-based). */
export function itemErrorMessage(index, err) {
  if (err?.code === "no_fullsize") return `Photo ${index} non convertible (format ou taille)`;
  if (err?.code === "not_found") return `Photo ${index} introuvable`;
  return errorMessage(err);
}

function failure(code, message, status = 0) {
  return { ok: false, error: { status, code }, message };
}

/**
 * createOpener({api, openTab, attach, notify}) → {open, busy}
 *   api: {cart(), fileBlob(path) → {type, bytes, name}, removeFromCart(id)}
 *   openTab(url) → tabId once the page has loaded (rejects otherwise)
 *   attach(tabId, files: [{name, type, bytes}]) → {ok, error?}
 *   notify(step): "prepare" | "open" | "attach" | "done" (progress for the UI)
 *   toError(err) → {status, code} (API errors as the sidebar knows them)
 * open() never rejects; it resolves
 *   {ok:true, warning?} or {ok:false, error:{status, code}, message}.
 * The items sent are removed from the cart (one idempotent DELETE each) only
 * once the content script confirmed the attachment; items added to the cart
 * meanwhile are kept.
 * One operation at a time: a second open() meanwhile answers "busy".
 */
const defaultToError = (err) => ({ status: err?.status ?? 0, code: err?.code || "error" });

export function createOpener({ api, openTab, attach, notify = () => {}, toError = defaultToError }) {
  let running = false;

  async function run() {
    notify("prepare");
    let cart;
    try {
      cart = await api.cart();
    } catch (err) {
      const e = toError(err);
      return failure(e.code, errorMessage(e), e.status);
    }
    const items = cart?.items || [];
    if (items.length === 0) return failure("empty", MESSAGES.empty);

    // Every photo is fetched before ChatGPT is opened: nothing half-sent.
    const files = [];
    const limit = maxTotalBytes(cart);
    let total = 0;
    for (const [i, item] of items.entries()) {
      let file;
      try {
        file = await api.fileBlob(item.fileUrl);
      } catch (err) {
        const e = toError(err);
        return failure(e.code, itemErrorMessage(i + 1, e), e.status);
      }
      total += file.bytes.byteLength;
      if (total > limit) return failure("too_large", tooLargeMessage(limit));
      const type = file.type || "image/jpeg";
      files.push({ name: file.name || `photo-${i + 1}.${EXT[type] || "jpg"}`, type, bytes: file.bytes });
    }
    uniqueNames(files.map((f) => f.name)).forEach((name, i) => (files[i].name = name));

    notify("open");
    let res;
    try {
      const tabId = await openTab(CHATGPT_URL);
      notify("attach");
      res = await attach(tabId, files);
    } catch (err) {
      res = { ok: false, error: String(err?.message || err) };
    }
    if (!res?.ok) {
      console.warn("chatgpt-agent: attach failed", res?.error, res?.diag);
      const code = typeof res?.error === "string" ? res.error : "attach_failed";
      // The code and the page description go into the message so a failure
      // in the field can be reported as is (nothing personal in them).
      const detail = [code, typeof res?.diag === "string" ? res.diag : ""].filter(Boolean).join(" · ");
      return failure(code, `${MESSAGES.attachFailed} [${detail}]`);
    }

    const removed = await Promise.allSettled(items.map((item) => api.removeFromCart(item.id)));
    const failed = removed.filter((r) => r.status === "rejected");
    if (failed.length > 0) {
      console.warn("chatgpt-agent: removeFromCart", failed.map((r) => r.reason));
      return { ok: true, warning: MESSAGES.notCleared };
    }
    return { ok: true };
  }

  return {
    busy: () => running,
    async open() {
      if (running) return failure("busy", MESSAGES.busy);
      running = true;
      try {
        return await run();
      } finally {
        running = false;
        notify("done");
      }
    },
  };
}
