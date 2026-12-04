import { test } from "node:test";
import assert from "node:assert/strict";
import { ApiError } from "../lib/api.js";
import {
  CHATGPT_URL,
  MAX_PHOTO_BYTES,
  MESSAGES,
  createOpener,
  isChatGPTLoaded,
  maxTotalBytes,
  tooLargeMessage,
  uniqueNames,
} from "../lib/openchat.js";

const item = (id, fileUrl) => ({ id, kind: "immich", ref: `r${id}`, thumbUrl: fileUrl, fileUrl });

function fakes({ items, max = 10, files = {}, attachResult = { ok: true }, removeError } = {}) {
  const log = [];
  const cartItems = items ?? [item(1, "/api/assets/a/file"), item(2, "/api/phone/p/file")];
  const api = {
    cart: async () => ({ items: [...cartItems], max }),
    fileBlob: async (path) => {
      log.push(`fileBlob ${path}`);
      const f = files[path];
      if (f instanceof Error) throw f;
      return f ?? { type: "image/jpeg", bytes: new ArrayBuffer(3), name: "" };
    },
    removeFromCart: async (id) => {
      log.push(`removeFromCart ${id}`);
      if (removeError?.(id)) throw removeError(id);
    },
    clearCart: async () => {
      log.push("clearCart");
    },
  };
  const openTab = async (url) => {
    log.push(`openTab ${url}`);
    return 7;
  };
  const attach = async (tabId, list) => {
    log.push(`attach ${tabId} ${list.map((f) => f.name).join(",")}`);
    return typeof attachResult === "function" ? attachResult() : attachResult;
  };
  const steps = [];
  return { log, steps, opener: createOpener({ api, openTab, attach, notify: (s) => steps.push(s) }) };
}

test("fetches every photo, opens ChatGPT, attaches, then removes the photos sent from the cart", async () => {
  const f = fakes({ files: { "/api/assets/a/file": { type: "image/jpeg", bytes: new ArrayBuffer(3), name: "IMG_1.jpg" } } });
  assert.deepEqual(await f.opener.open(), { ok: true });
  assert.deepEqual(f.log, [
    "fileBlob /api/assets/a/file",
    "fileBlob /api/phone/p/file",
    `openTab ${CHATGPT_URL}`,
    "attach 7 IMG_1.jpg,photo-2.jpg",
    "removeFromCart 1",
    "removeFromCart 2",
  ]);
  assert.deepEqual(f.steps, ["prepare", "open", "attach", "done"]);
});

test("a fileBlob error aborts before opening ChatGPT and keeps the cart", async () => {
  const f = fakes({ files: { "/api/phone/p/file": new ApiError(422, "no_fullsize", "unsupported_format") } });
  const res = await f.opener.open();
  assert.equal(res.ok, false);
  assert.equal(res.error.code, "no_fullsize");
  assert.equal(res.message, "Photo 2 non convertible (format ou taille)");
  assert.ok(!f.log.some((l) => l.startsWith("openTab") || l.startsWith("removeFromCart")), f.log.join("\n"));
});

test("other fileBlob errors use the usual messages", async () => {
  const f = fakes({ files: { "/api/assets/a/file": new ApiError(502, "immich_unavailable") } });
  const res = await f.opener.open();
  assert.equal(res.message, "Immich injoignable");
  assert.ok(!f.log.some((l) => l.startsWith("removeFromCart")));
});

test("the total size limit is cart.max photos of 20 MiB", () => {
  assert.equal(MAX_PHOTO_BYTES, 20 * 1024 * 1024);
  assert.equal(maxTotalBytes({ max: 10 }), 200 * 1024 * 1024);
  assert.equal(maxTotalBytes({ max: 25 }), 500 * 1024 * 1024);
  assert.equal(maxTotalBytes({}), 200 * 1024 * 1024);
  assert.equal(maxTotalBytes({ max: 0 }), 200 * 1024 * 1024);
  assert.equal(tooLargeMessage(500 * 1024 * 1024), "Photos trop volumineuses (500 Mo max au total)");
});

test("aborts when the photos exceed the total size", async () => {
  // A cart of 2: 40 MiB in all.
  const big = { type: "image/jpeg", bytes: { byteLength: MAX_PHOTO_BYTES + 1 }, name: "" };
  const f = fakes({ max: 2, files: { "/api/assets/a/file": big, "/api/phone/p/file": big } });
  const res = await f.opener.open();
  assert.equal(res.ok, false);
  assert.equal(res.message, "Photos trop volumineuses (40 Mo max au total)");
  assert.ok(!f.log.some((l) => l.startsWith("openTab")));
});

