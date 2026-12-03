// The single /api/events connection of the browser, owned by the background
// script: feeds the state store, stops on sign-out and refreshes the access
// token when the service refuses it. Pure (api, session and store injected).

import { SignedOutError } from "./auth.js";

/**
 * createLiveEvents({api, session, store}) → {start, stop, running}.
 *   start(): opens the stream unless already open (idempotent).
 *   stop(): closes it and forgets the state (sign-out).
 * A 401 from the service forces a token refresh, awaited before the next
 * attempt; a second 401 in a row after a successful refresh (or a finished
 * session) stops the stream until the next start().
 */
export function createLiveEvents({ api, session, store }) {
  let ac = null;
  let unauthorized = 0;

  function stop() {
    if (ac) {
      ac.abort();
      ac = null;
    }
    store.reset();
  }

  function onError(err, own) {
    if (ac !== own) return;
    if (err instanceof SignedOutError) {
      stop();
      return;
    }
    if (err?.status !== 401) {
      if (err?.name !== "AbortError") console.warn("chatgpt-agent: events", err);
      return;
    }
    unauthorized++;
    if (unauthorized > 1) {
      console.warn("chatgpt-agent: events refused after a token refresh, stopping");
      stop();
      return;
    }
    // Returned to api.events, which waits for it before reconnecting: the
    // next attempt uses the new token, never the refused one.
    return session.forceRefresh().catch((e) => {
      if (e instanceof SignedOutError) {
        if (ac === own) stop();
        return;
      }
      console.warn("chatgpt-agent: token refresh", e);
      // The token could not be renewed (network…): the next 401 tries again
      // rather than counting as a refusal of a fresh token.
      if (ac === own) unauthorized = 0;
    });
  }

  function start() {
    if (ac) return;
    const own = new AbortController();
    ac = own;
    unauthorized = 0;
    api
      .events((kind, data) => {
        if (ac === own) store.apply(kind, data);
      }, own.signal, {
        onOpen: () => {
          if (ac === own) unauthorized = 0;
        },
        onError: (err) => onError(err, own),
      })
      .catch((err) => console.error("chatgpt-agent: events loop", err))
      .finally(() => {
        if (ac === own) ac = null;
      });
  }

  return { start, stop, running: () => ac !== null };
}
