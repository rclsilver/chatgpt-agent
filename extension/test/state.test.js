import { test } from "node:test";
import assert from "node:assert/strict";
import {
  createStateStore,
  isCartView,
  isPhoneList,
  cartLabel,
  cartFullMessage,
  cartRefs,
  phoneNewestFirst,
  phoneThumbUrl,
  isStoppedState,
} from "../lib/state.js";

const cart = {
  items: [
    { id: 1, kind: "immich", ref: "a1", thumbUrl: "/api/assets/a1/thumbnail", fileUrl: "/api/assets/a1/file" },
    { id: 2, kind: "phone", ref: "p1", thumbUrl: "/api/phone/p1/thumbnail", fileUrl: "/api/phone/p1/file" },
  ],
  max: 10,
};
const phone = [
  { id: "p1", createdAt: "2026-12-03T10:00:00Z", thumbUrl: "/api/phone/p1/thumbnail", fileUrl: "/api/phone/p1/file" },
  { id: "p2", createdAt: "2026-12-03T11:00:00Z", fileUrl: "/api/phone/p2/file" },
];

test("the store starts unknown and notifies subscribers of each view", () => {
  const store = createStateStore();
  assert.deepEqual(store.get(), { cart: null, phone: null });
  const seen = [];
  store.subscribe((s) => seen.push(s));
  assert.equal(store.apply("cart", cart), true);
  assert.equal(store.apply("phone", phone), true);
  assert.deepEqual(seen, [
    { cart, phone: null },
    { cart, phone },
  ]);
  assert.deepEqual(store.get(), { cart, phone });
});

test("the store ignores unknown kinds and malformed views", () => {
  const store = createStateStore();
  let calls = 0;
  store.subscribe(() => calls++);
  assert.equal(store.apply("ping", {}), false);
  assert.equal(store.apply("cart", { items: "x", max: 10 }), false);
  assert.equal(store.apply("cart", { items: [{ id: "1" }], max: 10 }), false);
  assert.equal(store.apply("phone", { id: "p1" }), false);
  assert.equal(calls, 0);
  assert.deepEqual(store.get(), { cart: null, phone: null });
});

test("reset forgets the state (sign-out) and notifies only when something was known", () => {
  const store = createStateStore();
  const seen = [];
  store.subscribe((s) => seen.push(s));
  store.reset();
  assert.equal(seen.length, 0);
  store.apply("cart", cart);
  store.reset();
  assert.deepEqual(seen.at(-1), { cart: null, phone: null });
  assert.equal(seen.length, 2);
});

test("unsubscribe stops notifications; a throwing subscriber does not stop others", () => {
  const store = createStateStore();
  const seen = [];
  const off = store.subscribe(() => seen.push("a"));
  const orig = console.error;
  console.error = () => {};
  try {
    store.subscribe(() => {
      throw new Error("boom");
    });
    store.subscribe(() => seen.push("c"));
    store.apply("phone", phone);
    off();
    store.apply("phone", []);
  } finally {
    console.error = orig;
  }
  assert.deepEqual(seen, ["a", "c", "c"]);
});

test("view validators", () => {
  assert.equal(isCartView(cart), true);
  assert.equal(isCartView({ items: [], max: 10 }), true);
  assert.equal(isCartView(null), false);
  assert.equal(isCartView({ items: [] }), false);
  assert.equal(isPhoneList(phone), true);
  assert.equal(isPhoneList([]), true);
  assert.equal(isPhoneList([{ id: 1, createdAt: "x", fileUrl: "/f" }]), false);
  assert.equal(isPhoneList([{ id: "p", createdAt: "x", fileUrl: "/f", thumbUrl: 3 }]), false);
});

test("phone thumbnails use thumbUrl, falling back to the file", () => {
  assert.equal(phoneThumbUrl(phone[0]), "/api/phone/p1/thumbnail");
  assert.equal(phoneThumbUrl(phone[1]), "/api/phone/p2/file");
});

test("isStoppedState is true only for an all-null state", () => {
  assert.equal(isStoppedState({ cart: null, phone: null }), true);
  assert.equal(isStoppedState({ cart, phone: null }), false);
  assert.equal(isStoppedState({ cart: null, phone: [] }), false);
  assert.equal(isStoppedState(null), false);
});

test("cart texts and helpers", () => {
  assert.equal(cartLabel(cart), "Panier (2/10)");
  assert.equal(cartLabel(null), "Panier (…)");
  assert.equal(cartFullMessage(cart), "Panier plein (max 10)");
  assert.equal(cartFullMessage(null), "Panier plein");
  assert.deepEqual(cartRefs(cart, "phone"), new Set(["p1"]));
  assert.deepEqual(cartRefs(cart, "immich"), new Set(["a1"]));
  assert.deepEqual(cartRefs(null, "phone"), new Set());
});

test("phone photos newest first, without mutating the input", () => {
  const sorted = phoneNewestFirst(phone);
  assert.deepEqual(
    sorted.map((s) => s.id),
    ["p2", "p1"],
  );
  assert.equal(phone[0].id, "p1");
  assert.deepEqual(phoneNewestFirst(null), []);
});
