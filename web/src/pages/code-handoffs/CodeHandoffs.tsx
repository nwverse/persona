// Code lent to other computers (docs/server/code-handoff.md), in Settings › Repositories. The manager decides where each
// handoff stands and which steps are open; this only shows them. Nothing is drawn while the feature is off and unused,
// or with a manager from before it.
import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, errorText } from "../../lib/api";
import { bytes, clock, whenExact } from "../../lib/format";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { Button, Dialog, Pill } from "../../ui/atoms";
import { Group, SettingsHint } from "../../views/settings/SettingsParts";

type Phase = "preparing" | "sent" | "returning" | "closing" | "closed" | "deleting" | "deleted" | "failed";

interface Computer {
  id: string;
  name: string;
  online: boolean;
}

export interface CodeHandoff {
  id: string;
  phase: Phase;
  reason?: "expired" | "revoked";
  source: Computer;
  target: Computer;
  repository: string;
  commit: string;
  remote?: string;
  dirs: string[];
  access: string;
  delegate?: boolean;
  files: number;
  bytes: number;
  omitted?: number;
  unreturned?: number;
  returned?: { branch?: string; changed: number; base_moved?: boolean };
  deleted?: { files: number; bytes: number; at: string };
  error?: string;
  created_at: string;
  expires_at: string;
  can_return?: boolean;
  can_revoke?: boolean;
  can_discard?: boolean;
  /** The owner's yes to it still covers another like it; revoking takes that back, also after the end. */
  remembered?: boolean;
}

export interface CodeHandoffList {
  enabled: boolean;
  handoffs: CodeHandoff[];
}

type Step = "return" | "revoke" | "discard";

const REFRESH_MS = 10_000;
const LABELS = new Set<string>(["preparing", "sent", "returning", "closing", "closed", "deleting", "deleted", "failed"]);
const TONES: Partial<Record<Phase, "accent" | "green" | "orange" | "red">> = {
  sent: "accent",
  closing: "orange",
  closed: "orange",
  deleting: "orange",
  deleted: "green",
  failed: "red",
};

/** A phase this build does not know is shown as unknown, never as one of the others. */
function phaseLabel(phase: string): string {
  return t(`code-handoffs.phase_${LABELS.has(phase) ? phase : "unknown"}`);
}

/** What stands under the title: the one thing worth knowing at this point. */
function story(h: CodeHandoff): string[] {
  const lines: string[] = [];
  if (h.returned) {
    lines.push(h.returned.branch ? t("code-handoffs.returned", { count: h.returned.changed, branch: h.returned.branch }) : t("code-handoffs.returned_none"));
    if (h.returned.base_moved) lines.push(t("code-handoffs.base_moved"));
  }
  if (h.phase === "closed") {
    lines.push(h.unreturned && h.unreturned > 0 ? t("code-handoffs.unreturned", { count: h.unreturned, target: h.target.name }) : t("code-handoffs.unreturned_unknown", { target: h.target.name }));
  }
  if (h.phase === "deleting" || h.phase === "closing") {
    lines.push(t(h.target.online ? "code-handoffs.waiting" : "code-handoffs.waiting_offline", { target: h.target.name }));
  }
  if (h.phase === "deleted" && h.deleted) {
    lines.push(t("code-handoffs.deleted", { target: h.target.name, count: h.deleted.files, size: bytes(h.deleted.bytes), at: whenExact(h.deleted.at) }));
  }
  return lines;
}

/** There is no access left to end: all a revocation does is to take the owner's yes back. */
function ended(h: CodeHandoff): boolean {
  return h.phase === "closed" || h.phase === "closing" || h.phase === "deleting" || h.phase === "deleted" || h.phase === "failed";
}

