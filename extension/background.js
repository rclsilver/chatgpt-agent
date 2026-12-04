// Background script: the only part of the extension that talks to the
// network. Holds the Keycloak session and the browser's single live event
// stream, and answers the sidebar's messages:
//   {type:"auth", action:"status"|"signIn"|"signOut"}
//   {type:"api", method, args}
//   {type:"getState"} → current {cart, phone} (null until known)
// with {result} or {error:{status, code, reason?, message?}}. Binary results
// (thumbnails) are sent as {type, bytes: ArrayBuffer}.
//   {type:"openInChatGPT"} → {ok:true, warning?} | {ok:false, error:{status, code}, message}
// Every cart/phone change is broadcast to the open sidebars as
//   {type:"state", cart, phone}
// and the progress of "Ouvrir dans ChatGPT" as
//   {type:"openProgress", step:"prepare"|"open"|"attach"|"done"}.

import { OIDC_CLIENT_ID, OIDC_ISSUER, SERVICE_URL } from "./lib/config.js";
import { createSession, SignedOutError } from "./lib/auth.js";
import { ApiError, createApi } from "./lib/api.js";
import { createStateStore } from "./lib/state.js";
import { createLiveEvents } from "./lib/live.js";
import { createOpener, isChatGPTLoaded } from "./lib/openchat.js";

const fetchFn = (...args) => fetch(...args);

const session = createSession({
  issuer: OIDC_ISSUER,
  clientId: OIDC_CLIENT_ID,
  redirectUri: browser.identity.getRedirectURL(),
  storage: browser.storage.local,
  sessionStorage: browser.storage.session,
  fetch: fetchFn,
  launchWebAuthFlow: (details) => browser.identity.launchWebAuthFlow(details),
});

const api = createApi({ baseUrl: SERVICE_URL, getToken: session.getToken, fetch: fetchFn });

// ---------------------------------------------------------------- live state

const store = createStateStore();
const live = createLiveEvents({ api, session, store });

store.subscribe(({ cart, phone }) => {
  // Rejects when no sidebar is open: nothing to do.
  browser.runtime.sendMessage({ type: "state", cart, phone }).catch(() => {});
});

// Sign-in or sign-out (from any window, or a refused refresh token).
browser.storage.onChanged.addListener((changes, area) => {
  if (area !== "local" || !("tokens" in changes)) return;
  if (changes.tokens.newValue) live.start();
  else live.stop();
});

// The event page may have been suspended, or the browser restarted (the
// access token only lives in storage.session): get an access token, then
// reopen the stream.
session.isSignedIn().then(async (signedIn) => {
  if (!signedIn) return;
  try {
    await session.getToken();
  } catch (err) {
    if (err instanceof SignedOutError) return; // refresh token refused
    // Network error…: the stream retries and refreshes on its own.
  }
  live.start();
});

// ---------------------------------------------------------------- ChatGPT tab

const TAB_LOAD_TIMEOUT_MS = 30_000;
// The content script gives up after 20 s; this only guards against a tab
// that never answers.
const ATTACH_TIMEOUT_MS = 40_000;

function withTimeout(promise, ms, code) {
  let timer;
  return Promise.race([
    promise,
    new Promise((_, reject) => (timer = setTimeout(() => reject(new Error(code)), ms))),
  ]).finally(() => clearTimeout(timer));
}

/** Opens url in a new tab and resolves its id once it has loaded. */
async function openTab(url) {
  const tab = await browser.tabs.create({ url });
  let onUpdated;
  let onRemoved;
  const loaded = new Promise((resolve, reject) => {
    onUpdated = (tabId, _change, t) => {
      if (tabId === tab.id && isChatGPTLoaded(t)) resolve(tab.id);
    };
    onRemoved = (tabId) => {
      if (tabId === tab.id) reject(new Error("tab_closed"));
    };
    browser.tabs.onUpdated.addListener(onUpdated, { tabId: tab.id, properties: ["status", "url"] });
    browser.tabs.onRemoved.addListener(onRemoved);
  });
  try {
    // Already loaded before the listener was added?
    const now = await browser.tabs.get(tab.id);
    if (isChatGPTLoaded(now)) return tab.id;
    return await withTimeout(loaded, TAB_LOAD_TIMEOUT_MS, "tab_timeout");
  } finally {
    browser.tabs.onUpdated.removeListener(onUpdated);
    browser.tabs.onRemoved.removeListener(onRemoved);
  }
}

/** Injects the content script into the tab and asks it to attach files. */
async function attachInTab(tabId, files) {
  await browser.scripting.executeScript({ target: { tabId }, files: ["/lib/drop.js", "/content/chatgpt.js"] });
  return withTimeout(browser.tabs.sendMessage(tabId, { type: "attach", files }), ATTACH_TIMEOUT_MS, "attach_timeout");
}

const opener = createOpener({
  api,
  openTab,
  attach: attachInTab,
  toError,
  notify: (step) => browser.runtime.sendMessage({ type: "openProgress", step }).catch(() => {}),
});

// ---------------------------------------------------------------- messages

// Methods the sidebar may call (events go through the background only).
const API_METHODS = new Set([
  "immichPeople",
  "searchImmichPeople",
  "people",
  "addPerson",
  "removePerson",
  "personAssets",
  "saved",
  "save",
  "unsave",
  "cart",
  "addToCart",
  "removeFromCart",
  "clearCart",
  "phone",
  "deletePhone",
  "uploadToken",
  "personThumbnail",
  "assetThumbnail",
  "fileBlob",
]);

function toError(err) {
  if (err instanceof SignedOutError) return { status: 401, code: "signed_out" };
  if (err instanceof ApiError) {
    const e = { status: err.status, code: err.code };
    if (err.reason) e.reason = err.reason;
    return e;
  }
  return { status: 0, code: "client_error", message: String(err?.message || err) };
}

async function callApi(method, args) {
  if (!API_METHODS.has(method)) throw new Error(`unknown method ${method}`);
  return api[method](...(Array.isArray(args) ? args : []));
}

async function auth(action) {
  switch (action) {
    case "status":
      return { signedIn: await session.isSignedIn() };
    case "signIn":
      await session.signIn();
      live.start(); // also after a re-sign-in that kept the session
      return { signedIn: true };
    case "signOut":
      await session.signOut();
      live.stop();
      return { signedIn: false };
    default:
      throw new Error(`unknown auth action ${action}`);
  }
}

async function getState() {
  // Opening a sidebar wakes the event page up: make sure the stream runs.
  if (!live.running() && (await session.isSignedIn())) live.start();
  return store.get();
}

function fromExtensionPage(sender) {
  // Content scripts (on chatgpt.com) must not reach the API through here.
  return sender.id === browser.runtime.id && typeof sender.url === "string" && sender.url.startsWith(browser.runtime.getURL(""));
}

browser.runtime.onMessage.addListener((msg, sender) => {
  if (!fromExtensionPage(sender) || !msg || typeof msg !== "object") return undefined;
  if (msg.type === "openInChatGPT") return opener.open();
  let work;
  if (msg.type === "api") work = () => callApi(msg.method, msg.args);
  else if (msg.type === "auth") work = () => auth(msg.action);
  else if (msg.type === "getState") work = getState;
  else return undefined;
  return work().then(
    (result) => ({ result }),
    (err) => ({ error: toError(err) }),
  );
});
