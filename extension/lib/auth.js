// OpenID Connect sign-in with PKCE (RFC 7636) and token storage/refresh.
// Pure: browser APIs (storage, identity, fetch) are injected.

/** Refresh the access token when it has less than this left (ms). */
export const REFRESH_MARGIN_MS = 60_000;

/**
 * storage.local key of {refreshToken, tokenEndpoint}: present while signed in
 * (background.js and the sidebar watch it).
 */
export const STORAGE_KEY = "tokens";
/** storage.session key of {accessToken, expiresAt} (memory only). */
export const ACCESS_KEY = "access";

/** Thrown when there is no usable session: the user must sign in again. */
export class SignedOutError extends Error {
  constructor(message = "signed_out") {
    super(message);
    this.name = "SignedOutError";
  }
}

function base64url(bytes) {
  let s = "";
  for (const b of bytes) s += String.fromCharCode(b);
  return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function randomString(nBytes = 32) {
  return base64url(crypto.getRandomValues(new Uint8Array(nBytes)));
}

/** S256 code challenge: base64url(SHA-256(verifier)). */
export async function challengeFor(verifier) {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(verifier));
  return base64url(new Uint8Array(digest));
}

/** A fresh PKCE pair; the verifier is 32 random bytes in base64url (43 chars). */
export async function createPkce() {
  const verifier = randomString(32);
  return { verifier, challenge: await challengeFor(verifier) };
}

/** Authorization request URL for the code flow with PKCE S256. */
export function authorizeUrl({ endpoint, clientId, redirectUri, challenge, state, scope = "openid" }) {
  const u = new URL(endpoint);
  const p = u.searchParams;
  p.set("response_type", "code");
  p.set("client_id", clientId);
  p.set("redirect_uri", redirectUri);
  p.set("scope", scope);
  p.set("code_challenge", challenge);
  p.set("code_challenge_method", "S256");
  p.set("state", state);
  return u.href;
}

/**
 * Extracts the authorization code from the redirect URL. Throws on an
 * `error=` answer, a state mismatch or a missing code.
 */
export function parseRedirect(url, expectedState) {
  const u = new URL(url);
  // Keycloak answers in the query by default; accept a fragment too.
  const p = u.search ? u.searchParams : new URLSearchParams(u.hash.slice(1));
  const error = p.get("error");
  if (error) throw new Error(`authorization failed: ${error}`);
  if (p.get("state") !== expectedState) throw new Error("authorization failed: state mismatch");
  const code = p.get("code");
  if (!code) throw new Error("authorization failed: no code");
  return code;
}

/** Fetches the issuer's OpenID configuration and checks its issuer. */
export async function discover(issuer, fetch) {
  const res = await fetch(`${issuer}/.well-known/openid-configuration`);
  if (!res.ok) throw new Error(`discovery failed: HTTP ${res.status}`);
  const conf = await res.json();
  if (conf.issuer !== issuer) throw new Error("discovery failed: issuer mismatch");
  if (!conf.authorization_endpoint || !conf.token_endpoint) throw new Error("discovery failed: missing endpoints");
  return conf;
}

/** Error answered by the token endpoint (HTTP 4xx/5xx). */
class TokenEndpointError extends Error {
  constructor(status, code) {
    super(`token endpoint: HTTP ${status} ${code || ""}`.trim());
    this.status = status;
    this.code = code;
  }
}

async function tokenRequest(fetch, endpoint, params) {
  const res = await fetch(endpoint, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams(params).toString(),
  });
  let body = {};
  try {
    body = await res.json();
  } catch {
    // keep {}
  }
  if (!res.ok) throw new TokenEndpointError(res.status, body.error);
  if (!body.access_token || !(body.expires_in > 0)) throw new TokenEndpointError(res.status, "invalid_response");
  return body;
}

/** OAuth errors meaning the refresh token (or the client) is no longer accepted. */
const REFUSED_CODES = new Set(["invalid_grant", "invalid_client"]);

/** True when a refresh failure means the session is over (RFC 6749 §5.2). */
function refreshRefused(err) {
  if (!(err instanceof TokenEndpointError)) return false;
  return err.status === 400 || err.status === 401 || REFUSED_CODES.has(err.code);
}

/**
 * Session: sign-in, token storage and refresh.
 *
 * deps: issuer, clientId, redirectUri, storage (browser.storage.local-like:
 * get/set/remove; keeps the refresh token and the token endpoint),
 * sessionStorage (browser.storage.session-like, memory only: keeps the
 * access token), fetch, now, launchWebAuthFlow (browser.identity's).
 * Without an access token in sessionStorage (browser restarted), the first
 * getToken() refreshes.
 */