export function CodeHandoffs({ manager }: { manager?: string }) {
  const [list, setList] = useState<CodeHandoffList | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");
  const [asking, setAsking] = useState<{ handoff: CodeHandoff; step: Step } | null>(null);
  const current = useRef(0);

  const load = useCallback(async () => {
    const turn = ++current.current;
    try {
      const next = await api<CodeHandoffList>("/code-handoffs", {
        dedupe: false,
        headers: manager ? { [MANAGER_HEADER]: manager } : undefined,
        skipManagerSelection: !!manager,
      });
      if (turn === current.current && Array.isArray(next?.handoffs)) setList(next);
    } catch {
      // A manager from before handoffs answers 404 and shows nothing; a dropped refresh keeps what is shown.
    }
  }, [manager]);

  useEffect(() => {
    setList(null);
    void load();
    return () => { current.current++; };
  }, [load]);

  const moving = list?.handoffs.some((h) => h.phase !== "deleted" && h.phase !== "failed" && h.phase !== "closed") ?? false;
  useEffect(() => {
    if (!moving) return;
    const timer = setInterval(() => { if (!document.hidden) void load(); }, REFRESH_MS);
    return () => clearInterval(timer);
  }, [moving, load]);

  const run = async (handoff: CodeHandoff, step: Step) => {
    setAsking(null);
    setBusy(handoff.id);
    setError("");
    try {
      await api(`/code-handoffs/${encodeURIComponent(handoff.id)}/${step}`, {
        method: "POST",
        json: {},
        headers: manager ? { [MANAGER_HEADER]: manager } : undefined,
        skipManagerSelection: !!manager,
      });
    } catch (err) {
      setError(errorText(err));
    }
    await load();
    setBusy("");
  };

  if (!list || (!list.enabled && list.handoffs.length === 0)) return null;
  return (
    <Group title={t("code-handoffs.title")} anchor="code-handoffs" footer={t("code-handoffs.limits")}>
      {error ? <SettingsHint alert>{error}</SettingsHint> : null}
      {list.handoffs.length === 0 ? <SettingsHint>{t("code-handoffs.empty")}</SettingsHint> : null}
      {list.handoffs.map((h) => (
        <div key={h.id} data-code-handoff={h.id} className="border-t border-line px-4 py-3 first:border-t-0">
          <div className="flex flex-wrap items-center gap-2">
            <span className="min-w-0 break-words text-card-title font-medium text-ink">{h.repository}</span>
            <Pill tone={TONES[h.phase]}>{phaseLabel(h.phase)}</Pill>
            {h.returned ? <Pill>{t("code-handoffs.returned_badge")}</Pill> : null}
            {h.reason ? <Pill>{t(`code-handoffs.reason_${h.reason}`)}</Pill> : null}
          </div>
          <div className="mt-1 text-meta text-ink-2">{t("code-handoffs.route", { source: h.source.name, target: h.target.name })}</div>
          <div className="mt-1 flex flex-wrap gap-x-4 gap-y-1 text-submeta text-ink-3">
            {h.remote ? <span className="min-w-0 break-all">{t("code-handoffs.remote", { remote: h.remote })}</span> : null}
            <span>{t("code-handoffs.commit", { commit: h.commit.slice(0, 12) })}</span>
            <span className="min-w-0 break-all">{h.dirs.length === 1 && h.dirs[0] === "." ? t("code-handoffs.whole") : t("code-handoffs.folders", { folders: h.dirs.join(", ") })}</span>
            <span>{t("code-handoffs.amount", { count: h.files, size: bytes(h.bytes) })}</span>
            <span>{t(h.access === "edit" ? "code-handoffs.access_edit" : "code-handoffs.access_read")}</span>
            <span>{t(h.delegate ? "code-handoffs.delegate_yes" : "code-handoffs.delegate_no")}</span>
            {h.phase === "sent" || h.phase === "preparing" ? <span>{t("code-handoffs.until", { at: clock(h.expires_at) })}</span> : null}
          </div>
          {story(h).map((line) => <p key={line} className="mt-1.5 break-words text-meta text-ink-2">{line}</p>)}
          {h.error && h.target.online ? <p className="mt-1.5 break-words text-meta text-orange">{t("code-handoffs.last_error", { error: h.error })}</p> : null}
          {h.can_return || h.can_revoke || h.can_discard ? (
            <div className="mt-2.5 flex flex-wrap gap-2">
              {h.can_return ? <Button busy={busy === h.id} disabled={busy !== ""} onClick={() => void run(h, "return")}>{t(h.access === "edit" ? "code-handoffs.return" : "code-handoffs.finish")}</Button> : null}
              {h.can_revoke && !ended(h) ? <Button disabled={busy !== ""} onClick={() => setAsking({ handoff: h, step: "revoke" })}>{t("code-handoffs.revoke")}</Button> : null}
              {h.can_revoke && ended(h) ? <Button disabled={busy !== ""} onClick={() => void run(h, "revoke")}>{t("code-handoffs.forget")}</Button> : null}
              {h.can_discard ? <Button tone="danger" disabled={busy !== ""} onClick={() => setAsking({ handoff: h, step: "discard" })}>{t("code-handoffs.discard")}</Button> : null}
            </div>
          ) : null}
        </div>
      ))}
      <Dialog
        open={asking !== null}
        onClose={() => setAsking(null)}
        title={asking ? t(`code-handoffs.${asking.step}_title`, { target: asking.handoff.target.name }) : ""}
        footer={asking ? (
          <>
            <Button onClick={() => setAsking(null)}>{t("common.cancel")}</Button>
            <Button tone="danger" onClick={() => void run(asking.handoff, asking.step)}>{t(`code-handoffs.${asking.step}`)}</Button>
          </>
        ) : null}
      >
        {asking ? <p className="text-meta text-ink-2">{asking.step === "discard" && !((asking.handoff.unreturned ?? 0) > 0) ? t("code-handoffs.discard_body_unknown") : t(`code-handoffs.${asking.step}_body`, { count: asking.handoff.unreturned ?? 0 })}</p> : null}
      </Dialog>
    </Group>
  );
}
