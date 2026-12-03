import { test } from "node:test";
import assert from "node:assert/strict";
import { formatCountdown, formatValidity, remainingMs, qrDataUrl } from "../lib/qr.js";

test("formatCountdown shows m:ss rounded up to the second", () => {
  assert.equal(formatCountdown(600_000), "10:00");
  assert.equal(formatCountdown(599_001), "10:00");
  assert.equal(formatCountdown(599_000), "9:59");
  assert.equal(formatCountdown(61_000), "1:01");
  assert.equal(formatCountdown(9_000), "0:09");
  assert.equal(formatCountdown(1), "0:01");
  assert.equal(formatCountdown(0), "0:00");
  assert.equal(formatCountdown(-5000), "0:00");
  assert.equal(formatCountdown(NaN), "0:00");
});

test("remainingMs counts down to expiresAt and stops at 0", () => {
  const now = Date.parse("2026-12-03T10:00:00Z");
  assert.equal(remainingMs("2026-12-03T10:10:00Z", now), 600_000);
  assert.equal(remainingMs("2026-12-03T09:59:00Z", now), 0);
  assert.equal(remainingMs("garbage", now), 0);
  assert.equal(remainingMs(undefined, now), 0);
});

test("qrDataUrl builds a PNG data URL and rejects non-base64", () => {
  assert.equal(qrDataUrl("iVBORw0KGgo="), "data:image/png;base64,iVBORw0KGgo=");
  assert.throws(() => qrDataUrl(""), /invalid/);
  assert.throws(() => qrDataUrl('x"><script>'), /invalid/);
  assert.throws(() => qrDataUrl(undefined), /invalid/);
});

test("formatValidity rounds to the minute, at least 1", () => {
  assert.equal(formatValidity(10 * 60_000 - 300), "10 min");
  assert.equal(formatValidity(30 * 60_000), "30 min");
  assert.equal(formatValidity(10_000), "1 min");
  assert.equal(formatValidity(NaN), "1 min");
});
