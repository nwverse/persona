// Conversation & direction notes (#10086, #40579, docs/assistant/unified-entry.md "Direction notes"): what the owner
// writes for each pinned conversation or current direction — its rules, the readings that prove progress, its terms.
// The hub gives them to that conversation as part of its own instructions and to the Agents newly started for it; no
// other chat sees them. The list combines GET /api/v1/assistant/leaders with pinned ordinary conversations
// (`pinned_conversations`), deduplicated, reading each pinned chat's notes via GET /assistant/directions/{id} (falling
// back to empty notes on legacy 404); a save PUTs …/directions/{id}/notes, one conversation at a time.
import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, ApiError, enc, errorText } from "../../lib/api";
import { parseConversationPins } from "../../lib/assistant-conversation-pins";
import { isBackgroundSupervisor } from "../../lib/background-supervisor";
import { ago } from "../../lib/format";
import type { AssistantInfo } from "../../lib/types";
import { Button, cx, Loading, toast } from "../../ui/atoms";
import { Group, Row, settingsFieldClass } from "./SettingsParts";
import { textareaClass } from "../assistant/parts";

/** The hub keeps at most this many characters (directionNotesMost). */
export const DIRECTION_NOTES_MAX = 4000;

export type DirectionAutoReviewPolicy = "" | "off" | "on_demand" | "before_leader";

export interface DirectionNotesEntry {
  id: string;
  name?: string;
  title?: string;
  project?: string;
  ended?: boolean;
  notes?: string;
  notes_at?: string;
  auto_review_policy?: DirectionAutoReviewPolicy;
}

/** The hub calls; tests swap them. */
export interface DirectionNotesDeps {
  list: () => Promise<DirectionNotesEntry[]>;
  save: (id: string, notes: string) => Promise<string>;
  savePolicy?: (id: string, policy: DirectionAutoReviewPolicy) => Promise<DirectionAutoReviewPolicy>;
}

async function listDirectionsAndPinnedConversations(scoped: typeof api): Promise<DirectionNotesEntry[]> {
  const leadersRes = await scoped<{ leaders?: DirectionNotesEntry[] }>("/assistant/leaders");
  const leaders = leadersRes.leaders ?? [];
  const seen = new Set(leaders.filter((d) => d.id && !d.ended).map((d) => d.id));

  let assistant: AssistantInfo | null = null;
  try {
    assistant = await scoped<AssistantInfo>("/assistant");
  } catch {
    return leaders;
  }
  const pins = parseConversationPins(assistant?.pinned_conversations).filter(
    (pin) =>
      pin.conversation_id
      && pin.conversation_id !== assistant?.main
      && !isBackgroundSupervisor(assistant, pin.conversation_id)
      && !seen.has(pin.conversation_id),
  );
  if (!pins.length) return leaders;

  const titleById = new Map<string, string>();
  for (const conv of assistant?.conversations ?? []) {
    if (conv.session_id && !conv.deleted && !conv.archived && conv.title?.trim()) {
      titleById.set(conv.session_id, conv.title.trim());
    }
  }
  const pinnedEntries = await Promise.all(
    pins.map(async (pin): Promise<DirectionNotesEntry> => {
      const fallbackTitle = titleById.get(pin.conversation_id);
      try {
        const detail = await scoped<{
          name?: string;
          project?: string;
          notes?: string;
          notes_at?: string | null;
          auto_review_policy?: DirectionAutoReviewPolicy;
        }>(`/assistant/directions/${enc(pin.conversation_id)}`);
        return {
          id: pin.conversation_id,
          name: detail?.name?.trim() || undefined,
          title: fallbackTitle,
          project: detail?.project?.trim() || undefined,
          notes: typeof detail?.notes === "string" ? detail.notes : "",
          notes_at: typeof detail?.notes_at === "string" && detail.notes_at ? detail.notes_at : undefined,
          auto_review_policy: detail?.auto_review_policy ?? "",
        };
      } catch (e) {
        if (e instanceof ApiError && (e.status === 404 || e.status === 405)) {
          return { id: pin.conversation_id, title: fallbackTitle, notes: "" };
        }
        return { id: pin.conversation_id, title: fallbackTitle, notes: "" };
      }
    }),
  );
  return [...leaders, ...pinnedEntries];
}

