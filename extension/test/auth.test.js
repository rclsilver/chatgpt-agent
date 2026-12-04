import { test } from "node:test";
import assert from "node:assert/strict";
import {
  challengeFor,
  createPkce,
  authorizeUrl,
  parseRedirect,
  discover,
  createSession,
  SignedOutError,
} from "../lib/auth.js";

test("challenge is the base64url SHA-256 of the verifier (RFC 7636 vector)", async () => {
  assert.equal(
    await challengeFor("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"),
    "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
  );
});

test("createPkce returns a 43-char base64url verifier and its challenge", async () => {
  const { verifier, challenge } = await createPkce();
  assert.match(verifier, /^[A-Za-z0-9_-]{43}$/);
  assert.equal(challenge, await challengeFor(verifier));
  const other = await createPkce();
  assert.notEqual(other.verifier, verifier);
});

test("authorizeUrl builds a code + S256 request", () => {
  const u = new URL(
    authorizeUrl({
      endpoint: "https://sso.example/auth/realms/r/protocol/openid-connect/auth",
      clientId: "chatgpt-agent",
      redirectUri: "https://abc.extensions.allizom.org/",
      challenge: "CH",
      state: "ST",
    }),
  );
  assert.equal(u.origin + u.pathname, "https://sso.example/auth/realms/r/protocol/openid-connect/auth");
  const p = u.searchParams;
  assert.equal(p.get("response_type"), "code");
  assert.equal(p.get("client_id"), "chatgpt-agent");
  assert.equal(p.get("redirect_uri"), "https://abc.extensions.allizom.org/");
  assert.equal(p.get("scope"), "openid");
  assert.equal(p.get("code_challenge"), "CH");
  assert.equal(p.get("code_challenge_method"), "S256");
  assert.equal(p.get("state"), "ST");
});

test("parseRedirect returns the code when the state matches", () => {
  assert.equal(parseRedirect("https://x.extensions.allizom.org/?state=ST&code=C1&iss=foo", "ST"), "C1");
});

test("parseRedirect throws on state mismatch", () => {
  assert.throws(() => parseRedirect("https://x/?state=OTHER&code=C1", "ST"), /state/);
});

test("parseRedirect throws on error param", () => {
  assert.throws(() => parseRedirect("https://x/?state=ST&error=access_denied", "ST"), /access_denied/);
});

test("parseRedirect throws without code", () => {
  assert.throws(() => parseRedirect("https://x/?state=ST", "ST"), /code/);
});

function jsonResponse(status, body) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

test("discover fetches the configuration and checks the issuer", async () => {
  const issuer = "https://sso.example/auth/realms/r";
  const calls = [];
  const fetch = async (url) => {
    calls.push(url);
    return jsonResponse(200, { issuer, authorization_endpoint: "A", token_endpoint: "T" });
  };
  const conf = await discover(issuer, fetch);
  assert.equal(calls[0], issuer + "/.well-known/openid-configuration");
  assert.equal(conf.token_endpoint, "T");

  const bad = async () => jsonResponse(200, { issuer: "https://evil", authorization_endpoint: "A", token_endpoint: "T" });
  await assert.rejects(discover(issuer, bad), /issuer/);
});

function memoryStorage(initial = {}) {
  const data = { ...initial };
  return {
    data,
    async get(key) {
      return key in data ? { [key]: data[key] } : {};
    },
    async set(obj) {
      Object.assign(data, obj);
    },
    async remove(key) {
      delete data[key];
    },
  };
}

const ISSUER = "https://sso.example/auth/realms/r";

/**
 * A session whose storage.local holds tokens' refresh token and endpoint and
 * whose storage.session holds its access token (unless restarted: the browser
 * was restarted, storage.session is empty). local, when given, is the raw
 * storage.local content instead.
 */
function sessionWith({ tokens, local, restarted = false, fetch, now = () => 1_000_000, launch } = {}) {
  let localData = local ?? {};
  let sessionData = {};
  if (tokens) {
    localData = { tokens: { refreshToken: tokens.refreshToken, tokenEndpoint: tokens.tokenEndpoint } };
    if (!restarted) sessionData = { access: { accessToken: tokens.accessToken, expiresAt: tokens.expiresAt } };
  }
  const storage = memoryStorage(localData);
  const sessionStorage = memoryStorage(sessionData);
  const sets = [];
  const set = storage.set;
  storage.set = async (obj) => {
    sets.push(obj);
    return set(obj);
  };
  const session = createSession({
    issuer: ISSUER,
    clientId: "chatgpt-agent",
    redirectUri: "https://abc.extensions.allizom.org/",
    storage,
    sessionStorage,
    fetch,
    now,
    launchWebAuthFlow: launch,
  });
  return { session, storage, sessionStorage, localSets: sets };
}

test("getToken returns the stored token while more than 60 s are left", async () => {
  const fetch = async () => assert.fail("no network expected");
  const { session } = sessionWith({
    tokens: { accessToken: "A", refreshToken: "R", expiresAt: 1_000_000 + 61_000, tokenEndpoint: "T" },
    fetch,
  });
  assert.equal(await session.getToken(), "A");
});

