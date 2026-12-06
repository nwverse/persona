// The command Put in terminal brought to the Terminal page (lib/pending-paste.ts; docs/web/web.md "Put in terminal"):
// typed into the shell on screen without Enter once the page has control of it (`typeText(text, false)`), and said in a
// toast that names the tab and the computer. Copied to the clipboard instead, and said so, when another device holds the
// shell or this page only watches it, a program other than a shell is in front, a command of several lines meets a shell
// that might run each one as it arrives, or PASTE_WAIT_MS pass first (lib/put-in-terminal.ts pasteStep). Kept out of
// ShellPage.tsx, which calls it with the feed PaneTerminal hands it.
import { useEffect, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { homeShells } from "../../lib/home-terminal";
import { pendingPasteFor, subscribePendingPaste, takePendingPaste, type PendingPaste } from "../../lib/pending-paste";
import { PASTE_WAIT_MS, pasteStep, type PasteStep } from "../../lib/put-in-terminal";
import type { OpenTerminal, PanesResponse } from "../../lib/terminals";
import { copyText, toast, writeClipboard } from "../../ui/atoms";
import type { TerminalFeed } from "../session/terminal/feed";

const still = () => () => {};

/** Why the command was copied instead, in a sentence. */
function why(step: Exclude<PasteStep, "paste">, tab: string, computer: string): string {
  if (step === "wait") return t("chat-putinterminal.why_timeout", { tab, computer });
  switch (step.copy) {
    case "busy":
      return t("chat-putinterminal.why_busy", { tab });
    case "watching":
      return t("chat-putinterminal.why_watching", { tab });
    case "program":
      return t("chat-putinterminal.why_program", { tab, program: step.program ?? "" });
    case "lines":
      return t("chat-putinterminal.why_lines", { tab });
  }
}

/** Copies it and says so; where the browser refuses a copy no tap asked for, the toast's Copy does it. */
function copyInstead(text: string, reason: string) {
  void writeClipboard(text).then((ok) =>
    ok
      ? toast(t("chat-putinterminal.copied_instead", { why: reason }), "info")
      : toast(t("chat-putinterminal.copy_instead", { why: reason }), "info", { label: t("ui-markdown.copy"), run: () => void copyText(text) }),
  );
}

export function usePendingPaste({ shown, feed, data, computer, touch }: {
  /** The shell on screen. */
  shown: OpenTerminal | undefined;
  /** Its feed, once PaneTerminal has one. */
  feed: TerminalFeed | null;
  /** Its computer's listing (the program in front of each shell). */
  data: PanesResponse | undefined;
  /** Its computer's name. */
  computer: string;
  /** A finger is the pointer: the key bar's ⏎ runs it. */
  touch: boolean;
}): void {
  const pending = useSyncExternalStore(subscribePendingPaste, () => pendingPasteFor(shown?.mid, shown?.id));
  const ours = pending && feed && feed.mid === pending.mid && feed.sid === pending.id ? feed : null;
  const view = useSyncExternalStore(ours?.subscribe ?? still, () => ours?.snapshot() ?? null);
  // the wait starts when the page has the shell on screen
  const [late, setLate] = useState<PendingPaste | null>(null);
  useEffect(() => {
    if (!pending) return;
    const timer = setTimeout(() => setLate(pending), PASTE_WAIT_MS);
    return () => clearTimeout(timer);
  }, [pending]);

  useEffect(() => {
    if (!pending) return;
    const pane = data?.hosts.flatMap((h) => h.panes ?? []).find((p) => p.terminal === pending.id);
    // an Agent started in that tab meanwhile is in front of its shell
    const front = pane?.agent || pane?.foreground;
    const step: PasteStep = ours && view
      ? pasteStep({ typing: view.typing, wants: view.wants, control: view.control, listed: Boolean(pane), foreground: front, lines: pending.lines })
      : "wait";
    if (step === "wait" && late !== pending) return;
    if (!takePendingPaste(pending)) return;
    const tab = homeShells(data).find((s) => s.id === pending.id)?.label || t("sidebar.nav_shell");
    if (step === "paste") {
      ours!.typeText(pending.text, false);
      toast(touch ? t("chat-putinterminal.pasted_touch", { tab, computer }) : t("chat-putinterminal.pasted", { tab, computer }), "ok");
    } else {
      copyInstead(pending.text, why(step, tab, computer));
    }
  }, [pending, ours, view, data, late, computer, touch]);
}
