// The paired Android window saves these same download links through the system document picker.
// A reply acknowledges each chunk before the page asks its ReadableStream for more bytes.
type SaveBridge = { postMessage: (message: string) => void; onmessage: ((event: MessageEvent<string>) => void) | null };
type Save = { id: string; doc: string; abort: AbortController; reply?: (status: string) => void };
declare global { interface Window { personaSpaceProSave?: SaveBridge } }

export function workspaceDownloadURL(href: string, origin: string): URL | null {
  try {
    const url = new URL(href, origin);
    return url.origin === origin && ["http:", "https:", "blob:"].includes(url.protocol) && !url.username && !url.password ? url : null;
  } catch { return null; }
}

export function workspaceDownloadName(hint: string, disposition: string | null, url: URL): string {
  if (hint) return hint;
  const encoded = /(?:^|;)\s*filename\*\s*=\s*UTF-8'[^']*'([^;]+)/i.exec(disposition || "")?.[1];
  if (encoded) try { return decodeURIComponent(encoded.trim()); } catch { /* Try the plain filename. */ }
  const plain = /(?:^|;)\s*filename\s*=\s*(?:"([^"]+)"|([^;]+))/i.exec(disposition || "");
  if (plain) return (plain[1] || plain[2]).trim();
  if (url.protocol !== "blob:") try { return decodeURIComponent(url.pathname.split("/").pop() || "download"); } catch { /* Use the default below. */ }
  return "download";
}

export function installSpaceProFileSave(): void {
  if (!window.personaSpaceProSave || window !== window.top || !location.hostname.endsWith(".persona.localhost")) return;
  const bridge: SaveBridge = window.personaSpaceProSave;
  let active: Save | undefined;
  let queue = Promise.resolve();
  let generation = 0;

  function stop(job: Save) {
    job.abort.abort();
    job.reply?.("cancel");
  }
  bridge.onmessage = (event) => {
    const { id, status } = JSON.parse(event.data) as { id: string; status: string };
    if (!active || active.id !== id) return;
    active.reply?.(status);
    if (status === "cancel" || status === "error") active.abort.abort();
  };
  function exchange(job: Save, message: Record<string, unknown>): Promise<string> {
    if (job.abort.signal.aborted || job.doc !== location.href) return Promise.reject(new DOMException("", "AbortError"));
    return new Promise((resolve, reject) => {
      job.reply = (status) => {
        job.reply = undefined;
        if (status === "cancel" || status === "error") reject(new DOMException("", "AbortError"));
        else resolve(status);
      };
      bridge.postMessage(JSON.stringify({ ...message, id: job.id, doc: job.doc }));
    });
  }

  function save(anchor: HTMLAnchorElement): boolean {
    if (!anchor.hasAttribute("download")) return false;
    const url = workspaceDownloadURL(anchor.href, location.origin);
    if (!url) return true;
    const job: Save = { id: crypto.randomUUID(), doc: location.href, abort: new AbortController() };
    const before = generation;
    const hint = anchor.download;
    const read = () => fetch(url.href, { credentials: "same-origin", mode: "same-origin", redirect: "error", signal: job.abort.signal });
    // An exporter may revoke its blob URL as soon as click() returns. Keep its response alive while a previous save finishes.
    const blob = url.protocol === "blob:" ? read().then((response) => response, () => null) : undefined;
    queue = queue.then(async () => {
      if (before !== generation || job.doc !== location.href) { job.abort.abort(); return; }
      active = job;
      let reader: ReadableStreamDefaultReader<Uint8Array> | undefined;
      try {
        const response = blob ? await blob : await read();
        if (!response?.ok) throw new Error("download failed");
        // Let the person choose USB or another destination before reading the body.
        await exchange(job, { op: "begin", url: url.href, name: workspaceDownloadName(hint, response.headers.get("Content-Disposition"), url), mime: response.headers.get("Content-Type") || "application/octet-stream" });
        reader = response.body?.getReader();
        let bytes = 0;
        if (reader) for (;;) {
          const part = await reader.read();
          if (part.done) break;
          for (let i = 0; i < part.value.length; i += 32768) {
            const chunk = part.value.subarray(i, i + 32768);
            await exchange(job, { op: "chunk", data: btoa(String.fromCharCode(...chunk)) });
            bytes += chunk.length;
          }
        }
        await exchange(job, { op: "finish", bytes });
      } catch {
        bridge.postMessage(JSON.stringify({ op: job.abort.signal.aborted ? "cancel" : "error", id: job.id, doc: job.doc }));
      } finally {
        job.abort.abort();
        await reader?.cancel().catch(() => {});
        reader?.releaseLock();
        active = undefined;
      }
    });
    return true;
  }

  document.addEventListener("click", (event) => {
    const anchor = (event.target instanceof Element ? event.target : null)?.closest("a[download]");
    if (anchor instanceof HTMLAnchorElement && save(anchor)) event.preventDefault();
  }, true);
  // Several official exports click an anchor before attaching it. Such clicks never reach the document listener.
  const click = HTMLAnchorElement.prototype.click;
  HTMLAnchorElement.prototype.click = function () {
    if (this.isConnected || !save(this)) click.call(this);
  };
  let previousURL = location.href;
  const leave = () => { generation++; previousURL = location.href; if (active) stop(active); };
  (window as Window & { navigation?: EventTarget }).navigation?.addEventListener("currententrychange", () => {
    if (location.href !== previousURL) leave();
  });
  window.addEventListener("pagehide", leave);
  window.addEventListener("popstate", leave);
  window.addEventListener("hashchange", leave);
}
