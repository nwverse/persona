// Whether a screen card is Claude Code asking to run a shell command (lib/command-ask.ts reads the rest of it). On its
// own so the chat's cards ask it without bringing the prompt's reader onto every first screen (#18057).
import type { ScreenDialog } from "./types";

/** screen.describe preserves the terminal's command heading in detail even when dialogwire omits an empty command. */
export function isCommandPrompt(d?: ScreenDialog): boolean {
  return !!d && (d.command !== undefined || /^(Bash|PowerShell) command\b/.test(d.detail ?? ""));
}
