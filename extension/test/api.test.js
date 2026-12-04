import { test } from "node:test";
import assert from "node:assert/strict";
import { createApi, ApiError, createSseParser, errorMessage, filenameFromDisposition } from "../lib/api.js";

function jsonResponse(status, body) {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function recorder(respond) {
  const calls = [];
  const fetch = async (url, init = {}) => {
    calls.push({ url, init });
    return respond(url, init);
  };
  return { calls, fetch };
}

const base = "https://svc.example";

test("requests carry Authorization: Bearer <token>", async () => {
  const { calls, fetch } = recorder(() => jsonResponse(200, []));
  const api = createApi({ baseUrl: base, getToken: async () => "t", fetch });
  await api.people();
  assert.equal(calls[0].url, base + "/api/people");
  assert.equal(new Headers(calls[0].init.headers).get("Authorization"), "Bearer t");
});

test("routes and bodies match the server API", async () => {
  const { calls, fetch } = recorder((url, init) => {
    if (init.method === "DELETE" || init.method === "PUT") return new Response(null, { status: 204 });
    return jsonResponse(200, {});
  });
  const api = createApi({ baseUrl: base, getToken: async () => "t", fetch });
  await api.immichPeople(2);
  await api.searchImmichPeople("Hélène & co");
  await api.addPerson("p1", "Marie");
  await api.removePerson("p1");
  await api.personAssets("p1", 3);
  await api.saved("p1");
  await api.save("p1", "a1");
  await api.unsave("p1", "a1");
  await api.cart();
  await api.addToCart("immich", "a1");
  await api.removeFromCart(7);
  await api.clearCart();
  await api.phone();
  await api.deletePhone("ph1");
  await api.uploadToken();
  const got = calls.map((c) => `${c.init.method || "GET"} ${c.url.slice(base.length)}`);
  assert.deepEqual(got, [
    "GET /api/immich/people?page=2",
    "GET /api/immich/people/search?q=H%C3%A9l%C3%A8ne%20%26%20co",
    "POST /api/people",
    "DELETE /api/people/p1",
    "GET /api/people/p1/assets?page=3",
    "GET /api/people/p1/saved",
    "PUT /api/people/p1/saved/a1",
    "DELETE /api/people/p1/saved/a1",
    "GET /api/cart",
    "POST /api/cart",
    "DELETE /api/cart/7",
    "DELETE /api/cart",
    "GET /api/phone",
    "DELETE /api/phone/ph1",
    "POST /api/upload-tokens",
  ]);
  assert.deepEqual(JSON.parse(calls[2].init.body), { immichId: "p1", name: "Marie" });
  assert.deepEqual(JSON.parse(calls[9].init.body), { kind: "immich", ref: "a1" });
  assert.equal(new Headers(calls[2].init.headers).get("Content-Type"), "application/json");
});

test("ids are URL-encoded", async () => {
  const { calls, fetch } = recorder(() => new Response(null, { status: 204 }));
  const api = createApi({ baseUrl: base, getToken: async () => "t", fetch });
  await api.removePerson("../x");
  assert.equal(calls[0].url, base + "/api/people/..%2Fx");
});

test("502 immich_unavailable becomes an ApiError with that code", async () => {
  const { fetch } = recorder(() => jsonResponse(502, { error: "immich_unavailable" }));
  const api = createApi({ baseUrl: base, getToken: async () => "t", fetch });
  await assert.rejects(api.immichPeople(1), (err) => {
    assert.ok(err instanceof ApiError);
    assert.equal(err.status, 502);
    assert.equal(err.code, "immich_unavailable");
    assert.equal(errorMessage(err), "Immich injoignable");
    return true;
  });
});

test("409 becomes cart_full", async () => {
  const { fetch } = recorder(() => jsonResponse(409, { error: "cart_full" }));
  const api = createApi({ baseUrl: base, getToken: async () => "t", fetch });
  await assert.rejects(api.addToCart("immich", "a1"), (err) => err instanceof ApiError && err.status === 409 && err.code === "cart_full");
});

test("422 keeps the reason; a non-JSON error body still gives a status", async () => {
  let n = 0;
  const { fetch } = recorder(() =>
    n++ === 0
      ? jsonResponse(422, { error: "no_fullsize", reason: "unsupported_format" })
      : new Response("<html>bad gateway</html>", { status: 502 }),
  );
  const api = createApi({ baseUrl: base, getToken: async () => "t", fetch });
  await assert.rejects(api.fileBlob("/api/assets/a1/file"), (err) => err.code === "no_fullsize" && err.reason === "unsupported_format");
  await assert.rejects(api.cart(), (err) => err instanceof ApiError && err.status === 502 && err.code === "http_502");
});

test("a network failure becomes ApiError status 0 code network", async () => {
  const fetch = async () => {
    throw new TypeError("NetworkError when attempting to fetch resource.");
  };
  const api = createApi({ baseUrl: base, getToken: async () => "t", fetch });
  await assert.rejects(api.people(), (err) => err instanceof ApiError && err.status === 0 && err.code === "network");
});

test("fileBlob returns the bytes, type and name, and only accepts /api/ paths", async () => {
  const { calls, fetch } = recorder(
    () =>
      new Response(new Uint8Array([1, 2, 3]), {
        status: 200,
        headers: { "Content-Type": "image/jpeg", "Content-Disposition": 'attachment; filename="IMG 1.jpg"' },
      }),
  );
  const api = createApi({ baseUrl: base, getToken: async () => "t", fetch });
  const file = await api.fileBlob("/api/assets/a1/thumbnail");
  assert.equal(file.type, "image/jpeg");
  assert.equal(file.name, "IMG 1.jpg");
  assert.deepEqual([...new Uint8Array(file.bytes)], [1, 2, 3]);
  assert.equal(calls[0].url, base + "/api/assets/a1/thumbnail");
  await assert.rejects(api.fileBlob("https://evil.example/api/x"), /path/);
  await assert.rejects(api.fileBlob("//evil.example/api/x"), /path/);
  await assert.rejects(api.fileBlob("/api/../x"), /path/);
  assert.equal(calls.length, 1);
});

test("errorMessage maps codes to French texts", () => {
  assert.equal(errorMessage(new ApiError(401, "unauthorized")), "Reconnecte-toi");
  assert.equal(errorMessage(new ApiError(409, "cart_full")), "Panier plein");
  assert.equal(errorMessage(new ApiError(422, "no_fullsize")), "Photo non convertible");
  assert.equal(errorMessage(new ApiError(0, "network")), "Service injoignable");
  assert.match(errorMessage(new ApiError(500, "internal")), /Erreur/);
});

test("SSE parser splits event/data frames across chunk boundaries", () => {
  const got = [];
  const p = createSseParser((event, data) => got.push([event, data]));
  p.push(": ping\n\nev");
  p.push("ent: cart\nda");
  p.push('ta: {"items":[],"max":10}\n');
  assert.deepEqual(got, []);
  p.push("\nevent: phone\r\ndata: [1,\r\ndata: 2]\r\n\r\n");
  p.push("data: x\n\n");
  assert.deepEqual(got, [
    ["cart", '{"items":[],"max":10}'],
    ["phone", "[1,\n2]"],
    ["message", "x"],
  ]);
});

function sseResponse(chunks) {
  const enc = new TextEncoder();
  const body = new ReadableStream({
    start(controller) {
      for (const c of chunks) controller.enqueue(enc.encode(c));
      controller.close();
    },
  });
  return new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } });
}