test("a larger cart allows a larger total", async () => {
  // 2 × 15 MiB is over 1 × 20 MiB but within 30 × 20 MiB.
  const photo = { type: "image/jpeg", bytes: { byteLength: 15 * 1024 * 1024 }, name: "" };
  const files = { "/api/assets/a/file": photo, "/api/phone/p/file": photo };
  assert.equal((await fakes({ max: 1, files }).opener.open()).ok, false);
  const res = await fakes({ max: 30, files }).opener.open();
  assert.equal(res.ok, true);
});

test("keeps the cart when the content script cannot attach", async () => {
  const f = fakes({ attachResult: { ok: false, error: "attach_failed", diag: "stage=input composer=none" } });
  const res = await f.opener.open();
  assert.equal(res.ok, false);
  assert.equal(res.error.code, "attach_failed");
  assert.equal(res.message, `${MESSAGES.attachFailed} [attach_failed · stage=input composer=none]`);
  assert.ok(!f.log.some((l) => l.startsWith("removeFromCart")));
});

test("keeps the cart when the tab cannot be opened or scripted", async () => {
  const f = fakes({
    attachResult: () => {
      throw new Error("Missing host permission for the tab");
    },
  });
  const res = await f.opener.open();
  assert.equal(res.message, `${MESSAGES.attachFailed} [Missing host permission for the tab]`);
  assert.ok(!f.log.some((l) => l.startsWith("removeFromCart")));
});

test("an empty cart does not open ChatGPT", async () => {
  const f = fakes({ items: [] });
  const res = await f.opener.open();
  assert.equal(res.error.code, "empty");
  assert.deepEqual(f.log, []);
});

test("only one operation at a time", async () => {
  let release;
  const f = fakes({ attachResult: () => new Promise((r) => (release = () => r({ ok: true }))) });
  const first = f.opener.open();
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(f.opener.busy(), true);
  const second = await f.opener.open();
  assert.equal(second.error.code, "busy");
  release();
  assert.deepEqual(await first, { ok: true });
  assert.equal(f.opener.busy(), false);
  assert.equal(f.log.filter((l) => l.startsWith("openTab")).length, 1);
});

test("uniqueNames suffixes duplicates", () => {
  assert.deepEqual(uniqueNames(["a.jpg", "A.jpg", "a.jpg", "b"]), ["a.jpg", "A (2).jpg", "a (3).jpg", "b"]);
});

test("items added to the cart while ChatGPT opens are kept", async () => {
  const items = [item(1, "/api/assets/a/file")];
  const f = fakes({
    items,
    attachResult: () => {
      items.push(item(3, "/api/assets/c/file")); // added from another tab meanwhile
      return { ok: true };
    },
  });
  assert.deepEqual(await f.opener.open(), { ok: true });
  assert.deepEqual(
    f.log.filter((l) => l.startsWith("removeFromCart") || l === "clearCart"),
    ["removeFromCart 1"],
  );
});

test("a failed removal still reports success, with a warning", async () => {
  const f = fakes({ removeError: (id) => (id === 2 ? new ApiError(0, "network") : null) });
  const orig = console.warn;
  console.warn = () => {};
  let res;
  try {
    res = await f.opener.open();
  } finally {
    console.warn = orig;
  }
  assert.deepEqual(res, { ok: true, warning: MESSAGES.notCleared });
  assert.deepEqual(f.log.filter((l) => l.startsWith("removeFromCart")), ["removeFromCart 1", "removeFromCart 2"]);
});

test("isChatGPTLoaded waits for ChatGPT itself, not the initial about:blank", () => {
  assert.equal(isChatGPTLoaded({ status: "complete", url: "about:blank" }), false);
  assert.equal(isChatGPTLoaded({ status: "loading", url: "https://chatgpt.com/" }), false);
  assert.equal(isChatGPTLoaded({ status: "complete" }), false, "no url: not visible yet");
  assert.equal(isChatGPTLoaded({ status: "complete", url: "https://chatgpt.com/" }), true);
  assert.equal(isChatGPTLoaded({ status: "complete", url: "https://chatgpt.com/?model=x" }), true);
});