test("getToken without tokens throws SignedOutError", async () => {
  const { session } = sessionWith({ fetch: async () => assert.fail() });
  await assert.rejects(session.getToken(), SignedOutError);
});

test("getToken refreshes when less than 60 s are left, once for concurrent callers", async () => {
  let calls = 0;
  let body;
  const fetch = async (url, init) => {
    calls++;
    assert.equal(url, "T");
    body = new URLSearchParams(init.body);
    await new Promise((r) => setTimeout(r, 10));
    return jsonResponse(200, { access_token: "A2", refresh_token: "R2", expires_in: 300 });
  };
  const { session, storage, sessionStorage } = sessionWith({
    tokens: { accessToken: "A", refreshToken: "R", expiresAt: 1_000_000 + 59_000, tokenEndpoint: "T" },
    fetch,
  });
  const [a, b] = await Promise.all([session.getToken(), session.getToken()]);
  assert.equal(a, "A2");
  assert.equal(b, "A2");
  assert.equal(calls, 1);
  assert.equal(body.get("grant_type"), "refresh_token");
  assert.equal(body.get("refresh_token"), "R");
  assert.equal(body.get("client_id"), "chatgpt-agent");
  assert.equal(sessionStorage.data.access.accessToken, "A2");
  assert.equal(sessionStorage.data.access.expiresAt, 1_000_000 + 300_000);
  assert.deepEqual(storage.data.tokens, { refreshToken: "R2", tokenEndpoint: "T" });
});

test("a rejected refresh signs out", async () => {
  const fetch = async () => jsonResponse(400, { error: "invalid_grant" });
  const { session, storage, sessionStorage } = sessionWith({
    tokens: { accessToken: "A", refreshToken: "R", expiresAt: 0, tokenEndpoint: "T" },
    fetch,
  });
  await assert.rejects(session.getToken(), SignedOutError);
  assert.equal(storage.data.tokens, undefined);
  assert.equal(sessionStorage.data.access, undefined);
  assert.equal(await session.isSignedIn(), false);
});

test("a network error during refresh keeps the tokens", async () => {
  const fetch = async () => {
    throw new TypeError("NetworkError");
  };
  const { session, storage } = sessionWith({
    tokens: { accessToken: "A", refreshToken: "R", expiresAt: 0, tokenEndpoint: "T" },
    fetch,
  });
  await assert.rejects(session.getToken(), (err) => !(err instanceof SignedOutError));
  assert.equal(storage.data.tokens.refreshToken, "R");
});

test("signIn runs the PKCE flow and stores the tokens", async () => {
  let tokenBody;
  const fetch = async (url, init) => {
    if (url.endsWith("/.well-known/openid-configuration")) {
      return jsonResponse(200, { issuer: ISSUER, authorization_endpoint: "https://sso.example/auth", token_endpoint: "https://sso.example/token" });
    }
    assert.equal(url, "https://sso.example/token");
    tokenBody = new URLSearchParams(init.body);
    return jsonResponse(200, { access_token: "A", refresh_token: "R", expires_in: 300 });
  };
  let challenge;
  const launch = async ({ url, interactive }) => {
    assert.equal(interactive, true);
    const p = new URL(url).searchParams;
    challenge = p.get("code_challenge");
    return `https://abc.extensions.allizom.org/?state=${p.get("state")}&code=CODE`;
  };
  const { session, storage, sessionStorage } = sessionWith({ fetch, launch });
  await session.signIn();
  assert.equal(tokenBody.get("grant_type"), "authorization_code");
  assert.equal(tokenBody.get("code"), "CODE");
  assert.equal(tokenBody.get("redirect_uri"), "https://abc.extensions.allizom.org/");
  assert.equal(await challengeFor(tokenBody.get("code_verifier")), challenge);
  assert.deepEqual(sessionStorage.data.access, { accessToken: "A", expiresAt: 1_000_000 + 300_000 });
  assert.deepEqual(storage.data.tokens, { refreshToken: "R", tokenEndpoint: "https://sso.example/token" });
  assert.equal(await session.getToken(), "A");
});

test("signOut forgets the tokens", async () => {
  const { session, storage, sessionStorage } = sessionWith({
    tokens: { accessToken: "A", refreshToken: "R", expiresAt: 9e15, tokenEndpoint: "T" },
    fetch: async () => assert.fail(),
  });
  await session.signOut();
  assert.equal(storage.data.tokens, undefined);
  assert.equal(sessionStorage.data.access, undefined);
});

test("refresh signs out on 400/401 or invalid_grant/invalid_client only", async () => {
  const cases = [
    [400, {}, true],
    [401, { error: "invalid_client" }, true],
    [403, { error: "invalid_grant" }, true],
    [403, {}, false],
    [429, { error: "slow_down" }, false],
    [500, {}, false],
    [503, { error: "temporarily_unavailable" }, false],
  ];
  for (const [status, body, signsOut] of cases) {
    const fetch = async () => jsonResponse(status, body);
    const { session, storage } = sessionWith({
      tokens: { accessToken: "A", refreshToken: "R", expiresAt: 0, tokenEndpoint: "T" },
      fetch,
    });
    await assert.rejects(session.getToken(), (err) => (err instanceof SignedOutError) === signsOut, `HTTP ${status}`);
    assert.equal(storage.data.tokens === undefined, signsOut, `HTTP ${status} ${JSON.stringify(body)}`);
  }
});

