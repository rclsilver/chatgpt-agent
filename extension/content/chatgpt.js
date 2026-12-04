// Content script for chatgpt.com, injected on demand by the background
// (scripting.executeScript, right after lib/drop.js) into the tab it has just
// opened: the extension does nothing on chatgpt.com otherwise. It cannot
// reach the service API (the background refuses messages from content
// scripts); it only receives
//   {type:"attach", files:[{name, type, bytes: ArrayBuffer}]}
// and answers {ok:true} or {ok:false, error, diag?} (diag: lib/drop.js describe()).

(() => {
  if (globalThis.chatgptAgentContentLoaded) return;
  globalThis.chatgptAgentContentLoaded = true;

  const { attachFiles } = globalThis.ChatgptAgentDrop;

  browser.runtime.onMessage.addListener((msg, sender) => {
    // Only the extension itself (the background has no sender.tab).
    if (sender.id !== browser.runtime.id || sender.tab || msg?.type !== "attach" || !Array.isArray(msg.files)) return undefined;
    const files = msg.files.map((f) => new File([f.bytes], String(f.name), { type: String(f.type) }));
    return attachFiles(document, files).then(
      () => ({ ok: true }),
      (err) => ({ ok: false, error: String(err?.message || err), diag: typeof err?.diag === "string" ? err.diag : undefined }),
    );
  });
})();
