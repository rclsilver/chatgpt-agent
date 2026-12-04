// Sidebar UI. Never talks to the network: every call goes through the
// background script ({type:"api"} / {type:"auth"} messages). Server and
// Immich data (person names…) are only ever inserted with textContent.
// Cart and phone photos come from the background's live state
// ({type:"state"} broadcasts, {type:"getState"} on start).

import { errorMessage } from "../lib/api.js";
import { CHATGPT_ORIGINS, MESSAGES } from "../lib/openchat.js";
import {
  cartFullMessage,
  cartLabel,
  cartRefs,
  isCartView,
  isPhoneList,
  isStoppedState,
  phoneNewestFirst,
  phoneThumbUrl,
} from "../lib/state.js";
import { formatCountdown, formatValidity, qrDataUrl, remainingMs } from "../lib/qr.js";
import { PEOPLE_FILTER_MIN, SEARCH_DEBOUNCE_MS, debounce, filterPeople, pickerQuery } from "../lib/search.js";

const $ = (id) => document.getElementById(id);

// ---------------------------------------------------------------- messaging

async function send(msg) {
  const res = await browser.runtime.sendMessage(msg);
  if (!res) throw { status: 0, code: "no_answer" };
  if (res.error) throw res.error;
  return res.result;
}

const call = (method, ...args) => send({ type: "api", method, args });
const authAction = (action) => send({ type: "auth", action });

// ---------------------------------------------------------------- feedback

function showError(err, text = errorMessage(err)) {
  console.warn("chatgpt-agent:", err);
  const signedOut = err?.status === 401;
  $("banner-text").textContent = text;
  $("banner-signin").hidden = !signedOut;
  $("banner").hidden = false;
}

function hideError() {
  $("banner").hidden = true;
}

let toastTimer;
function toast(text) {
  const t = $("toast");
  t.textContent = text;
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (t.hidden = true), 2000);
}

function el(tag, props = {}, children = []) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (k === "class") e.className = v;
    else if (k === "text") e.textContent = v;
    else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else e.setAttribute(k, v);
  }
  for (const c of children) e.append(c);
  return e;
}

// ---------------------------------------------------------------- thumbnails

/**
 * Object URLs for thumbnails, fetched lazily (when the image scrolls into
 * view) with limited concurrency. clear() revokes every URL it created;
 * retain(ids) only those of the other ids.
 */
class ThumbCache {
  constructor(method) {
    this.method = method;
    this.urls = new Map(); // id → Promise<string|null>
    this.created = new Map(); // id → object URL
  }

  get(id) {
    if (!this.urls.has(id)) {
      // Dropped (clear/retain) while loading: the result is discarded.
      const live = () => this.urls.get(id) === p;
      const p = limit(() => call(this.method, id)).then(
        ({ type, bytes }) => {
          if (!live()) return null;
          const url = URL.createObjectURL(new Blob([bytes], { type }));
          this.created.set(id, url);
          return url;
        },
        (err) => {
          if (live()) this.urls.delete(id);
          if (err?.status === 401 || err?.code === "immich_unavailable") showError(err);
          return null;
        },
      );
      this.urls.set(id, p);
    }
    return this.urls.get(id);
  }

  /** The object URL if already loaded (no flicker on re-render). */
  ready(id) {
    return this.created.get(id) || null;
  }

  /** Forgets (and revokes) everything but the given ids. */
  retain(ids) {
    for (const id of [...this.urls.keys()]) {
      if (ids.has(id)) continue;
      this.urls.delete(id);
      const u = this.created.get(id);
      if (u) URL.revokeObjectURL(u);
      this.created.delete(id);
    }
  }

  clear() {
    this.retain(new Set());
  }
}

const MAX_PARALLEL = 6;
let running = 0;
const queue = [];

function limit(fn) {
  return new Promise((resolve, reject) => {
    queue.push({ fn, resolve, reject });
    pump();
  });
}

function pump() {
  while (running < MAX_PARALLEL && queue.length > 0) {
    const { fn, resolve, reject } = queue.shift();
    running++;
    fn()
      .then(resolve, reject)
      .finally(() => {
        running--;
        pump();
      });
  }
}

