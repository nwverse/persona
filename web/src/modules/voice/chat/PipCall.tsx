// The small call window (#20700, docs/web/web.md "Voice chat"): who, what the voice does and for how long, Mute and End,
// drawn by React into the Document Picture-in-Picture window's own document (../outside.ts opens it, copies the page's
// styles into it, and closes it when the call ends). Its own chunk, loaded when the window first opens.
import { createRoot } from "react-dom/client";
import { t } from "../../../i18n";
import { useNow } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { barStatus } from "../bar-line";
import { useVoiceSnapshot } from "../calls";
import { liveClock } from "../live-clock";
import type { Outside } from "../outside";
import { VoiceOrb } from "./VoiceBar";

/** Draws the call into window `w`; the returned function takes it out (the window closing). */
export function mountPipCall(w: Window, o: Outside): () => void {
  const root = createRoot(w.document.body);
  root.render(<PipCall o={o} />);
  return () => root.unmount();
}

export function PipCall({ o }: { o: Outside }) {
  const snap = useVoiceSnapshot(o.call);
  const now = useNow(1000, true);
  if (!snap) return null;
  const status = barStatus({ phase: snap.phase, link: snap.link, muted: snap.muted, working: false, tool: snap.tools.at(-1)?.label });
  return (
    <div data-testid="voice-pip" className="flex h-screen items-center gap-2.5 bg-page px-3 text-ink">
      <VoiceOrb call={o.call} phase={status.orb} onInterrupt={() => o.call.interruptSpeech()} />
      <div className="min-w-0 flex-1">
        <div className="truncate text-meta font-semibold">{o.label}</div>
        <div className="truncate text-label text-ink-2 tabular-nums">{`${status.text} · ${liveClock(now - o.since)}`}</div>
      </div>
      <button
        type="button"
        data-testid="voice-pip-mute"
        aria-pressed={snap.muted}
        aria-label={snap.muted ? t("voice.unmute") : t("voice.mute")}
        title={snap.muted ? t("voice.unmute") : t("voice.mute")}
        onClick={() => o.call.setMuted(!snap.muted)}
        className={snap.muted ? "flex size-9 shrink-0 items-center justify-center rounded-full bg-accent-tint text-accent-ink" : "flex size-9 shrink-0 items-center justify-center rounded-full text-ink-2 shadow-hairline hover:bg-hover hover:text-ink"}
      >
        <Icon name={snap.muted ? "micOff" : "mic"} size={17} stroke={2} />
      </button>
      <button
        type="button"
        data-testid="voice-pip-end"
        aria-label={t("voice.end")}
        title={t("voice.end_hint")}
        onClick={o.end}
        className="flex size-9 shrink-0 items-center justify-center rounded-full bg-danger-fill text-white hover:brightness-105"
      >
        <Icon name="hangUp" size={17} stroke={1.9} />
      </button>
    </div>
  );
}
