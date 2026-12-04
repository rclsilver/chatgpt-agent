// People search helpers for the sidebar. Pure: no DOM, timers injectable, so
// they run under node --test.

/** Delay between the last keystroke and the Immich search request. */
export const SEARCH_DEBOUNCE_MS = 250;

/** Longest query the service accepts (GET /api/immich/people/search), in code points. */
export const MAX_QUERY_LENGTH = 100;

/** Registered people count above which the "Personnes" filter field is shown. */
export const PEOPLE_FILTER_MIN = 8;

/** Lower-case, accents stripped (NFD + combining marks removed), spaces collapsed. */
export function normalizeName(s) {
  return String(s ?? "")
    .normalize("NFD")
    .replace(/\p{M}/gu, "")
    .toLowerCase()
    .replace(/\s+/g, " ")
    .trim();
}

/** True when name contains query, ignoring case and accents; a blank query matches all. */
export function matchesName(name, query) {
  const q = normalizeName(query);
  return q === "" || normalizeName(name).includes(q);
}

/** The people ({name}) matching query, in their original order (a new array). */
export function filterPeople(people, query) {
  const q = normalizeName(query);
  if (q === "") return [...people];
  return people.filter((p) => normalizeName(p.name).includes(q));
}

/** The picker search query: trimmed, at most MAX_QUERY_LENGTH code points ("" = no search). */
export function pickerQuery(raw) {
  const q = String(raw ?? "").trim();
  return Array.from(q).slice(0, MAX_QUERY_LENGTH).join("").trim();
}

/**
 * debounce(fn, ms): the returned function calls fn with its latest arguments
 * once ms have passed without another call. .cancel() drops a pending call,
 * .flush() runs it immediately.
 */
export function debounce(fn, ms, timers = globalThis) {
  let id = null;
  let args = null;
  function run() {
    id = null;
    const a = args;
    args = null;
    fn(...a);
  }
  function debounced(...a) {
    args = a;
    if (id !== null) timers.clearTimeout(id);
    id = timers.setTimeout(run, ms);
  }
  debounced.cancel = () => {
    if (id !== null) timers.clearTimeout(id);
    id = null;
    args = null;
  };
  debounced.flush = () => {
    if (id === null) return;
    timers.clearTimeout(id);
    run();
  };
  return debounced;
}