export function createSession({
  issuer,
  clientId,
  redirectUri,
  storage,
  sessionStorage,
  fetch,
  now = Date.now,
  launchWebAuthFlow,
}) {
  let refreshing = null;
  let signingIn = null;

  /** {refreshToken, tokenEndpoint, accessToken, expiresAt} or null. */
  async function load() {
    const saved = (await storage.get(STORAGE_KEY))[STORAGE_KEY];
    if (!saved) return null;
    let access = (await sessionStorage.get(ACCESS_KEY))[ACCESS_KEY] || null;
    if ("accessToken" in saved || "expiresAt" in saved) {
      // Saved by a previous version: move the access token out of storage.local.
      if (!access && saved.accessToken) access = { accessToken: saved.accessToken, expiresAt: saved.expiresAt };
      if (access) await sessionStorage.set({ [ACCESS_KEY]: access });
      await storage.set({ [STORAGE_KEY]: { refreshToken: saved.refreshToken ?? null, tokenEndpoint: saved.tokenEndpoint } });
    }
    return {
      refreshToken: saved.refreshToken ?? null,
      tokenEndpoint: saved.tokenEndpoint,
      accessToken: access?.accessToken ?? null,
      expiresAt: access?.accessToken ? access.expiresAt : 0,
    };
  }

  async function store(body, tokenEndpoint, previous) {
    const tokens = {
      accessToken: body.access_token,
      refreshToken: body.refresh_token || previous?.refreshToken || null,
      expiresAt: now() + body.expires_in * 1000,
      tokenEndpoint,
    };
    await sessionStorage.set({ [ACCESS_KEY]: { accessToken: tokens.accessToken, expiresAt: tokens.expiresAt } });
    // storage.local only changes with the refresh token (rotation, sign-in):
    // its listeners see a sign-in, not every refresh.
    if (!previous || previous.refreshToken !== tokens.refreshToken || previous.tokenEndpoint !== tokenEndpoint) {
      await storage.set({ [STORAGE_KEY]: { refreshToken: tokens.refreshToken, tokenEndpoint } });
    }
    return tokens;
  }

  async function signOut() {
    await sessionStorage.remove(ACCESS_KEY);
    await storage.remove(STORAGE_KEY);
  }

  async function refresh(tokens) {
    if (!tokens.refreshToken) {
      await signOut();
      throw new SignedOutError();
    }
    let body;
    try {
      body = await tokenRequest(fetch, tokens.tokenEndpoint, {
        grant_type: "refresh_token",
        refresh_token: tokens.refreshToken,
        client_id: clientId,
      });
    } catch (err) {
      // The identity provider refused the refresh token (expired session,
      // revoked…): the user must sign in again. Anything else (network error,
      // 5xx, rate limiting, a proxy page…) keeps the tokens so that a later
      // attempt can succeed.
      if (refreshRefused(err)) {
        await signOut();
        throw new SignedOutError();
      }
      throw err;
    }
    return store(body, tokens.tokenEndpoint, tokens);
  }

  /** Refreshes once for all concurrent callers. */
  function refreshShared(tokens) {
    if (!refreshing) {
      refreshing = refresh(tokens).finally(() => {
        refreshing = null;
      });
    }
    return refreshing;
  }

  /** A valid access token, refreshed when < REFRESH_MARGIN_MS is left. */
  async function getToken() {
    const tokens = await load();
    if (!tokens) throw new SignedOutError();
    if (tokens.expiresAt - now() > REFRESH_MARGIN_MS) return tokens.accessToken;
    return (await refreshShared(tokens)).accessToken;
  }

  /**
   * Refreshes now, whatever the expiry (the service refused the access
   * token). Rejects with SignedOutError when the session is over.
   */
  async function forceRefresh() {
    const tokens = await load();
    if (!tokens) throw new SignedOutError();
    await refreshShared(tokens);
  }

  /**
   * Interactive sign-in (opens the Keycloak login window). Concurrent calls
   * (two sidebars, a double click) share the same flow.
   */
  function signIn() {
    if (!signingIn) {
      signingIn = doSignIn().finally(() => {
        signingIn = null;
      });
    }
    return signingIn;
  }

  async function doSignIn() {
    const conf = await discover(issuer, fetch);
    const { verifier, challenge } = await createPkce();
    const state = randomString(16);
    const redirect = await launchWebAuthFlow({
      url: authorizeUrl({ endpoint: conf.authorization_endpoint, clientId, redirectUri, challenge, state }),
      interactive: true,
    });
    const code = parseRedirect(redirect, state);
    const body = await tokenRequest(fetch, conf.token_endpoint, {
      grant_type: "authorization_code",
      code,
      redirect_uri: redirectUri,
      client_id: clientId,
      code_verifier: verifier,
    });
    await store(body, conf.token_endpoint, null);
  }

  async function isSignedIn() {
    return (await load()) !== null;
  }

  return { signIn, signOut, getToken, forceRefresh, isSignedIn };
}
