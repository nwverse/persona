// The first message being written on the New Agent page, kept in this browser until it goes. A forward starts with an empty
// box: a draft left from before is not part of it. That draft stays kept, with what is typed for the forward after it,
// so neither is lost when the page is left, and it is what remains once the forward has gone. Words the forward came with
// (a hand-off's request) are nobody's draft until they are changed.
import { useEffect, useRef, useState } from "react";
import { safeDraftRemove, safeDraftWrite } from "../../lib/drafts";
import { presetPrompt, type NewAgentPreset } from "../../lib/new-agent";

const KEY = "draft:new-agent";
const kept = () => localStorage.getItem(KEY) ?? "";
const keep = (text: string) => {
  if (text) safeDraftWrite(KEY, () => localStorage.setItem(KEY, text));
  else safeDraftRemove(KEY);
};

export function useFirstMessageDraft(preset: NewAgentPreset | null | undefined) {
  const forwarded = Boolean(preset?.forwards?.length);
  /** The draft set aside while a forward is written; null: the box holds the draft itself. */
  const aside = useRef<string | null>(null);
  /** The words the forward came with. */
  const given = useRef("");
  const [prompt, setPrompt] = useState(() => {
    if (!forwarded) return kept();
    aside.current = kept();
    return "";
  });
  /** Counts every change, so a start knows whether the words it sent are still the ones in the box. */
  const revision = useRef(0);

  useEffect(() => {
    const before = aside.current;
    const words = before !== null && prompt.trim() === given.current ? "" : prompt;
    keep(before?.trim() ? [before.trimEnd(), words].filter((s) => s.trim()).join("\n\n") : words);
  }, [prompt]);

  /** Fills the box for the page's next opening. */
  const open = (next: NewAgentPreset | null | undefined) => {
    if (next?.forwards?.length) {
      revision.current++;
      aside.current = kept();
      given.current = next.prompt?.trim() ?? "";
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