const faces = new ThumbCache("personThumbnail");
const pickerFaces = new ThumbCache("personThumbnail");
const photos = new ThumbCache("assetThumbnail");
// Cart and phone photo thumbnails, keyed by API path (thumbUrl).
const files = new ThumbCache("fileBlob");

const caches = { face: faces, pickerFace: pickerFaces, photo: photos, file: files };

const lazy = new IntersectionObserver(
  (entries) => {
    for (const entry of entries) {
      if (!entry.isIntersecting) continue;
      const img = entry.target;
      lazy.unobserve(img);
      caches[img.dataset.kind].get(img.dataset.id).then((url) => {
        if (url && img.isConnected) img.src = url;
      });
    }
  },
  { rootMargin: "200px" },
);

/** Replaces node's children, unobserving the images that go away. */
function setChildren(node, children = []) {
  for (const img of node.querySelectorAll("img")) lazy.unobserve(img);
  node.replaceChildren(...children);
}

function thumbImg(kind, id, className, alt = "") {
  const img = el("img", { class: className, alt });
  img.dataset.kind = kind;
  img.dataset.id = id;
  const url = caches[kind].ready(id);
  if (url) img.src = url;
  else lazy.observe(img);
  return img;
}

// ---------------------------------------------------------------- state

const state = {
  people: [], // [{immichId, name}]
  person: null, // selected {immichId, name}
  saved: new Set(),
  nextPage: 0,
  loading: false,
  viewGen: 0,
};

// ---------------------------------------------------------------- people

async function loadPeople() {
  try {
    state.people = await call("people");
  } catch (err) {
    showError(err);
    return;
  }
  renderPeople();
  if (state.person && !state.people.some((p) => p.immichId === state.person.immichId)) closePerson();
}

function renderPeople() {
  const list = $("people");
  const filter = $("people-filter");
  // The filter only shows up for a long list; hiding it also clears it.
  filter.hidden = state.people.length <= PEOPLE_FILTER_MIN;
  if (filter.hidden) filter.value = "";
  const shown = filterPeople(state.people, filter.value);
  const items = [];
  for (const p of shown) {
    const selected = state.person?.immichId === p.immichId;
    const btn = el("button", { type: "button", class: selected ? "selected" : "", title: p.name, onclick: () => openPerson(p) }, [
      thumbImg("face", p.immichId, "face"),
      el("span", { text: p.name }),
    ]);
    items.push(el("li", {}, [btn]));
  }
  setChildren(list, items);
  $("people-empty").hidden = state.people.length > 0;
  $("people-nomatch").hidden = state.people.length === 0 || shown.length > 0;
}

// ---------------------------------------------------------------- picker

let pickerPage = 1;
// Bumped on open/close and on every search change: a page or search result
// answered for an older picker or query is dropped.
let pickerGen = 0;
let pickerLoading = false;
// Current Immich search ("" = the paginated list of everyone).
let pickerSearch = "";

const debouncedPickerSearch = debounce(() => setPickerSearch(pickerQuery($("picker-search").value)), SEARCH_DEBOUNCE_MS);

function resetPickerList() {
  pickerGen++;
  pickerLoading = false;
  pickerPage = 1;
  $("picker-more").hidden = true;
  $("picker-status").textContent = "";
  setChildren($("picker-list"));
}

function openPicker() {
  debouncedPickerSearch.cancel();
  pickerFaces.clear();
  $("picker").hidden = false;
  $("picker-search").value = "";
  pickerSearch = "";
  resetPickerList();
  loadPickerPage();
  $("picker-search").focus();
}

function closePicker() {
  debouncedPickerSearch.cancel();
  pickerGen++;
  pickerLoading = false;
  $("picker").hidden = true;
  $("picker-search").value = "";
  pickerSearch = "";
  setChildren($("picker-list"));
  pickerFaces.clear();
}

/** Switches the picker to the results for q, or back to the full list when q is "". */
function setPickerSearch(q) {
  if ($("picker").hidden || q === pickerSearch) return;
  pickerSearch = q;
  resetPickerList();
  if (q === "") loadPickerPage();
  else searchPicker(q);
}

