// Background script: the only part of the extension that talks to the
// network. Holds the Keycloak session and answers the sidebar's messages:
//   {type:"auth", action:"status"|"signIn"|"signOut"}
//   {type:"api", method, args}
// with {result} or {error:{status, code, reason?, message?}}. Binary results
// (thumbnails) are sent as {type, bytes: ArrayBuffer}.

import { OIDC_CLIENT_ID, OIDC_ISSUER, SERVICE_URL } from "./lib/config.js";
import { createSession, SignedOutError } from "./lib/auth.js";
import { ApiError, createApi } from "./lib/api.js";

const fetchFn = (...args) => fetch(...args);

const session = createSession({
  issuer: OIDC_ISSUER,
  clientId: OIDC_CLIENT_ID,
  redirectUri: browser.identity.getRedirectURL(),
  storage: browser.storage.local,
  fetch: fetchFn,
  launchWebAuthFlow: (details) => browser.identity.launchWebAuthFlow(details),
});

const api = createApi({ baseUrl: SERVICE_URL, getToken: session.getToken, fetch: fetchFn });

// Methods the sidebar may call (events go through the background only).
const API_METHODS = new Set([
  "immichPeople",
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
  const result = await api[method](...(Array.isArray(args) ? args : []));
  if (result instanceof Blob) return { type: result.type, bytes: await result.arrayBuffer() };
  return result;
}

async function auth(action) {
  switch (action) {
    case "status":
      return { signedIn: await session.isSignedIn() };
    case "signIn":
      await session.signIn();
      return { signedIn: true };
    case "signOut":
      await session.signOut();
      return { signedIn: false };
    default:
      throw new Error(`unknown auth action ${action}`);
  }
}

function fromExtensionPage(sender) {
  // Content scripts (on chatgpt.com) must not reach the API through here.
  return sender.id === browser.runtime.id && typeof sender.url === "string" && sender.url.startsWith(browser.runtime.getURL(""));
}

browser.runtime.onMessage.addListener((msg, sender) => {
  if (!fromExtensionPage(sender) || !msg || typeof msg !== "object") return undefined;
  let work;
  if (msg.type === "api") work = () => callApi(msg.method, msg.args);
  else if (msg.type === "auth") work = () => auth(msg.action);
  else return undefined;
  return work().then(
    (result) => ({ result }),
    (err) => ({ error: toError(err) }),
  );
});
