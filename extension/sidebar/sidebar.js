// Sidebar UI. Never talks to the network: every call goes through the
// background script ({type:"api"} / {type:"auth"} messages). Server and
// Immich data (person names…) are only ever inserted with textContent.

import { errorMessage } from "../lib/api.js";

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

function showError(err) {
  console.warn("chatgpt-agent:", err);
  const signedOut = err?.status === 401;
  $("banner-text").textContent = errorMessage(err);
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
 * view) with limited concurrency. clear() revokes every URL it created.
 */
class ThumbCache {
  constructor(method) {
    this.method = method;
    this.urls = new Map(); // id → Promise<string|null>
    this.created = [];
    this.gen = 0;
  }

  get(id) {
    if (!this.urls.has(id)) {
      const gen = this.gen;
      const p = limit(() => call(this.method, id)).then(
        ({ type, bytes }) => {
          if (gen !== this.gen) return null;
          const url = URL.createObjectURL(new Blob([bytes], { type }));
          this.created.push(url);
          return url;
        },
        (err) => {
          if (gen === this.gen) this.urls.delete(id);
          if (err?.status === 401 || err?.code === "immich_unavailable") showError(err);
          return null;
        },
      );
      this.urls.set(id, p);
    }
    return this.urls.get(id);
  }

  clear() {
    this.gen++;
    for (const u of this.created) URL.revokeObjectURL(u);
    this.created = [];
    this.urls.clear();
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
const photos = new ThumbCache("assetThumbnail");

const lazy = new IntersectionObserver(
  (entries) => {
    for (const entry of entries) {
      if (!entry.isIntersecting) continue;
      const img = entry.target;
      lazy.unobserve(img);
      const cache = img.dataset.kind === "face" ? faces : photos;
      cache.get(img.dataset.id).then((url) => {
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
  lazy.observe(img);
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
  const items = [];
  for (const p of state.people) {
    const selected = state.person?.immichId === p.immichId;
    const btn = el("button", { type: "button", class: selected ? "selected" : "", title: p.name, onclick: () => openPerson(p) }, [
      thumbImg("face", p.immichId, "face"),
      el("span", { text: p.name }),
    ]);
    items.push(el("li", {}, [btn]));
  }
  setChildren(list, items);
  $("people-empty").hidden = state.people.length > 0;
}

// ---------------------------------------------------------------- picker

let pickerPage = 1;

function openPicker() {
  $("picker").hidden = false;
  setChildren($("picker-list"));
  pickerPage = 1;
  loadPickerPage();
}

function closePicker() {
  $("picker").hidden = true;
  setChildren($("picker-list"));
}

async function loadPickerPage() {
  $("picker-more").hidden = true;
  $("picker-status").textContent = "Chargement…";
  let res;
  try {
    res = await call("immichPeople", pickerPage);
  } catch (err) {
    $("picker-status").textContent = errorMessage(err);
    showError(err);
    return;
  }
  $("picker-status").textContent = "";
  const registered = new Set(state.people.map((p) => p.immichId));
  for (const p of res.people) {
    if (!p.name) continue;
    const already = registered.has(p.id);
    const btn = el("button", { type: "button", title: p.name }, [thumbImg("face", p.id, "face"), el("span", { text: p.name })]);
    btn.disabled = already;
    btn.addEventListener("click", () => addPerson(p, btn));
    $("picker-list").append(el("li", {}, [btn]));
  }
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
    el("button", { type: "button", class: "add", title: "Ajouter au panier", text: "+", onclick: () => addToCart(id) }),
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

async function addToCart(id) {
  try {
    await call("addToCart", "immich", id);
  } catch (err) {
    showError(err);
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

// ---------------------------------------------------------------- session

async function showSignedIn() {
  $("signed-out").hidden = true;
  $("app").hidden = false;
  await loadPeople();
}

function showSignedOut() {
  closePicker();
  if (state.person) closePerson();
  faces.clear();
  state.people = [];
  renderPeople();
  $("app").hidden = true;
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

$("signin").addEventListener("click", signIn);
$("banner-signin").addEventListener("click", signIn);
$("banner-close").addEventListener("click", hideError);
$("signout").addEventListener("click", signOut);
$("add-person").addEventListener("click", openPicker);
$("picker-close").addEventListener("click", closePicker);
$("picker-more").addEventListener("click", loadPickerPage);
$("person-remove").addEventListener("click", removePerson);
pager.observe($("grid-sentinel"));

init();