async function searchPicker(q) {
  const gen = pickerGen;
  $("picker-status").textContent = "Recherche…";
  let res;
  try {
    res = await call("searchImmichPeople", q);
  } catch (err) {
    if (gen !== pickerGen) return;
    $("picker-status").textContent = errorMessage(err);
    showError(err);
    return;
  }
  if (gen !== pickerGen) return;
  appendPickerPeople(res.people);
  $("picker-status").textContent = res.people.length === 0 ? "Aucune personne trouvée." : "";
}

function appendPickerPeople(people) {
  const registered = new Set(state.people.map((p) => p.immichId));
  for (const p of people) {
    if (!p.name) continue;
    const btn = el("button", { type: "button", title: p.name }, [thumbImg("pickerFace", p.id, "face"), el("span", { text: p.name })]);
    btn.disabled = registered.has(p.id);
    btn.addEventListener("click", () => addPerson(p, btn));
    $("picker-list").append(el("li", {}, [btn]));
  }
}

async function loadPickerPage() {
  if (pickerLoading || pickerSearch !== "") return;
  const gen = pickerGen;
  pickerLoading = true;
  $("picker-more").hidden = true;
  $("picker-status").textContent = "Chargement…";
  let res;
  try {
    res = await call("immichPeople", pickerPage);
  } catch (err) {
    if (gen !== pickerGen) return;
    pickerLoading = false;
    $("picker-status").textContent = errorMessage(err);
    showError(err);
    return;
  }
  if (gen !== pickerGen) return;
  pickerLoading = false;
  $("picker-status").textContent = "";
  appendPickerPeople(res.people);
  if (res.people.length === 0 && pickerPage === 1) $("picker-status").textContent = "Aucune personne nommée dans Immich.";
  if (res.hasNext) {
    pickerPage++;
    $("picker-more").hidden = false;
  }
}

async function addPerson(p, btn) {
  btn.disabled = true;
  try {
    await call("addPerson", p.id, p.name);
  } catch (err) {
    btn.disabled = false;
    showError(err);
    return;
  }
  toast(`${p.name} ajouté·e`);
  await loadPeople();
}

// ---------------------------------------------------------------- person view

function closePerson() {
  state.viewGen++;
  state.person = null;
  photos.clear();
  $("person").hidden = true;
  setChildren($("grid"));
  setChildren($("saved"));
  renderPeople();
}

async function openPerson(p) {
  closePicker();
  state.viewGen++;
  const gen = state.viewGen;
  photos.clear();
  state.person = p;
  state.saved = new Set();
  state.nextPage = 1;
  state.loading = false;
  renderPeople();
  $("person").hidden = false;
  $("person-name").textContent = p.name;
  resetRemoveButton();
  setChildren($("grid"));
  setChildren($("saved"));
  $("grid-status").textContent = "";
  try {
    const ids = await call("saved", p.immichId);
    if (gen !== state.viewGen) return;
    state.saved = new Set(ids);
    renderSaved();
  } catch (err) {
    if (gen === state.viewGen) showError(err);
  }
  if (gen === state.viewGen) loadNextPage();
}

function photoTile(id) {
  const tile = el("div", { class: "tile" }, [
    thumbImg("photo", id, "", "Photo"),
    el("span", { class: "star", text: "★" }),
    el("button", { type: "button", class: "add", title: "Ajouter au panier", text: "+", onclick: () => addToCart("immich", id) }),
  ]);
  tile.dataset.id = id;
  tile.classList.toggle("saved", state.saved.has(id));
  tile.querySelector("img").addEventListener("click", () => toggleSaved(id));
  tile.querySelector("img").title = "Mettre de côté / retirer";
  return tile;
}

function renderSaved() {
  const strip = $("saved");
  setChildren(strip, [...state.saved].map(photoTile));
  $("saved-count").textContent = String(state.saved.size);
  $("saved-empty").hidden = state.saved.size > 0;
  for (const tile of $("grid").children) tile.classList.toggle("saved", state.saved.has(tile.dataset.id));
}

