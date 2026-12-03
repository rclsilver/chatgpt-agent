// Live cart and phone state. The background script owns one store fed by the
// /api/events stream and broadcasts every change to the open sidebars. Pure:
// no browser API, so it runs under node --test.

const isObj = (v) => v !== null && typeof v === "object" && !Array.isArray(v);
const isStr = (v) => typeof v === "string";

/** True for a cart view {"items":[{id,kind,ref,thumbUrl,fileUrl}],"max"}. */
export function isCartView(v) {
  return (
    isObj(v) &&
    Number.isInteger(v.max) &&
    Array.isArray(v.items) &&
    v.items.every(
      (it) => isObj(it) && Number.isInteger(it.id) && isStr(it.kind) && isStr(it.ref) && isStr(it.thumbUrl) && isStr(it.fileUrl),
    )
  );
}

/** True for a phone list [{id,createdAt,thumbUrl?,fileUrl}]. */
export function isPhoneList(v) {
  return (
    Array.isArray(v) &&
    v.every((s) => isObj(s) && isStr(s.id) && isStr(s.createdAt) && isStr(s.fileUrl) && (s.thumbUrl === undefined || isStr(s.thumbUrl)))
  );
}

/** The thumbnail path of a phone photo (its file for a service without thumbnails). */
export function phoneThumbUrl(shot) {
  return shot.thumbUrl || shot.fileUrl;
}

/**
 * True for a broadcast state that knows nothing ({cart:null, phone:null}):
 * the background's event stream stopped or was reset.
 */
export function isStoppedState(s) {
  return isObj(s) && s.cart === null && s.phone === null;
}

/**
 * createStateStore(): {get, apply, reset, subscribe}.
 *   get() → {cart, phone} (null until the first view of each kind)
 *   apply(kind, data) → true when data is a valid "cart"/"phone" view (the
 *     state is replaced and subscribers are called), false otherwise
 *   reset() → back to nulls (sign-out); notifies when something was known
 *   subscribe(fn) → unsubscribe function; fn(state) on every change
 */
export function createStateStore() {
  let state = { cart: null, phone: null };
  const subs = new Set();

  function emit() {
    for (const fn of [...subs]) {
      try {
        fn(state);
      } catch (err) {
        console.error("chatgpt-agent: state subscriber", err);
      }
    }
  }

  return {
    get: () => state,
    apply(kind, data) {
      if (kind === "cart" && isCartView(data)) state = { ...state, cart: data };
      else if (kind === "phone" && isPhoneList(data)) state = { ...state, phone: data };
      else return false;
      emit();
      return true;
    },
    reset() {
      if (state.cart === null && state.phone === null) return;
      state = { cart: null, phone: null };
      emit();
    },
    subscribe(fn) {
      subs.add(fn);
      return () => subs.delete(fn);
    },
  };
}

/** "Panier (n/max)", or "Panier (…)" while the cart is unknown. */
export function cartLabel(cart) {
  return cart ? `Panier (${cart.items.length}/${cart.max})` : "Panier (…)";
}

/** Text shown on 409 cart_full. */
export function cartFullMessage(cart) {
  return cart ? `Panier plein (max ${cart.max})` : "Panier plein";
}

/** Refs of the cart items of the given kind ("immich" | "phone"). */
export function cartRefs(cart, kind) {
  return new Set((cart?.items || []).filter((it) => it.kind === kind).map((it) => it.ref));
}

/** Phone photos newest first (the service already sorts; a copy is returned). */
export function phoneNewestFirst(list) {
  const t = (s) => {
    const ms = Date.parse(s.createdAt);
    return Number.isNaN(ms) ? 0 : ms;
  };
  return [...(list || [])].sort((a, b) => t(b) - t(a));
}
