// The first message being written on the New Agent page, kept in this browser until it goes. A forward starts with an empty
// box: a draft left from before is not part of it. That draft stays kept, with what is typed for the forward after it,
// so neither is lost when the page is left, and it is what remains once the forward has gone. That goes for the words a
// hand-off came with too: some of its dialogs let the person type them.
import { useEffect, useRef, useState } from "react";
import { safeDraftRemove, safeDraftWrite } from "../../lib/drafts";
import { presetPrompt, type NewAgentPreset } from "../../lib/new-agent";

const KEY = "draft:new-agent";
const kept = () => localStorage.getItem(KEY) ?? "";
const keep = (text: string) => {
  if (text) safeDraftWrite(KEY, () => localStorage.setItem(KEY, text));
  else safeDraftRemove(KEY);
};

/** `draft` without `words` at its end: the same hand-off opened before and left there. They are in the box again. */
const without = (draft: string, words: string) => {
  const text = draft.trimEnd();
  return words && (text === words || text.endsWith(`\n\n${words}`)) ? text.slice(0, -words.length).trimEnd() : draft;
};

export function useFirstMessageDraft(preset: NewAgentPreset | null | undefined) {
  const forwarded = Boolean(preset?.forwards?.length);
  /** The draft set aside while a forward is written; null: the box holds the draft itself. */
  const aside = useRef<string | null>(null);
  const [prompt, setPrompt] = useState(() => {
    if (!forwarded) return kept();
    aside.current = kept();
    return "";
  });
  /** Counts every change, so a start knows whether the words it sent are still the ones in the box. */
  const revision = useRef(0);

  useEffect(() => {
    const before = aside.current;
    keep(before?.trim() ? [before.trimEnd(), prompt].filter((s) => s.trim()).join("\n\n") : prompt);
  }, [prompt]);

  /** Fills the box for the page's next opening. */
  const open = (next: NewAgentPreset | null | undefined) => {
    if (next?.forwards?.length) {
      revision.current++;
      aside.current = without(kept(), next.prompt?.trim() ?? "");
      setPrompt(presetPrompt(next.prompt, ""));
    } else if (aside.current !== null) {
      revision.current++;
      aside.current = null;
      setPrompt(presetPrompt(next?.prompt, kept()));
    } else if (next?.prompt) {
      revision.current++;
      setPrompt((draft) => presetPrompt(next.prompt, draft));
    }
  };
  const type = (text: string) => {
    revision.current++;
    setPrompt(text);
  };
  /** The words of `sent` have gone. Kept at once: the new conversation can take the page away before the effect runs. */
  const clearSent = (sent: number) => {
    if (revision.current !== sent) return;
    keep(aside.current ?? "");
    setPrompt("");
  };
  return { prompt, revision, open, type, clearSent };
}