export function directionNotesDeps(scoped: typeof api = api): DirectionNotesDeps {
  return {
    list: () => listDirectionsAndPinnedConversations(scoped),
    save: async (id, notes) => (await scoped<{ notes?: string }>(`/assistant/directions/${enc(id)}/notes`, { method: "PUT", json: { notes } })).notes ?? "",
    savePolicy: async (id, policy) =>
      (await scoped<{ auto_review_policy?: DirectionAutoReviewPolicy }>(`/assistant/directions/${enc(id)}/auto-review-policy`, {
        method: "PUT",
        json: { auto_review_policy: policy },
      })).auto_review_policy ?? "",
  };
}

export function DirectionNotes({ deps, onOpenPermissions }: { deps: DirectionNotesDeps; onOpenPermissions?: () => void }) {
  const [state, setState] = useState<{ deps: DirectionNotesDeps; list: DirectionNotesEntry[] | null; error: string }>({
    deps,
    list: null,
    error: "",
  });
  const list = state.deps === deps ? state.list : null;
  const error = state.deps === deps ? state.error : "";
  useEffect(() => {
    let live = true;
    setState((prev) => (prev.deps === deps && prev.list === null && prev.error === "" ? prev : { deps, list: null, error: "" }));
    deps.list().then(
      (all) => live && setState({ deps, list: all.filter((d) => d.id && !d.ended), error: "" }),
      (e) => live && setState({ deps, list: [], error: errorText(e) }),
    );
    return () => { live = false; };
  }, [deps]);
  return (
    <Group anchor="direction-notes" title={t("settings-directionnotes.title")} footer={t("settings-directionnotes.footer")}>
      {onOpenPermissions && (
        <Row anchor="direction-permissions" label={t("settings-directionnotes.permissions")} hint={<span className="whitespace-normal">{t("settings-directionnotes.permissions_hint")}</span>} wrapHint onClick={onOpenPermissions} />
      )}
      {list === null ? (
        <div className="px-4 py-4"><Loading /></div>
      ) : list.length === 0 ? (
        <p className="px-4 py-4 text-label leading-relaxed text-ink-3">
          {error ? t("settings-directionnotes.load_failed", { error }) : t("settings-directionnotes.empty")}
        </p>
      ) : (
        list.map((d) => <DirectionNotesRow key={d.id} entry={d} deps={deps} />)
      )}
    </Group>
  );
}