async function loadNextPage() {
  if (state.loading || !state.person || state.nextPage === 0) return;
  const gen = state.viewGen;
  const personId = state.person.immichId;
  state.loading = true;
  $("grid-status").textContent = "Chargement…";
  try {
    const res = await call("personAssets", personId, state.nextPage);
    if (gen !== state.viewGen) return;
    for (const a of res.assets) {
      if (a.saved) state.saved.add(a.id);
      $("grid").append(photoTile(a.id));
    }
    state.nextPage = res.nextPage;
    if (res.assets.some((a) => a.saved)) renderSaved();
    $("grid-status").textContent = state.nextPage === 0 && $("grid").children.length === 0 ? "Aucune photo." : "";
  } catch (err) {
    if (gen !== state.viewGen) return;
    $("grid-status").textContent = errorMessage(err);
    showError(err);
    state.nextPage = 0; // stop paginating until the person is reopened
    return;
  } finally {
    if (gen === state.viewGen) state.loading = false;
  }
  // Fire again if the sentinel is still visible (short page).
  pager.unobserve($("grid-sentinel"));
  pager.observe($("grid-sentinel"));
}

const pager = new IntersectionObserver((entries) => {
  if (entries.some((e) => e.isIntersecting)) loadNextPage();
});

async function toggleSaved(id) {
  const personId = state.person.immichId;
  const wasSaved = state.saved.has(id);
  try {
    await call(wasSaved ? "unsave" : "save", personId, id);
  } catch (err) {
    showError(err);
    return;
  }
  if (state.person?.immichId !== personId) return;
  if (wasSaved) state.saved.delete(id);
  else state.saved.add(id);
  renderSaved();
}

async function addToCart(kind, ref) {
  try {
    await call("addToCart", kind, ref);
  } catch (err) {
    showError(err, err?.code === "cart_full" ? cartFullMessage(liveState.cart) : undefined);
    return;
  }
  toast("Ajoutée au panier");
}

let removeTimer;
function resetRemoveButton() {
  clearTimeout(removeTimer);
  const b = $("person-remove");
  b.textContent = "Retirer";
  b.classList.remove("danger");
  b.dataset.armed = "";
}

async function removePerson() {
  const b = $("person-remove");
  if (!b.dataset.armed) {
    b.dataset.armed = "1";
    b.textContent = "Confirmer ?";
    b.classList.add("danger");
    removeTimer = setTimeout(resetRemoveButton, 3000);
    return;
  }
  resetRemoveButton();
  const p = state.person;
  try {
    await call("removePerson", p.immichId);
  } catch (err) {
    showError(err);
    return;
  }
  closePerson();
  await loadPeople();
}

// ---------------------------------------------------------------- confirm

/**
 * Two-click confirmation for a static button: the first click arms it
 * ("Confirmer ?" for 3 s), the second runs action. Returns a reset function.
 */
function confirmButton(btn, action) {
  const idle = btn.textContent;
  let timer;
  const reset = () => {
    clearTimeout(timer);
    btn.textContent = idle;
    btn.classList.remove("danger");
    delete btn.dataset.armed;
  };
  btn.addEventListener("click", () => {
    if (!btn.dataset.armed) {
      btn.dataset.armed = "1";
      btn.textContent = "Confirmer ?";
      btn.classList.add("danger");
      timer = setTimeout(reset, 3000);
      return;
    }
    reset();
    action();
  });
  return reset;
}

// ---------------------------------------------------------------- cart & phone

let signedIn = false;
const liveState = { cart: null, phone: null };
let opening = false;
// Progress text of "Ouvrir dans ChatGPT" (from the background's openProgress).
const OPEN_STEPS = { prepare: "Préparation des photos…", open: "Ouverture de ChatGPT…", attach: "Ouverture de ChatGPT…" };
let openStep = null;
// Phone photo whose 🗑 waits for the confirming click (survives re-renders).
let armedPhone = null;
let armedPhoneTimer;

/** Shows or hides the "live updates interrupted" indicator. */
function setLiveInterrupted(on) {
  $("live-stale").hidden = !on;
}