test("events parses JSON, calls onOpen on each connection and reconnects after 3 s", async () => {
  const ac = new AbortController();
  const got = [];
  const sleeps = [];
  let opens = 0;
  let connections = 0;
  const fetch = async (url, init) => {
    connections++;
    assert.equal(url, base + "/api/events");
    assert.equal(new Headers(init.headers).get("Authorization"), "Bearer t");
    if (connections === 1) return sseResponse(['event: cart\ndata: {"items":[],"max":10}\n\n']);
    return sseResponse(["event: phone\ndata: []\n\n"]);
  };
  const api = createApi({ baseUrl: base, getToken: async () => "t", fetch });
  await api.events(
    (kind, data) => {
      got.push([kind, data]);
      if (got.length === 2) ac.abort();
    },
    ac.signal,
    {
      onOpen: () => opens++,
      sleep: async (ms) => {
        sleeps.push(ms);
      },
    },
  );
  assert.deepEqual(got, [
    ["cart", { items: [], max: 10 }],
    ["phone", []],
  ]);
  assert.equal(opens, 2);
  assert.deepEqual(sleeps, [3000]);
});

test("events retries after an error and reports it", async () => {
  const ac = new AbortController();
  const errors = [];
  let connections = 0;
  const fetch = async () => {
    connections++;
    if (connections === 1) return jsonResponse(502, { error: "internal" });
    ac.abort();
    throw new DOMException("aborted", "AbortError");
  };
  const api = createApi({ baseUrl: base, getToken: async () => "t", fetch });
  await api.events(() => {}, ac.signal, { onError: (e) => errors.push(e), sleep: async () => {} });
  assert.equal(connections, 2);
  assert.equal(errors.length, 1);
  assert.equal(errors[0].status, 502);
});