function DirectionNotesRow({ entry, deps }: { entry: DirectionNotesEntry; deps: DirectionNotesDeps }) {
  const name = entry.name?.trim() || entry.title?.trim() || entry.id;
  const [base, setBase] = useState(entry.notes ?? "");
  const [text, setText] = useState(entry.notes ?? "");
  const [at, setAt] = useState(entry.notes_at);
  const [busy, setBusy] = useState(false);
  const [policy, setPolicy] = useState<DirectionAutoReviewPolicy>(entry.auto_review_policy ?? "");
  const [policyBusy, setPolicyBusy] = useState(false);
  const mountedRef = useRef(true);
  const depsRef = useRef(deps);
  depsRef.current = deps;
  const textRef = useRef(text);
  const policyRef = useRef(policy);
  const busyRef = useRef(false);
  const policyBusyRef = useRef(false);
  const saveSeqRef = useRef(0);
  const policySeqRef = useRef(0);
  useEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; };
  }, []);
  const changed = text !== base;
  const over = [...text].length > DIRECTION_NOTES_MAX;
  const changePolicy = async (next: DirectionAutoReviewPolicy) => {
    const savePolicy = depsRef.current.savePolicy;
    if (!savePolicy || policyBusyRef.current || next === policyRef.current) return;
    const activeDeps = depsRef.current;
    const prev = policyRef.current;
    const seq = ++policySeqRef.current;
    policyBusyRef.current = true;
    policyRef.current = next;
    setPolicy(next);
    setPolicyBusy(true);
    try {
      const kept = await savePolicy(entry.id, next);
      if (!mountedRef.current || depsRef.current !== activeDeps || seq !== policySeqRef.current) return;
      policyRef.current = kept;
      setPolicy(kept);
      toast(t("settings-directionnotes.policy_saved", { name }), "ok");
    } catch (e) {
      if (!mountedRef.current || depsRef.current !== activeDeps || seq !== policySeqRef.current) return;
      policyRef.current = prev;
      setPolicy(prev);
      toast(t("settings-directionnotes.policy_save_failed", { error: errorText(e) }), "error");
    } finally {
      if (seq === policySeqRef.current) {
        policyBusyRef.current = false;
        if (mountedRef.current) setPolicyBusy(false);
      }
    }
  };
  const save = async () => {
    const submitted = textRef.current;
    if (busyRef.current || submitted === base || [...submitted].length > DIRECTION_NOTES_MAX) return;
    const activeDeps = depsRef.current;
    const seq = ++saveSeqRef.current;
    busyRef.current = true;
    setBusy(true);
    try {
      const kept = await activeDeps.save(entry.id, submitted);
      if (!mountedRef.current || depsRef.current !== activeDeps || seq !== saveSeqRef.current) return;
      setBase(kept);
      if (textRef.current === submitted) {
        textRef.current = kept;
        setText(kept);
      }
      setAt(kept ? new Date().toISOString() : undefined);
      toast(t("settings-directionnotes.saved", { name }), "ok");
    } catch (e) {
      if (!mountedRef.current || depsRef.current !== activeDeps || seq !== saveSeqRef.current) return;
      toast(t("settings-directionnotes.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (seq === saveSeqRef.current) {
        busyRef.current = false;
        if (mountedRef.current) setBusy(false);
      }
    }
  };
  const meta = [entry.project ? t("settings-directionnotes.project", { name: entry.project }) : "", at && base ? t("settings-directionnotes.edited", { when: ago(at) }) : ""]
    .filter(Boolean).join(" · ");
  return (
    <div className="px-4 py-3" data-direction={entry.id}>
      <div className="mb-2 flex items-center gap-2">
        <span className="min-w-0 flex-1 truncate text-meta font-medium text-ink">{name}</span>
        {meta && <span className="shrink-0 truncate text-submeta text-ink-3">{meta}</span>}
      </div>
      <textarea
        className={cx(textareaClass, "min-h-[88px]")}
        rows={4}
        value={text}
        aria-label={t("settings-directionnotes.title") + " · " + name}
        placeholder={t("settings-directionnotes.placeholder")}
        onChange={(e) => {
          const next = e.target.value;
          textRef.current = next;
          setText(next);
        }}
      />
      <div className="mt-2 flex items-center gap-3">
        <span className={cx("min-w-0 flex-1 text-submeta tabular-nums", over ? "text-red" : "text-ink-3")}>
          {changed || over ? t("settings-directionnotes.count", { count: [...text].length, max: DIRECTION_NOTES_MAX }) : ""}
        </span>
        {changed && <Button tone="quiet" disabled={busy} onClick={() => { if (busyRef.current) return; textRef.current = base; setText(base); }}>{t("settings-assistantsettings.revert")}</Button>}
        <Button tone="primary" busy={busy} disabled={busy || !changed || over} onClick={() => void save()}>{t("common.save")}</Button>
      </div>
      {deps.savePolicy && (
        <div className="mt-2 flex items-center gap-3">
          <span className="min-w-0 flex-1 text-submeta text-ink-3">{t("settings-directionnotes.auto_review_policy")}</span>
          <select
            className={settingsFieldClass}
            aria-label={t("settings-directionnotes.auto_review_policy") + " · " + name}
            value={policy}
            disabled={policyBusy}
            onChange={(e) => void changePolicy(e.target.value as DirectionAutoReviewPolicy)}
          >
            <option value="">{t("settings-directionnotes.policy_inherit")}</option>
            <option value="off">{t("settings-directionnotes.policy_off")}</option>
            <option value="on_demand">{t("settings-directionnotes.policy_on_demand")}</option>
            <option value="before_leader">{t("settings-directionnotes.policy_before_leader")}</option>
          </select>
        </div>
      )}
    </div>
  );
}