/**
 * Applies a {cart, phone} state from the background; null parts are unknown.
 * A broadcast with both parts null means the event stream stopped (or was
 * reset): what is shown may be stale until a state comes back.
 */
function applyState(s, { broadcast = false } = {}) {
  if (!signedIn || !s) return;
  if (broadcast && isStoppedState(s)) {
    setLiveInterrupted(true);
    return;
  }
  let changed = false;
  if (isCartView(s.cart)) {
    liveState.cart = s.cart;
    changed = true;
  }
  if (isPhoneList(s.phone)) {
    liveState.phone = s.phone;
    changed = true;
  }
  if (changed) {
    setLiveInterrupted(false);
    renderLive();
  }
}

async function refreshState() {
  try {
    applyState(await send({ type: "getState" }));
  } catch (err) {
    console.warn("chatgpt-agent: getState", err);
  }
}

function renderLive() {
  renderCart();
  renderPhone();
  // Keep only the object URLs still shown.
  const keep = new Set();
  for (const it of liveState.cart?.items || []) keep.add(it.thumbUrl);
  for (const s of liveState.phone || []) keep.add(phoneThumbUrl(s));
  files.retain(keep);
}

function cartTile(it) {
  const tile = el("div", { class: "tile", title: it.kind === "phone" ? "Photo du téléphone" : "Photo Immich" }, [
    thumbImg("file", it.thumbUrl, "", "Photo"),
    el("button", { type: "button", class: "remove", title: "Retirer du panier", text: "×", onclick: () => removeFromCart(it.id) }),
  ]);
  if (it.kind === "phone") tile.append(el("span", { class: "badge", text: "📱" }));
  return tile;
}

function renderCart() {
  const cart = liveState.cart;
  const items = cart?.items || [];
  $("cart-label").textContent = cartLabel(cart);
  setChildren($("cart-items"), items.map(cartTile));
  $("cart-empty").hidden = !cart || items.length > 0;
  $("cart-clear").disabled = items.length === 0;
  const open = $("cart-open");
  const busy = opening || openStep !== null;
  open.disabled = items.length === 0 || busy;
  open.textContent = busy ? OPEN_STEPS[openStep] || OPEN_STEPS.prepare : "Ouvrir dans ChatGPT";
}

function phoneTile(shot, inCart) {
  const armed = armedPhone === shot.id;
  const when = new Date(shot.createdAt);
  const tile = el("div", { class: "tile", title: Number.isNaN(when.getTime()) ? "" : `Reçue le ${when.toLocaleString("fr-FR")}` }, [
    thumbImg("file", phoneThumbUrl(shot), "", "Photo du téléphone"),
    el("button", {
      type: "button",
      class: armed ? "del danger" : "del",
      title: armed ? "Cliquer encore pour supprimer" : "Supprimer",
      text: armed ? "Confirmer ?" : "🗑",
      onclick: () => deletePhone(shot.id),
    }),
  ]);
  const add = el("button", {
    type: "button",
    class: "add",
    title: inCart ? "Déjà dans le panier" : "Ajouter au panier",
    text: inCart ? "✓" : "+",
    onclick: () => addToCart("phone", shot.id),
  });
  add.disabled = inCart;
  tile.append(add);
  return tile;
}

function renderPhone() {
  const known = liveState.phone !== null;
  const list = phoneNewestFirst(liveState.phone);
  if (armedPhone && !list.some((s) => s.id === armedPhone)) disarmPhone();
  const inCart = cartRefs(liveState.cart, "phone");
  $("phone-count").textContent = known ? String(list.length) : "…";
  setChildren($("phone-grid"), list.map((s) => phoneTile(s, inCart.has(s.id))));
  $("phone-empty").hidden = !known || list.length > 0;
}

function disarmPhone() {
  clearTimeout(armedPhoneTimer);
  armedPhone = null;
}

async function deletePhone(id) {
  if (armedPhone !== id) {
    disarmPhone();
    armedPhone = id;
    armedPhoneTimer = setTimeout(() => {
      armedPhone = null;
      renderPhone();
    }, 3000);
    renderPhone();
    return;
  }
  disarmPhone();
  renderPhone();
  try {
    await call("deletePhone", id);
  } catch (err) {
    showError(err);
  }
  // The new phone list and cart arrive as live events.
}

