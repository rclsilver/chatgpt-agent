// Helpers for the phone upload QR panel. Pure, tested under node --test.

/** Milliseconds left until expiresAt (RFC 3339); 0 when past or unparsable. */
export function remainingMs(expiresAt, now = Date.now()) {
  const t = Date.parse(expiresAt);
  if (Number.isNaN(t)) return 0;
  return Math.max(0, t - now);
}

/** "m:ss" for a remaining duration, rounded up to the second ("0:00" at the end). */
export function formatCountdown(ms) {
  const total = Number.isFinite(ms) && ms > 0 ? Math.ceil(ms / 1000) : 0;
  const m = Math.floor(total / 60);
  const s = total % 60;
  return `${m}:${String(s).padStart(2, "0")}`;
}

/**
 * "10 min": how long a link just issued stays valid (UPLOAD_TTL on the
 * service, 10 min by default), from its remaining time rounded to the minute.
 */
export function formatValidity(ms) {
  const min = Number.isFinite(ms) ? Math.max(1, Math.round(ms / 60000)) : 1;
  return `${min} min`;
}

/** data: URL for the base64 PNG of POST /api/upload-tokens; throws if not base64. */
export function qrDataUrl(qrPng) {
  if (typeof qrPng !== "string" || qrPng.length === 0 || !/^[A-Za-z0-9+/]+={0,2}$/.test(qrPng)) {
    throw new Error("invalid QR code image");
  }
  return `data:image/png;base64,${qrPng}`;
}
