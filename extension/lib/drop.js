// Attaching files to the chatgpt.com composer. The only module that knows
// ChatGPT's DOM: when OpenAI changes the page, fix the SELECTORS below.
//
// Pure (document, clock and event factories injected) so it runs under
// node --test. Written as a classic script without import/export because
// scripting.executeScript cannot inject ES modules: it registers
// globalThis.ChatgptAgentDrop = {SELECTORS, waitFor, attachFiles, …}, which
// content/chatgpt.js (injected right after it) and the tests use.

(() => {
  if (globalThis.ChatgptAgentDrop) return;

  /*
   * Selectors, determined on 2026-12-03 from the chatgpt.com front-end
   * bundles (build 152362a008b6…, /cdn/assets/startup-v2/optimized/assets/
   * 109308.*.js, fetched logged-out with curl; logging in was not possible
   * from where this was written). In that build:
   *   - the composer is <form data-chatgpt-composer data-thread-find-composer="true"
   *     data-composer-placement="…" onDropCapture=…>; older builds (2024–2025)
   *     had a ProseMirror #prompt-textarea inside a plain <form>;
   *   - it renders three hidden file inputs: "Take a photo" (accept="image/*",
   *     capture="environment"), "Attach photos" (accept="image/*", multiple) and
   *     "Attach files" (multiple), all with a React onChange;
   *   - each attachment tile has a remove button labelled
   *     "Remove {filename}" (localised: the file name is kept as is).
   * Every list is tried in order; the first match wins.
   */
  const SELECTORS = {
    composer: [
      "form[data-chatgpt-composer]",
      'form[data-thread-find-composer="true"]',
      "form[data-composer-placement]",
      "form:has(#prompt-textarea)",
    ],
    // Fallback: the composer is the form around the prompt field.
    prompt: "#prompt-textarea",
    // Never the camera input (capture), never a disabled one.
    fileInput: [
      'input[type="file"][multiple][accept*="image"]:not([capture]):not([disabled])',
      'input[type="file"][multiple]:not([capture]):not([disabled])',
      'input[type="file"]:not([capture]):not([disabled])',
    ],
    // Attachment previews (see countPreviews).
    previewImage: 'img[src^="blob:"]',
    labelled: "[aria-label]",
  };

  /** After the composer shows up, how long to wait for its file input. */
  const INPUT_GRACE_MS = 2000;
  /** With the input used, how long without any preview before trying a drop. */
  const INPUT_SETTLE_MS = 5000;

  const realSleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

  /**
   * Polls find() every intervalMs until it returns a non-null value; rejects
   * Error("timeout") once timeoutMs have elapsed (measured with now()).
   */
  async function waitFor(find, { timeoutMs = 20000, intervalMs = 100, now = Date.now, sleep = realSleep } = {}) {
    const start = now();
    for (;;) {
      const found = find();
      if (found != null) return found;
      if (now() - start >= timeoutMs) throw new Error("timeout");
      await sleep(Math.min(intervalMs, Math.max(0, timeoutMs - (now() - start))));
    }
  }

  function first(root, selectors) {
    for (const sel of selectors) {
      let el = null;
      try {
        el = root.querySelector(sel);
      } catch {
        // selector unsupported by this engine (:has): try the next one
      }
      if (el) return el;
    }
    return null;
  }

  /** The composer <form>, or null. */
  function findComposer(doc) {
    const form = first(doc, SELECTORS.composer);
    if (form) return form;
    const prompt = doc.querySelector(SELECTORS.prompt);
    return prompt?.closest?.("form") || null;
  }

  /** The file input to use: inside the composer first, then anywhere. */
  function findFileInput(doc, composer) {
    return (composer && first(composer, SELECTORS.fileInput)) || first(doc, SELECTORS.fileInput);
  }

  // True when label mentions name as a whole word-ish token ("Remove a.jpg",
  // "Supprimer « a.jpg »"), so "a.jpg" does not match "ba.jpg".
  function mentions(label, name) {
    for (let i = label.indexOf(name); i >= 0; i = label.indexOf(name, i + 1)) {
      const before = i === 0 ? "" : label[i - 1];
      const after = label[i + name.length] ?? "";
      if (!/[\p{L}\p{N}_.-]/u.test(before) && !/[\p{L}\p{N}_-]/u.test(after)) return true;
    }
    return false;
  }

  /**
   * Number of attachment previews in the composer: the larger of
   *   - the <img src="blob:…"> count (image thumbnails), and
   *   - the number of files whose name appears in an aria-label (each tile
   *     has a "Remove {filename}" button, in every language).
   * File names must be unique (the background makes them so).
   */
  function countPreviews(composer, files) {
    if (!composer) return 0;
    const images = composer.querySelectorAll(SELECTORS.previewImage).length;
    const labels = [...composer.querySelectorAll(SELECTORS.labelled)].map((e) => e.getAttribute("aria-label") || "");
    const named = files.filter((f) => f.name && labels.some((l) => mentions(l, f.name))).length;
    return Math.max(images, named);
  }

  function defaultEvent(type, dataTransfer) {
    if (type === "input" || type === "change") return new Event(type, { bubbles: true });
    return new DragEvent(type, { bubbles: true, cancelable: true, composed: true, dataTransfer });
  }

  /**
   * Short, non-personal description of what the page looks like, attached to
   * errors (err.diag) so a failure in the field says where it stopped:
   * which composer selector matched, the file inputs (a=accept image,
   * m=multiple, c=capture, d=disabled, f=inside a form) and the preview count.
   */
  function describe(doc, stage, files, extra) {
    const parts = [`stage=${stage}`];
    let matched = "none";
    for (const sel of SELECTORS.composer) {
      try {
        if (doc.querySelector(sel)) { matched = sel; break; }
      } catch { /* unsupported selector */ }
    }
    if (matched === "none" && doc.querySelector(SELECTORS.prompt)) matched = "#prompt-textarea(no form)";
    parts.push(`composer=${matched}`);
    const inputs = [...doc.querySelectorAll('input[type="file"]')].map((i) =>
      [
        /image/.test(i.getAttribute("accept") || "") ? "a" : "",
        i.hasAttribute("multiple") ? "m" : "",
        i.hasAttribute("capture") ? "c" : "",
        i.disabled ? "d" : "",
        i.closest?.("form") ? "f" : "",
      ].join("") || "-",
    );
    parts.push(`inputs=${inputs.length}(${inputs.join(",")})`);
    parts.push(`previews=${countPreviews(findComposer(doc), files)}/${files.length}`);
    if (extra) parts.push(extra);
    return parts.join(" ");
  }

  function fail(code, doc, stage, files, extra) {
    const err = new Error(code);
    try {
      err.diag = describe(doc, stage, files, extra);
    } catch (e) {
      err.diag = `stage=${stage} describe_failed=${e?.message || e}`;
    }
    return err;
  }

  /**
   * attachFiles(doc, files, opts) attaches files to the composer:
   *   1. waits for the composer, then (up to INPUT_GRACE_MS) for its file
   *      input; sets input.files from a DataTransfer and dispatches input +
   *      change (bubbling: React listens on the root);
   *   2. if there is no input, or nothing shows up within INPUT_SETTLE_MS,
   *      dispatches dragenter/dragover/drop with the DataTransfer on the
   *      composer;
   *   3. resolves once countPreviews() ≥ files.length.
   * Everything shares one deadline of timeoutMs. Rejects Error("no_composer")
   * when the composer never appears, Error("attach_failed") when the previews
   * never reach the file count.
   * opts: {timeoutMs=20000, intervalMs=100, now, sleep, dataTransfer(),
   * event(type, dataTransfer)} — the last two default to the DOM ones.
   */
  async function attachFiles(doc, files, opts = {}) {
    const {
      timeoutMs = 20000,
      intervalMs = 100,
      now = Date.now,
      sleep = realSleep,
      dataTransfer = () => new DataTransfer(),
      event = defaultEvent,
    } = opts;
    if (!files || files.length === 0) return;
    const start = now();
    const left = () => Math.max(0, timeoutMs - (now() - start));
    const wait = (find, ms) => waitFor(find, { timeoutMs: ms, intervalMs, now, sleep });

    let composer;
    try {
      composer = await wait(() => findComposer(doc), left());
    } catch {
      throw fail("no_composer", doc, "composer", files);
    }

    const dt = dataTransfer();
    for (const f of files) dt.items.add(f);
    const enough = () => countPreviews(findComposer(doc), files) >= files.length || null;

    let input = null;
    try {
      input = await wait(() => findFileInput(doc, findComposer(doc) || composer), Math.min(INPUT_GRACE_MS, left()));
    } catch {
      // no file input: drop below
    }

    let stage = input ? "input" : "no_input";
    let inputError = "";
    if (input) {
      try {
        input.files = dt.files;
        input.dispatchEvent(event("input", dt));
        input.dispatchEvent(event("change", dt));
      } catch (e) {
        inputError = `input_error=${String(e?.message || e).slice(0, 120)}`;
        input = null;
      }
    }
    if (input) {
      try {
        // Settled: all previews, or at least one (still uploading the rest).
        await wait(() => enough() || countPreviews(findComposer(doc), files) > 0 || null, Math.min(INPUT_SETTLE_MS, left()));
      } catch {
        input = null; // nothing happened: try the drop
      }
    }

    let dropError = "";
    if (!input) {
      stage += "+drop";
      const target = findComposer(doc) || composer;
      try {
        for (const type of ["dragenter", "dragover", "drop"]) target.dispatchEvent(event(type, dt));
      } catch (e) {
        dropError = `drop_error=${String(e?.message || e).slice(0, 120)}`;
      }
    }

    try {
      await wait(enough, left());
    } catch {
      throw fail("attach_failed", doc, stage, files, [inputError, dropError].filter(Boolean).join(" "));
    }
  }

  globalThis.ChatgptAgentDrop = { SELECTORS, waitFor, findComposer, findFileInput, countPreviews, describe, attachFiles };
})();