async function removeFromCart(id) {
  try {
    await call("removeFromCart", id);
  } catch (err) {
    showError(err);
  }
}

async function clearCart() {
  try {
    await call("clearCart");
  } catch (err) {
    showError(err);
  }
}

async function openInChatGPT() {
  if (opening || openStep !== null) return;
  // Firefox does not always grant MV3 host permissions (notably when an
  // update adds one): ask for chatgpt.com here, while handling the click —
  // permissions.request() must run within the user gesture, before any await.
  const permission = browser.permissions.request(CHATGPT_ORIGINS);
  opening = true;
  let granted = false;
  try {
    granted = await permission;
  } catch {
    granted = false;
  }
  if (!granted) {
    opening = false;
    showError({ code: "no_permission" }, MESSAGES.noPermission);
    return;
  }
  hideError();
  renderCart();
  let res;
  try {
    res = await browser.runtime.sendMessage({ type: "openInChatGPT" });
  } catch (err) {
    res = { ok: false, error: { status: 0, code: "no_answer" }, message: String(err?.message || err) };
  } finally {
    opening = false;
    renderCart();
  }
  if (res?.ok) {
    if (res.warning) showError({ code: "not_cleared" }, res.warning);
    else toast("Photos jointes dans ChatGPT");
    return;
  }
  // The cart is kept: the background only empties it after a confirmed drop.
  const err = res?.error && typeof res.error === "object" ? res.error : { status: 0, code: "no_answer" };
  showError(err, res?.message || errorMessage(err));
}

function applyOpenProgress(step) {
  openStep = step in OPEN_STEPS ? step : null;
  renderCart();
}

// ---------------------------------------------------------------- QR code

// Bumped on open/close: a token answered for an older panel is dropped.
let qrGen = 0;
let qrTimer = null;
let qrExpiresAt = null;

async function openQr() {
  const gen = ++qrGen;
  clearInterval(qrTimer);
  qrTimer = null;
  $("qr").hidden = false;
  $("qr-img").removeAttribute("src");
  $("qr-url").value = "";
  $("qr-countdown").textContent = "…";
  $("qr-new").disabled = true;
  let res;
  let src;
  try {
    res = await call("uploadToken");
    src = qrDataUrl(res.qrPng);
  } catch (err) {
    if (gen !== qrGen) return;
    closeQr();
    showError(err, err?.status === undefined ? "QR code invalide" : undefined);
    return;
  }
  if (gen !== qrGen) return;
  $("qr-img").src = src;
  $("qr-url").value = res.url;
  qrExpiresAt = res.expiresAt;
  $("qr-validity").textContent = formatValidity(remainingMs(res.expiresAt));
  $("qr-new").disabled = false;
  tickQr();
  if (gen === qrGen) qrTimer = setInterval(tickQr, 1000);
}

function tickQr() {
  const ms = remainingMs(qrExpiresAt);
  if (ms <= 0) {
    closeQr();
    toast("QR code expiré");
    return;
  }
  $("qr-countdown").textContent = formatCountdown(ms);
}

function closeQr() {
  qrGen++;
  clearInterval(qrTimer);
  qrTimer = null;
  qrExpiresAt = null;
  $("qr").hidden = true;
  $("qr-img").removeAttribute("src");
  $("qr-url").value = "";
}

async function copyQrUrl() {
  const input = $("qr-url");
  if (!input.value) return;
  try {
    await navigator.clipboard.writeText(input.value);
    toast("Lien copié");
  } catch {
    input.select();
  }
}

// ---------------------------------------------------------------- session

// While a sidebar is open it asks for the state every 20 s: this keeps the
// background event page (and its event stream) alive, and wakes it up again
// if Firefox suspended it.
const HEARTBEAT_MS = 20_000;
let heartbeat = null;