test("a non-JSON 502 from a proxy during refresh keeps the tokens", async () => {
  const fetch = async () => new Response("<html>bad gateway</html>", { status: 502 });
  const { session, storage } = sessionWith({
    tokens: { accessToken: "A", refreshToken: "R", expiresAt: 0, tokenEndpoint: "T" },
    fetch,
  });
  await assert.rejects(session.getToken(), (err) => !(err instanceof SignedOutError));
  assert.equal(storage.data.tokens.refreshToken, "R");
});

test("forceRefresh refreshes a token that is not about to expire", async () => {
  let calls = 0;
  const fetch = async () => {
    calls++;
    return jsonResponse(200, { access_token: "A2", expires_in: 300 });
  };
  const { session, storage, sessionStorage, localSets } = sessionWith({
    tokens: { accessToken: "A", refreshToken: "R", expiresAt: 9e15, tokenEndpoint: "T" },
    fetch,
  });
  await session.forceRefresh();
  assert.equal(calls, 1);
  assert.equal(sessionStorage.data.access.accessToken, "A2");
  // Without rotation, storage.local is left alone (no sign-in event).
  assert.deepEqual(storage.data.tokens, { refreshToken: "R", tokenEndpoint: "T" });
  assert.equal(localSets.length, 0);
  const { session: none } = sessionWith({ fetch });
  await assert.rejects(none.forceRefresh(), SignedOutError);
});

test("concurrent signIn calls share one login flow", async () => {
  const fetch = async (url) => {
    if (url.endsWith("/.well-known/openid-configuration")) {
      return jsonResponse(200, { issuer: ISSUER, authorization_endpoint: "https://sso.example/auth", token_endpoint: "https://sso.example/token" });
    }
    return jsonResponse(200, { access_token: "A", refresh_token: "R", expires_in: 300 });
  };
  let launches = 0;
  let release;
  const gate = new Promise((r) => (release = r));
  const launch = async ({ url }) => {
    launches++;
    await gate;
    return `https://abc.extensions.allizom.org/?state=${new URL(url).searchParams.get("state")}&code=CODE`;
  };
  const { session } = sessionWith({ fetch, launch });
  const a = session.signIn();
  const b = session.signIn();
  await new Promise((r) => setTimeout(r, 10));
  release();
  await Promise.all([a, b]);
  assert.equal(launches, 1);
  // A later sign-in starts a new flow.
  await session.signIn();
  assert.equal(launches, 2);
});

test("the access token is never written to storage.local", async () => {
  const fetch = async (url) => {
    if (url.endsWith("/.well-known/openid-configuration")) {
      return jsonResponse(200, { issuer: ISSUER, authorization_endpoint: "https://sso.example/auth", token_endpoint: "T" });
    }
    return jsonResponse(200, { access_token: "SECRET", refresh_token: "R", expires_in: 300 });
  };
  const launch = async ({ url }) => `https://abc.extensions.allizom.org/?state=${new URL(url).searchParams.get("state")}&code=C`;
  const { session, storage, localSets } = sessionWith({ fetch, launch });
  await session.signIn();
  await session.forceRefresh();
  assert.ok(localSets.length > 0);
  for (const s of localSets) assert.ok(!JSON.stringify(s).includes("SECRET"), JSON.stringify(s));
  assert.ok(!JSON.stringify(storage.data).includes("SECRET"));
});

test("after a browser restart (empty storage.session), getToken refreshes", async () => {
  let calls = 0;
  const fetch = async (url, init) => {
    calls++;
    assert.equal(url, "T");
    assert.equal(new URLSearchParams(init.body).get("refresh_token"), "R");
    return jsonResponse(200, { access_token: "A2", expires_in: 300 });
  };
  const { session, sessionStorage } = sessionWith({
    tokens: { accessToken: "A", refreshToken: "R", expiresAt: 9e15, tokenEndpoint: "T" },
    restarted: true,
    fetch,
  });
  assert.equal(await session.isSignedIn(), true);
  assert.equal(await session.getToken(), "A2");
  assert.equal(calls, 1);
  assert.equal(sessionStorage.data.access.accessToken, "A2");
  assert.equal(await session.getToken(), "A2");
  assert.equal(calls, 1);
});

test("tokens saved by a previous version move the access token out of storage.local", async () => {
  const { session, storage, sessionStorage } = sessionWith({
    local: { tokens: { accessToken: "A", refreshToken: "R", expiresAt: 9e15, tokenEndpoint: "T" } },
    fetch: async () => assert.fail("no network expected"),
  });
  assert.equal(await session.getToken(), "A");
  assert.deepEqual(storage.data.tokens, { refreshToken: "R", tokenEndpoint: "T" });
  assert.deepEqual(sessionStorage.data.access, { accessToken: "A", expiresAt: 9e15 });
});
