// A message Persona passed to an Agent that holds another conversation's task (the hub's side conversation,
// server/internal/prompts/assistant/side_conversation.md; #24254). The bubble holds only the message; this label over it,
// where "From a card" goes, says it is a separate request. Its panel says in plain words what that means, then the note
// as the Agent got it. It shows as an ⓘ does (ui/InfoTip.tsx): the pointer resting on the label, keyboard focus or a
// click; a click keeps it until a press elsewhere, Escape, a scroll or another click. The panel loads on first use.
import { lazy, Suspense, useCallback, useEffect, useId, useRef, useState } from "react";
import { t } from "../../i18n";
import { Icon } from "../../ui/icons";

const loadPanel = () => import("./SideRequestPanel");
const SideRequestPanel = lazy(loadPanel);

/** How long the pointer rests on the label before the panel shows, so a pointer passing over the chat doesn't flash it. */
const HOVER_MS = 250;

export function SideRequestLabel({ note }: { note: string }) {
  const [hover, setHover] = useState(false);
  const [pinned, setPinned] = useState(false);
  const button = useRef<HTMLButtonElement>(null);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const id = useId();
  const open = hover || pinned;
  useEffect(() => () => clearTimeout(timer.current), []);
  const close = useCallback(() => {
    setPinned(false);
    setHover(false);
  }, []);
  const rest = (on: boolean) => {
    clearTimeout(timer.current);
    if (!on) return setHover(false);
    void loadPanel();
    timer.current = setTimeout(() => setHover(true), HOVER_MS);
  };
  return (
    <>
      <button
        ref={button}
        type="button"
        data-side-request
        data-pinned={pinned || undefined}
        aria-describedby={open ? id : undefined}
        onPointerEnter={(e) => e.pointerType === "mouse" && rest(true)}
        onPointerLeave={(e) => e.pointerType === "mouse" && rest(false)}
        onFocus={(e) => e.currentTarget.matches(":focus-visible") && setHover(true)}
        onBlur={() => rest(false)}
        onClick={() => {
          clearTimeout(timer.current);
          setPinned((p) => !p);
          setHover(false);
        }}
        className="touch-hit flex items-center gap-1 rounded-control px-1 text-submeta font-medium whitespace-nowrap text-accent transition-colors hover:bg-hover data-pinned:bg-hover"
      >
        <Icon name="chat" size={11} className="shrink-0" />
        {t("chat-messages.side_request")}
      </button>
      {open && (
        <Suspense fallback={null}>
          <SideRequestPanel id={id} anchor={button} note={note} onClose={close} />
        </Suspense>
      )}
    </>
  );
}