test("events waits for the promise returned by onError before retrying", async () => {
  const ac = new AbortController();
  const order = [];
  let connections = 0;
  const fetch = async () => {
    connections++;
    order.push(`connect ${connections}`);
    if (connections === 1) return jsonResponse(401, { error: "unauthorized" });
    ac.abort();
    throw new DOMException("aborted", "AbortError");
  };
  const api = createApi({ baseUrl: base, getToken: async () => "t", fetch });
  await api.events(() => {}, ac.signal, {
    onError: async () => {
      order.push("refresh start");
      await new Promise((r) => setTimeout(r, 10));
      order.push("refresh end");
    },
    sleep: async () => order.push("sleep"),
  });
  assert.deepEqual(order, ["connect 1", "refresh start", "refresh end", "sleep", "connect 2"]);
});

test("events decodes a multi-byte character split across chunks", async () => {
  const ac = new AbortController();
  const got = [];
  const bytes = new TextEncoder().encode('event: cart\ndata: "é"\n\n');
  // Cut inside "é" (2 bytes) and send the final newline on its own.
  const i = bytes.indexOf(0xc3);
  const body = new ReadableStream({
    start(controller) {
      controller.enqueue(bytes.slice(0, i + 1));
      controller.enqueue(bytes.slice(i + 1, bytes.length - 1));
      controller.enqueue(new TextEncoder().encode("\n"));
      controller.close();
    },
  });
  let n = 0;
  const fetch = async () => {
    if (n++ > 0) {
      ac.abort();
      throw new DOMException("aborted", "AbortError");
    }
    return new Response(body, { status: 200 });
  };
  const api = createApi({ baseUrl: base, getToken: async () => "t", fetch });
  await api.events((kind, data) => got.push([kind, data]), ac.signal, { sleep: async () => {} });
  assert.deepEqual(got, [["cart", "é"]]);
});

test("filenameFromDisposition reads the forms Go writes", () => {
  assert.equal(filenameFromDisposition("attachment; filename=IMG_0001.jpg"), "IMG_0001.jpg");
  assert.equal(filenameFromDisposition('attachment; filename="a \\"b\\".jpg"'), 'a "b".jpg');
  assert.equal(filenameFromDisposition("attachment; filename*=utf-8''%C3%A9t%C3%A9.jpg"), "été.jpg");
  assert.equal(filenameFromDisposition('attachment; filename="../../etc/x.jpg"'), "x.jpg");
  assert.equal(filenameFromDisposition("attachment"), "");
  assert.equal(filenameFromDisposition(null), "");
});
