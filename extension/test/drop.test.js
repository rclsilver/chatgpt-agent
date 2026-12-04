import { test } from "node:test";
import assert from "node:assert/strict";
import "../lib/drop.js";

const { SELECTORS, waitFor, attachFiles, countPreviews } = globalThis.ChatgptAgentDrop;

/** Fake clock: sleep() advances time instantly. */
function clock() {
  const c = { t: 0 };
  c.now = () => c.t;
  c.sleep = async (ms) => {
    c.t += ms;
  };
  return c;
}

/** Minimal element: querySelector(All) answer from a selector → elements table. */
function fakeEl(name) {
  const el = {
    name,
    table: {},
    attrs: {},
    events: [],
    files: null,
    querySelector: (sel) => (el.table[sel] || [])[0] || null,
    querySelectorAll: (sel) => el.table[sel] || [],
    getAttribute: (a) => el.attrs[a] ?? null,
    closest: () => null,
    dispatchEvent(e) {
      el.events.push(e.type);
      el.onEvent?.(e);
      return true;
    },
  };
  return el;
}

function fakeDataTransfer() {
  const files = [];
  return { files, items: { add: (f) => files.push(f) } };
}

const fakeEvent = (type, dataTransfer) => ({ type, dataTransfer });

function page({ withInput = true } = {}) {
  const doc = fakeEl("document");
  const form = fakeEl("form");
  doc.table[SELECTORS.composer[0]] = [form];
  let input = null;
  if (withInput) {
    input = fakeEl("input");
    form.table[SELECTORS.fileInput[0]] = [input];
  }
  /** Shows n image previews in the composer. */
  const showPreviews = (n) => {
    form.table[SELECTORS.previewImage] = Array.from({ length: n }, () => fakeEl("img"));
  };
  return { doc, form, input, showPreviews };
}

const files = [
  { name: "a.jpg", type: "image/jpeg" },
  { name: "b.jpg", type: "image/jpeg" },
  { name: "c.png", type: "image/png" },
];

const opts = (c) => ({ now: c.now, sleep: c.sleep, dataTransfer: fakeDataTransfer, event: fakeEvent });

test("waitFor resolves when the element appears at t=300 ms", async () => {
  const c = clock();
  const el = {};
  const found = await waitFor(() => (c.t >= 300 ? el : null), { timeoutMs: 20000, intervalMs: 100, now: c.now, sleep: c.sleep });
  assert.equal(found, el);
  assert.equal(c.t, 300);
});

test("waitFor rejects timeout at 20 s", async () => {
  const c = clock();
  await assert.rejects(waitFor(() => null, { timeoutMs: 20000, intervalMs: 100, now: c.now, sleep: c.sleep }), /^Error: timeout$/);
  assert.equal(c.t, 20000);
});

test("attachFiles sets the input files, dispatches input + change and resolves on the previews", async () => {
  const c = clock();
  const p = page();
  p.input.onEvent = (e) => {
    if (e.type === "change") p.showPreviews(p.input.files.length);
  };
  await attachFiles(p.doc, files, opts(c));
  assert.deepEqual(p.input.files, files);
  assert.deepEqual(p.input.events, ["input", "change"]);
  assert.deepEqual(p.form.events, [], "no drop when the input worked");
});

test("attachFiles waits for every preview while uploads are in progress", async () => {
  const c = clock();
  const p = page();
  p.input.onEvent = (e) => {
    if (e.type === "change") p.showPreviews(1);
  };
  const o = opts(c);
  o.sleep = async (ms) => {
    c.t += ms;
    if (c.t >= 8000) p.showPreviews(3); // the last uploads finish at 8 s
  };
  await attachFiles(p.doc, files, o);
  assert.equal(c.t, 8000);
  assert.deepEqual(p.form.events, [], "no drop once a preview showed up");
});

test("attachFiles rejects attach_failed when the previews never reach the file count", async () => {
  const c = clock();
  const p = page();
  p.input.onEvent = (e) => {
    if (e.type === "change") p.showPreviews(2);
  };
  await assert.rejects(attachFiles(p.doc, files, opts(c)), /^Error: attach_failed$/);
  assert.equal(c.t, 20000, "gives up at the 20 s deadline");
});

test("attach failures carry a short page description (err.diag)", async () => {
  const c = clock();
  const p = page();
  const err = await attachFiles(p.doc, files, opts(c)).catch((e) => e);
  assert.equal(err.message, "attach_failed");
  assert.equal(typeof err.diag, "string");
  assert.match(err.diag, /^stage=input\+drop /, "says the input was tried, then the drop");
});

test("an exception while setting the input is reported and the drop is tried", async () => {
  const c = clock();
  const p = page();
  Object.defineProperty(p.input, "files", { set() { throw new Error("Permission denied"); } });
  const err = await attachFiles(p.doc, files, opts(c)).catch((e) => e);
  assert.equal(err.message, "attach_failed");
  assert.match(err.diag, /input_error=Permission denied/);
  assert.deepEqual(p.form.events, ["dragenter", "dragover", "drop"]);
});

test("attachFiles falls back to a drop when nothing happens after the input", async () => {
  const c = clock();
  const p = page();
  p.form.onEvent = (e) => {
    if (e.type === "drop") p.showPreviews(e.dataTransfer.files.length);
  };
  await attachFiles(p.doc, files, opts(c));
  assert.deepEqual(p.input.events, ["input", "change"]);
  assert.deepEqual(p.form.events, ["dragenter", "dragover", "drop"]);
});

test("attachFiles uses the drop fallback when no file input is found", async () => {
  const c = clock();
  const p = page({ withInput: false });
  p.form.onEvent = (e) => {
    if (e.type !== "drop") return;
    // Tiles named after the files (aria-label), no blob images.
    p.form.table[SELECTORS.labelled] = e.dataTransfer.files.map((f) => {
      const b = fakeEl("button");
      b.attrs["aria-label"] = `Supprimer ${f.name}`;
      return b;
    });
  };
  await attachFiles(p.doc, files, opts(c));
  assert.deepEqual(p.form.events, ["dragenter", "dragover", "drop"]);
});

test("attachFiles rejects no_composer when the composer never appears", async () => {
  const c = clock();
  const doc = fakeEl("document");
  await assert.rejects(attachFiles(doc, files, opts(c)), /^Error: no_composer$/);
  assert.equal(c.t, 20000);
});

test("countPreviews matches whole file names in aria-labels", () => {
  const form = fakeEl("form");
  const b = fakeEl("button");
  b.attrs["aria-label"] = "Remove ba.jpg";
  form.table[SELECTORS.labelled] = [b];
  assert.equal(countPreviews(form, [{ name: "a.jpg" }]), 0);
  assert.equal(countPreviews(form, [{ name: "ba.jpg" }]), 1);
  b.attrs["aria-label"] = "Supprimer « a.jpg »";
  assert.equal(countPreviews(form, [{ name: "a.jpg" }]), 1);
});
