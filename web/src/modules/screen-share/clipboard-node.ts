// A Mac's clipboard through its node (computer.clipboard: pbcopy, pbpaste), as the Apple apps use it: macOS's Screen
// Sharing carries RFB cut text as Latin-1 alone, so Chinese or emoji sent through noVNC arrive as "?". The hub answers a
// write only once the text is on the Mac's clipboard. The text is never logged here.

import { api } from "../../lib/api";

export type NodeClipboard = {
  read(): Promise<string>;
  /** `wanted` is asked when its turn comes: a write no longer wanted then (view only, superseded) is not sent. */
  write(text: string, wanted?: () => boolean): Promise<void>;
};

/** How long the node gets before the caller falls back to RFB's clipboard. */
export const NODE_CLIPBOARD_TIMEOUT_MS = 8_000;

export function nodeClipboard(mid: string, token: string, signal?: AbortSignal): NodeClipboard {
  const path = `/machines/${encodeURIComponent(mid)}/computer/clipboard`;
  const options = { token, signal, timeout: NODE_CLIPBOARD_TIMEOUT_MS };
  let writing: Promise<unknown> = Promise.resolve(); // one write at a time: an older one must not land after a newer one
  return {
    async read() {
      const out = await api<{ text?: unknown }>(path, { ...options, dedupe: false });
      if (typeof out.text !== "string") throw new Error("no clipboard text");
      return out.text;
    },
    write(text, wanted = () => true) {
      const next = writing.then(async () => {
        signal?.throwIfAborted();
        if (!wanted()) throw new Error("clipboard write no longer wanted");
        await api(path, { ...options, method: "POST", json: { text } });
      });
      writing = next.catch(() => {});
      return next;
    },
  };
}
