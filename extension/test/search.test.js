import { test } from "node:test";
import assert from "node:assert/strict";
import { normalizeName, matchesName, filterPeople, debounce, pickerQuery, MAX_QUERY_LENGTH } from "../lib/search.js";

test("normalizeName folds case and accents, collapses spaces", () => {
  assert.equal(normalizeName("  Hélène   ÇA  "), "helene ca");
  assert.equal(normalizeName("Zoë Ångström"), "zoe angstrom");
  // Precomposed and decomposed forms are equal once normalized.
  assert.equal(normalizeName("é"), normalizeName("é"));
  assert.equal(normalizeName(undefined), "");
  assert.equal(normalizeName(null), "");
});

test("matchesName: substring match, insensitive to case and accents", () => {
  assert.ok(matchesName("Hélène Dupont", "hele"));
  assert.ok(matchesName("Hélène Dupont", "DUP"));
  assert.ok(matchesName("helene", "Hélè"));
  assert.ok(matchesName("Jean-Édouard", "edou"));
  assert.ok(!matchesName("Marie", "bob"));
});

test("matchesName: an empty or blank query matches everything", () => {
  assert.ok(matchesName("Marie", ""));
  assert.ok(matchesName("Marie", "   "));
  assert.ok(matchesName("", undefined));
});

test("filterPeople keeps order and uses the name field", () => {
  const people = [
    { immichId: "1", name: "Élise" },
    { immichId: "2", name: "Bob" },
    { immichId: "3", name: "Lisette" },
  ];
  assert.deepEqual(
    filterPeople(people, "lis").map((p) => p.immichId),
    ["1", "3"],
  );
  assert.equal(filterPeople(people, "").length, 3);
  assert.notEqual(filterPeople(people, ""), people, "returns a copy");
  assert.deepEqual(filterPeople(people, "zzz"), []);
});

test("pickerQuery trims and caps the query at MAX_QUERY_LENGTH characters", () => {
  assert.equal(MAX_QUERY_LENGTH, 100);
  assert.equal(pickerQuery("  ma rie  "), "ma rie");
  assert.equal(pickerQuery("   "), "");
  assert.equal(pickerQuery(undefined), "");
  assert.equal(pickerQuery("é".repeat(150)), "é".repeat(100));
  // Counted in code points, never splitting a surrogate pair.
  assert.equal(pickerQuery("😀".repeat(101)), "😀".repeat(100));
});

function fakeTimers() {
  let now = 0;
  let next = 1;
  const timers = new Map();
  return {
    setTimeout(fn, ms) {
      const id = next++;
      timers.set(id, { fn, at: now + ms });
      return id;
    },
    clearTimeout(id) {
      timers.delete(id);
    },
    advance(ms) {
      now += ms;
      for (const [id, t] of [...timers].sort((a, b) => a[1].at - b[1].at)) {
        if (t.at <= now) {
          timers.delete(id);
          t.fn();
        }
      }
    },
    get pending() {
      return timers.size;
    },
  };
}

test("debounce calls once with the last arguments after the delay", () => {
  const timers = fakeTimers();
  const calls = [];
  const d = debounce((...a) => calls.push(a), 250, timers);
  d("a");
  timers.advance(100);
  d("ab");
  timers.advance(249);
  assert.deepEqual(calls, []);
  timers.advance(1);
  assert.deepEqual(calls, [["ab"]]);
  assert.equal(timers.pending, 0);
});

test("debounce.cancel drops the pending call; flush runs it now", () => {
  const timers = fakeTimers();
  const calls = [];
  const d = debounce((x) => calls.push(x), 250, timers);
  d("x");
  d.cancel();
  timers.advance(1000);
  assert.deepEqual(calls, []);
  d("y");
  d.flush();
  assert.deepEqual(calls, ["y"]);
  timers.advance(1000);
  assert.deepEqual(calls, ["y"], "flushed call does not run again");
  d.flush();
  assert.deepEqual(calls, ["y"], "flush without a pending call is a no-op");
});
