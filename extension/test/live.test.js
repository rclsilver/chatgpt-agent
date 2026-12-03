import { test } from "node:test";
import assert from "node:assert/strict";
import { createLiveEvents } from "../lib/live.js";
import { createStateStore } from "../lib/state.js";
import { ApiError } from "../lib/api.js";
import { SignedOutError } from "../lib/auth.js";

/** Fake api.events: records each call and lets the test drive it. */
function fakeApi() {
  const runs = [];
  return {
    runs,
    events(onEvent, signal, opts) {
      let finish;
      const done = new Promise((r) => (finish = r));
      signal.addEventListener("abort", () => finish(), { once: true });
      runs.push({ onEvent, signal, opts, finish });
      return done;
    },
  };
}

const tick = () => new Promise((r) => setTimeout(r, 0));

const cart = { items: [], max: 10 };

test("start opens one stream; events feed the store", async () => {
  const api = fakeApi();
  const store = createStateStore();
  const live = createLiveEvents({ api, session: {}, store });
  live.start();
  live.start();
  assert.equal(api.runs.length, 1);
  assert.equal(live.running(), true);
  api.runs[0].opts.onOpen();
  api.runs[0].onEvent("cart", cart);
  api.runs[0].onEvent("phone", []);
  assert.deepEqual(store.get(), { cart, phone: [] });
});

test("stop aborts the stream and forgets the state; start opens a new one", async () => {
  const api = fakeApi();
  const store = createStateStore();
  const live = createLiveEvents({ api, session: {}, store });
  live.start();
  api.runs[0].onEvent("cart", cart);
  live.stop();
  assert.equal(api.runs[0].signal.aborted, true);
  assert.equal(live.running(), false);
  assert.deepEqual(store.get(), { cart: null, phone: null });
  // A late event from the stopped stream is ignored.
  api.runs[0].onEvent("cart", cart);
  assert.equal(store.get().cart, null);
  live.start();
  assert.equal(api.runs.length, 2);
});

test("a 401 forces a token refresh; a second 401 in a row stops the stream", async () => {
  const api = fakeApi();
  const store = createStateStore();
  let refreshes = 0;
  const session = { forceRefresh: async () => void refreshes++ };
  const live = createLiveEvents({ api, session, store });
  live.start();
  const { opts, signal } = api.runs[0];
  opts.onError(new ApiError(401, "unauthorized"));
  await tick();
  assert.equal(refreshes, 1);
  assert.equal(live.running(), true);
  opts.onError(new ApiError(401, "unauthorized"));
  assert.equal(signal.aborted, true);
  assert.equal(live.running(), false);
  assert.equal(refreshes, 1);
});

test("a successful reconnection resets the 401 count", async () => {
  const api = fakeApi();
  let refreshes = 0;
  const live = createLiveEvents({ api, session: { forceRefresh: async () => void refreshes++ }, store: createStateStore() });
  live.start();
  const { opts } = api.runs[0];
  opts.onError(new ApiError(401, "unauthorized"));
  opts.onOpen();
  opts.onError(new ApiError(401, "unauthorized"));
  await tick();
  assert.equal(refreshes, 2);
  assert.equal(live.running(), true);
});

test("a finished session stops the stream", async () => {
  const api = fakeApi();
  const store = createStateStore();
  const session = {
    forceRefresh: async () => {
      throw new SignedOutError();
    },
  };
  const live = createLiveEvents({ api, session, store });
  live.start();
  api.runs[0].onEvent("cart", cart);
  api.runs[0].opts.onError(new ApiError(401, "unauthorized"));
  await tick();
  assert.equal(live.running(), false);
  assert.equal(store.get().cart, null);

  live.start();
  api.runs[1].opts.onError(new SignedOutError());
  assert.equal(api.runs[1].signal.aborted, true);
  assert.equal(live.running(), false);
});

test("other errors keep the stream (api.events retries by itself)", async () => {
  const api = fakeApi();
  const live = createLiveEvents({ api, session: {}, store: createStateStore() });
  live.start();
  const orig = console.warn;
  console.warn = () => {};
  try {
    api.runs[0].opts.onError(new ApiError(502, "internal"));
    api.runs[0].opts.onError(new ApiError(0, "network"));
  } finally {
    console.warn = orig;
  }
  assert.equal(live.running(), true);
  assert.equal(api.runs[0].signal.aborted, false);
});