async function showSignedIn() {
  $("signed-out").hidden = true;
  $("app").hidden = false;
  $("cartbar").hidden = false;
  if (!signedIn) {
    signedIn = true;
    renderLive();
    refreshState();
    heartbeat = setInterval(refreshState, HEARTBEAT_MS);
  }
  await loadPeople();
}

function showSignedOut() {
  signedIn = false;
  clearInterval(heartbeat);
  heartbeat = null;
  closePicker();
  closeQr();
  resetClearButton();
  if (state.person) closePerson();
  faces.clear();
  state.people = [];
  renderPeople();
  disarmPhone();
  liveState.cart = null;
  liveState.phone = null;
  setLiveInterrupted(false);
  renderLive();
  $("app").hidden = true;
  $("cartbar").hidden = true;
  $("signed-out").hidden = false;
}

async function signIn() {
  try {
    await authAction("signIn");
  } catch (err) {
    showError(err);
    $("banner-text").textContent = "Connexion impossible";
    $("banner-signin").hidden = true;
    return;
  }
  hideError();
  await showSignedIn();
}

async function signOut() {
  try {
    await authAction("signOut");
  } catch (err) {
    showError(err);
  }
  hideError();
  showSignedOut();
}

async function init() {
  let status;
  try {
    status = await authAction("status");
  } catch (err) {
    showError(err);
    return;
  }
  if (status.signedIn) await showSignedIn();
  else showSignedOut();
}

function fromExtensionPage(sender) {
  // Content scripts can message extension pages too: only trust ours.
  return sender.id === browser.runtime.id && typeof sender.url === "string" && sender.url.startsWith(browser.runtime.getURL(""));
}

// Live cart/phone state and "Ouvrir dans ChatGPT" progress, broadcast by the background.
browser.runtime.onMessage.addListener((msg, sender) => {
  if (!fromExtensionPage(sender)) return undefined;
  if (msg?.type === "state") applyState(msg, { broadcast: true });
  else if (msg?.type === "openProgress") applyOpenProgress(msg.step);
  return undefined;
});

// Sign-in or sign-out from another window.
browser.storage.onChanged.addListener((changes, area) => {
  if (area !== "local" || !("tokens" in changes)) return;
  const was = Boolean(changes.tokens.oldValue);
  const now = Boolean(changes.tokens.newValue);
  if (was === now) return;
  if (now) {
    hideError();
    showSignedIn();
  } else showSignedOut();
});

// Keep the page content clear of the fixed cart bar.
new ResizeObserver(() => {
  document.body.style.paddingBottom = `${$("cartbar").offsetHeight + 8}px`;
}).observe($("cartbar"));

$("signin").addEventListener("click", signIn);
$("banner-signin").addEventListener("click", signIn);
$("banner-close").addEventListener("click", hideError);
$("signout").addEventListener("click", signOut);
$("add-person").addEventListener("click", openPicker);
$("picker-close").addEventListener("click", closePicker);
$("picker-more").addEventListener("click", loadPickerPage);
$("picker-search").addEventListener("input", debouncedPickerSearch);
$("picker-search").addEventListener("keydown", (e) => {
  if (e.key === "Enter") debouncedPickerSearch.flush();
  else if (e.key === "Escape" && e.target.value !== "") {
    e.preventDefault();
    e.target.value = "";
    debouncedPickerSearch.cancel();
    setPickerSearch("");
  }
});
$("people-filter").addEventListener("input", renderPeople);
$("people-filter").addEventListener("keydown", (e) => {
  if (e.key === "Escape" && e.target.value !== "") {
    e.preventDefault();
    e.target.value = "";
    renderPeople();
  }
});
$("person-remove").addEventListener("click", removePerson);
const resetClearButton = confirmButton($("cart-clear"), clearCart);
$("cart-qr").addEventListener("click", () => ($("qr").hidden ? openQr() : closeQr()));
$("cart-open").addEventListener("click", openInChatGPT);
$("qr-close").addEventListener("click", closeQr);
$("qr-new").addEventListener("click", openQr);
$("qr-copy").addEventListener("click", copyQrUrl);
$("qr-url").addEventListener("focus", (e) => e.target.select());
pager.observe($("grid-sentinel"));

init();
