import { useEffect, useMemo, useRef, useState, type Dispatch, type SetStateAction } from "react";

// 能力注册表先放在前端，下一步收敛为服务端注册表与聚合接口。
// TODO(i18n): move all user-facing strings to en / zh-Hans / ja.

import { errorText } from "../../lib/api";
import { modelSummary, type ModelProvider, type ModelPurpose } from "../../lib/model-config";
import { draftFor, modelPatch, providersFor, resetPatch, saveModelPurpose, supportsField } from "../../lib/model-config-execution";
import { useShownManager } from "../../lib/manager-choice";
import { getAssistantModules, isAssistantModulesUnsupported, isModuleSavedEnabled, setAssistantModuleState, type AssistantModulesView } from "../../lib/settings/manager-modules";
import { patchAssistant } from "../../lib/store";
import { IconButton, Switch } from "../../ui/atoms";

type AssistantProfile = Record<string, unknown> & {
  auto_supervision_mode?: string;
  auto_supervision_messages?: boolean;
};
type AssistantWriteResult = AssistantProfile & Parameters<typeof patchAssistant>[0];

type Cap = {
  id: string;
  title: string;
  group: string;
  desc: string;
  purposes: string[];
  frequency: string;
  switchKey?: string;
  invert?: boolean;
  switchKind?: "bool" | "supervision";
  noMaster?: boolean;
  source?: string;
  noSwitchLabel?: string;
  usageNote?: string;
};

const GROUPS = ["收件箱", "督办与会话", "记忆与知识", "回顾与复盘", "其他"];

// 这些能力的调用没有可靠归到独立用途，不借用共享用途的数字。
const UNATTRIBUTED = new Set(["inbox-twin", "auto-compact", "memory-dreaming", "weekly-review", "project-review", "fleet-autonomy", "schedules"]);
const USAGE_PURPOSES: Record<string, string[]> = {
  "timeline-highlights": ["timeline.importance"],
  "agent-follow": ["agent.triage"],
};

const PROFILE_SWITCH_KEYS = new Set([
  "agent_auto_naming",
  "idle_auto_compact",
  "kb_topics",
  "memory_dreaming",
  "timeline_highlights",
  "auto_supervision_mode",
  "auto_supervision_messages",
  "supervision_digest_enabled",
  "agent_auto_naming_max",
  "idle_auto_compact_minutes",
  "idle_auto_compact_tokens",
  "agy_idle_auto_compact",
  "owner_words_triage_enabled",
  "inbox_triage_enabled",
  "inbox_translate_enabled",
  "schedules_paused",
]);

const NEW_GATE_KEYS = new Set(["inbox_triage_enabled", "inbox_translate_enabled", "schedules_paused"]);
const EXTERNAL_SWITCH_KEYS = new Set([
  "inbox_agent_enabled",
  "agents_triage_enabled",
  "project_review_enabled",
  "internal_fleet_autonomy",
]);
const SUPERVISION_MODES = ["all", "outcomes", "off"] as const;
const SUPERVISION_LABELS: Record<string, string> = {
  all: "全部督办",
  outcomes: "只报结果",
  off: "关闭",
};

type BoolControl = { key: string; label: string };
const BOOLEAN_CONTROLS: Record<string, BoolControl[]> = {
  supervision: [
    { key: "auto_supervision_messages", label: "自动督办消息" },
    { key: "supervision_digest_enabled", label: "督办摘要" },
  ],
  "auto-compact": [{ key: "agy_idle_auto_compact", label: "AGY 闲置压缩" }],
  "inbox-triage": [{ key: "owner_words_triage_enabled", label: "主人话语分诊" }],
};

type NumberControl = { key: string; label: string; min: number; max: number; unit: string };
const NUMBER_CONTROLS: Record<string, NumberControl[]> = {
  "auto-naming": [{ key: "agent_auto_naming_max", label: "每会话最多改名", min: 1, max: 1000, unit: "次" }],
  "auto-compact": [
    { key: "idle_auto_compact_minutes", label: "闲置时间", min: 1, max: 1440, unit: "分钟" },
    { key: "idle_auto_compact_tokens", label: "压缩阈值", min: 10000, max: 10000000, unit: "tokens" },
  ],
};

// 记忆整理的模型调用尚未确认，不能借用共享的知识库用途。
const UNCONFIRMED_MODEL_CAPS = new Set(["memory-dreaming"]);

const CAPS: Cap[] = [
  { id: "inbox-triage", title: "收件箱分诊与裁决", group: "收件箱", desc: "给新消息分类、判断是否需要你处理", purposes: ["inbox.triage", "inbox.judge"], frequency: "冷却 10 分钟 · 复查 60 分钟", switchKey: "inbox_triage_enabled", usageNote: "共享用途，按用途统计" },
  { id: "inbox-twin", title: "AI 分身", group: "收件箱", desc: "替你处理一部分收件箱事务", purposes: ["inbox.agent"], frequency: "新消息触发 · 等待 5 分钟 · 并发 1", switchKey: "inbox_agent_enabled", source: "inbox 配置", usageNote: "分身会话用量未单独归因" },
  { id: "supervision", title: "督办与编排", group: "督办与会话", desc: "盯派发出去的任务，催进度、报停滞", purposes: ["assistant.supervise"], frequency: "按攒批窗口与停滞阈值", switchKey: "auto_supervision_mode", switchKind: "supervision" },
  { id: "agent-follow", title: "Agent 自动跟进", group: "督办与会话", desc: "替你追问、补充决策、处理失败重试", purposes: ["agent.triage"], frequency: "最多重试 4 次 · 唤醒上限 6", switchKey: "agents_triage_enabled", source: "Agent 配置", usageNote: "后续 Agent 轮次未全部归因" },
  { id: "auto-naming", title: "会话与 Agent 自动命名", group: "督办与会话", desc: "给会话和 Agent 任务起标题", purposes: ["agent.naming", "assistant.title"], frequency: "每会话最多 1 次", switchKey: "agent_auto_naming" },
  { id: "auto-compact", title: "上下文自动压缩", group: "督办与会话", desc: "对话太长或闲置时自动摘要", purposes: [], frequency: "闲置 30 分钟或达到 token 阈值", switchKey: "idle_auto_compact", usageNote: "未按用途单独记账" },
  { id: "memory-dreaming", title: "记忆整理", group: "记忆与知识", desc: "把闲置对话里的偏好固化成长期记忆", purposes: ["kb"], frequency: "闲置时每天最多一次", switchKey: "memory_dreaming", usageNote: "具体模型用途未确认" },
  { id: "kb-topics", title: "知识主题整理", group: "记忆与知识", desc: "从聊天与文档里提取知识点、归入主题", purposes: ["kb.topics", "kb"], frequency: "随知识库扫描", switchKey: "kb_topics" },
  { id: "weekly-review", title: "每周回顾", group: "回顾与复盘", desc: "每周生成一份回顾", purposes: [], frequency: "每周一次（默认周五 17:00）", source: "weekly-review 扩展", usageNote: "扩展调用的用途归属未确认" },
  { id: "project-review", title: "项目复盘", group: "回顾与复盘", desc: "按项目做复盘并发送到指定会话", purposes: [], frequency: "任务事件触发", switchKey: "project_review_enabled", source: "manager.json · 只读", usageNote: "无 Web 开关，用量未归因" },
  { id: "fleet-autonomy", title: "内部巡检与内部自治", group: "其他", desc: "受信任的内部操作免确认改设置，不是独立定时任务", purposes: [], frequency: "按内部操作发生", switchKey: "internal_fleet_autonomy", source: "manager.json · 仅 owner", usageNote: "自身不产生模型请求" },
  { id: "timeline-highlights", title: "时间线重点", group: "其他", desc: "给重要回复打标记", purposes: ["timeline.importance", "inbox.triage"], frequency: "时间线变化时判断", switchKey: "timeline_highlights" },
  { id: "translate", title: "翻译", group: "其他", desc: "自动翻译消息与文本", purposes: ["translate"], frequency: "新消息与文本事件驱动", switchKey: "inbox_translate_enabled" },
  { id: "meeting-minutes", title: "会议摘要与纪要", group: "其他", desc: "录音结束后生成纪要或短摘要", purposes: ["meeting.minutes", "meeting.room"], frequency: "每次录音结束后", noMaster: true, usageNote: "短摘要用途待确认" },
  { id: "schedules", title: "定时任务与例程", group: "回顾与复盘", desc: "按 cron 或重复规则运行的任务，每个任务有自己的开关", purposes: ["task"], frequency: "按每个任务的 cron / 重复设置", switchKey: "schedules_paused", invert: true, usageNote: "任务级请求量归因未确认" },
];

type UsageLike = {
  calls?: number;
  call_count?: number;
  requests?: number;
  input_tokens?: number;
  inputTokens?: number;
  output_tokens?: number;
  outputTokens?: number;
};

function num(v: unknown): number {
  return typeof v === "number" && Number.isFinite(v) ? v : 0;
}

function usageCalls(u?: UsageLike | null): number {
  if (!u) return 0;
  return num(u.calls ?? u.call_count ?? u.requests);
}

function usageTokens(u?: UsageLike | null): number {
  if (!u) return 0;
  return num(u.input_tokens ?? u.inputTokens) + num(u.output_tokens ?? u.outputTokens);
}

function fmt(n: number): string {
  if (n >= 10000) return (n / 10000).toFixed(1) + " 万";
  return String(n);
}

function supervisionModeOf(profile: AssistantProfile): string {
  if (typeof profile.auto_supervision_mode === "string") return profile.auto_supervision_mode;
  if (typeof profile.auto_supervision_messages === "boolean") return profile.auto_supervision_messages ? "all" : "off";
  return "";
}

function capEnabled(cap: Cap, profile: AssistantProfile): boolean {
  if (!cap.switchKey || EXTERNAL_SWITCH_KEYS.has(cap.switchKey)) return false;
  if (cap.switchKind === "supervision") {
    const mode = supervisionModeOf(profile);
    return mode === "all" || mode === "outcomes";
  }
  if (cap.switchKey === "kb_topics") return profile.kb_topics !== false;
  return profile[cap.switchKey] === true;
}

function writableModelPurpose(p: ModelPurpose): boolean {
  if ("disabled" in p && p.disabled === true) return false;
  return supportsField(p, "provider") || supportsField(p, "model");
}

function encodeModelValue(provider: string, model: string): string {
  return JSON.stringify([provider, model]);
}

function PurposeModelSelect({ p, providers, disabled, ariaLabel, onPick }: {
  p: ModelPurpose;
  providers: ModelProvider[];
  disabled: boolean;
  ariaLabel: string;
  onPick: (pick: { provider: string; model: string } | null) => void;
}) {
  const options: { value: string; label: string }[] = [];
  const seen = new Set<string>();
  for (const provider of providersFor(p, providers)) {
    const models = provider.models?.length
      ? provider.models
      : provider.model ? [{ id: provider.model, name: provider.model }] : [];
    for (const model of models) {
      const value = encodeModelValue(provider.id, model.id);
      if (seen.has(value)) continue;
      seen.add(value);
      options.push({ value, label: (provider.name || provider.id) + " / " + (model.name || model.id) });
    }
  }

  const provider = p.override?.provider ?? "";
  const model = p.override?.model ?? "";
  const value = provider || model ? encodeModelValue(provider, model) : "";
  if (value && !seen.has(value)) {
    const providerName = providers.find((item) => item.id === provider)?.name || provider || "未指定提供方";
    options.unshift({ value, label: providerName + " / " + (model || "默认模型") + "（当前）" });
  }
  const inherited = modelSummary(p, providers);
  const noRevision = !Number.isFinite(p.revision);

  return (
    <select
      aria-label={ariaLabel}
      value={value}
      disabled={disabled || noRevision}
      title={noRevision ? "该用途缺少 revision，暂时不能保存" : undefined}
      className="h-9 max-w-full min-w-0 flex-1 rounded-control border border-line bg-inset px-2 text-meta text-ink outline-none disabled:opacity-50 sm:w-60 sm:flex-none"
      onChange={(event) => {
        const raw = event.target.value;
        if (!raw) {
          onPick(null);
          return;
        }
        const [nextProvider, nextModel] = JSON.parse(raw) as [string, string];
        onPick({ provider: nextProvider, model: nextModel });
      }}
    >
      <option value="">跟随继承/默认{inherited ? "（" + inherited + "）" : ""}</option>
      {options.map((option) => <option key={option.value} value={option.value}>{option.label}</option>)}
    </select>
  );
}

function NumberSetting({ label, value, min, max, unit, disabled, onCommit }: {
  label: string;
  value: number;
  min: number;
  max: number;
  unit: string;
  disabled: boolean;
  onCommit: (next: number) => Promise<boolean>;
}) {
  const [draft, setDraft] = useState(String(value));
  const [validation, setValidation] = useState("");
  useEffect(() => setDraft(String(value)), [value]);

  const commit = async () => {
    if (disabled) return;
    const next = Number(draft);
    if (draft.trim() === "" || !Number.isInteger(next) || next < min || next > max) {
      setValidation("请输入 " + min + "–" + max + " 的整数");
      setDraft(String(value));
      return;
    }
    setValidation("");
    if (next === value) {
      setDraft(String(value));
      return;
    }
    const saved = await onCommit(next);
    if (!saved) setDraft(String(value));
  };

  return (
    <span className="flex flex-col gap-1">
      <label className="flex items-center gap-2 text-submeta text-ink-3">
        <span>{label}</span>
        <input
          type="number"
          inputMode="numeric"
          min={min}
          max={max}
          step={1}
          value={draft}
          disabled={disabled}
          aria-label={label}
          aria-invalid={!!validation}
          onChange={(event) => { setDraft(event.target.value); setValidation(""); }}
          onBlur={() => void commit()}
          onKeyDown={(event) => {
            if (event.key === "Enter") event.currentTarget.blur();
            if (event.key === "Escape") { setDraft(String(value)); setValidation(""); event.currentTarget.blur(); }
          }}
          className="h-9 w-24 rounded-control border border-line bg-inset px-2 text-meta text-ink outline-none disabled:opacity-50"
        />
        <span>{unit}</span>
      </label>
      {validation ? <span className="text-submeta text-red">{validation}</span> : null}
    </span>
  );
}

type LoadState = {
  loading: boolean;
  error: string;
  purposes: Map<string, ModelPurpose>;
  providers: ModelProvider[];
  profile: AssistantProfile;
};

export function BackgroundAiPage({ onToggleSidebar }: { onToggleSidebar: () => void }) {
  const manager = useShownManager();
  const [state, setState] = useState<LoadState>({ loading: true, error: "", purposes: new Map(), providers: [], profile: {} });
  const [switchBusy, setSwitchBusy] = useState<Set<string>>(new Set());
  const [switchErrors, setSwitchErrors] = useState<Record<string, string>>({});
  const [modelBusy, setModelBusy] = useState<Set<string>>(new Set());
  const [modelErrors, setModelErrors] = useState<Record<string, string>>({});
  const [modules, setModules] = useState<AssistantModulesView | null>(null);
  const [modulesLoading, setModulesLoading] = useState(true);
  const [moduleLoadError, setModuleLoadError] = useState("");
  const mounted = useRef(true);

  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  useEffect(() => {
    let alive = true;
    (async () => {
      try {
        const token = localStorage.getItem("persona.token");
        const headers = token ? { Authorization: "Bearer " + token } : undefined;
        const [mcRes, asRes] = await Promise.all([
          fetch("/api/v1/model-config", { headers }),
          fetch("/api/v1/assistant", { headers }),
        ]);
        if (!mcRes.ok) throw new Error("模型配置接口 " + mcRes.status);
        const mc = await mcRes.json();
        const as = asRes.ok ? await asRes.json() : {};
        const list: ModelPurpose[] = mc.purposes ?? mc.data?.purposes ?? [];
        const providers: ModelProvider[] = mc.providers ?? mc.data?.providers ?? [];
        if (!alive) return;
        setState({
          loading: false,
          error: "",
          purposes: new Map(list.map((p) => [p.id, p])),
          providers,
          profile: (as ?? {}) as AssistantProfile,
        });
      } catch (err) {
        if (!alive) return;
        setState((s) => ({ ...s, loading: false, error: err instanceof Error ? err.message : "加载失败" }));
      }
    })();
    return () => { alive = false; };
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    let alive = true;
    if (!manager) {
      setModules(null);
      setModulesLoading(false);
      setModuleLoadError("");
      return () => { alive = false; ac.abort(); };
    }
    setModules(null);
    setModulesLoading(true);
    setModuleLoadError("");
    getAssistantModules(manager, { signal: ac.signal, dedupe: false })
      .then((view) => { if (alive) setModules(view); })
      .catch((err) => {
        if (!alive || ac.signal.aborted) return;
        if (!isAssistantModulesUnsupported(err)) setModuleLoadError(errorText(err) || "读取失败");
      })
      .finally(() => { if (alive) setModulesLoading(false); });
    return () => { alive = false; ac.abort(); };
  }, [manager]);

  const totalCalls7d = useMemo(() => {
    const seen = new Set<string>();
    let total = 0;
    for (const [id, p] of state.purposes) {
      if (seen.has(id)) continue;
      seen.add(id);
      total += usageCalls(p.usage);
    }
    return total;
  }, [state.purposes]);

  const enabledCount = CAPS.filter((cap) => capEnabled(cap, state.profile)).length;

  const setBusy = (setter: Dispatch<SetStateAction<Set<string>>>, id: string, busy: boolean) => {
    setter((previous) => {
      const next = new Set(previous);
      if (busy) next.add(id);
      else next.delete(id);
      return next;
    });
  };

  const saveSetting = async (cap: Cap, key: string | undefined, next: boolean | string | number): Promise<boolean> => {
    if (!key || !PROFILE_SWITCH_KEYS.has(key) || switchBusy.has(cap.id)) return false;
    const legacySupervision = key === "auto_supervision_mode" && typeof state.profile.auto_supervision_mode !== "string";
    const body = cap.invert && key === "schedules_paused"
      ? { schedules_paused: !next }
      : key === "timeline_highlights"
        ? { timeline_highlights: next, expected_timeline_highlights: state.profile.timeline_highlights === true }
        : legacySupervision
          ? { auto_supervision_messages: next !== "off" }
          : { [key]: next };

    setBusy(setSwitchBusy, cap.id, true);
    setSwitchErrors((errors) => ({ ...errors, [cap.id]: "" }));
    try {
      const token = localStorage.getItem("persona.token");
      const res = await fetch("/api/v1/assistant", {
        method: "PUT",
        headers: { ...(token ? { Authorization: "Bearer " + token } : {}), "Content-Type": "application/json" },
        body: JSON.stringify(body),
      });
      if (!res.ok) throw new Error("保存失败（" + res.status + "）");
      const result = (await res.json()) as AssistantWriteResult;
      const confirmed = legacySupervision
        ? { auto_supervision_messages: result.auto_supervision_messages ?? next !== "off" }
        : { [key]: result[key] ?? (cap.invert ? !next : next) };
      const saved = { ...result, ...confirmed } as AssistantWriteResult;
      // patchAssistant 只合并本地快照；真实持久化由上面的 PUT 完成。
      patchAssistant(saved);
      if (mounted.current) {
        setState((current) => ({ ...current, profile: { ...current.profile, ...saved } }));
      }
      return true;
    } catch (err) {
      if (mounted.current) setSwitchErrors((errors) => ({ ...errors, [cap.id]: errorText(err) || "保存失败" }));
      return false;
    } finally {
      if (mounted.current) setBusy(setSwitchBusy, cap.id, false);
    }
  };

  const saveRecording = async (on: boolean) => {
    const cardId = "meeting-minutes";
    if (!modules || switchBusy.has(cardId)) return;
    setBusy(setSwitchBusy, cardId, true);
    setSwitchErrors((errors) => ({ ...errors, [cardId]: "" }));
    try {
      const view = await setAssistantModuleState(manager, "recording", on ? "enabled" : "disabled");
      if (mounted.current) setModules(view);
    } catch (err) {
      if (mounted.current) setSwitchErrors((errors) => ({ ...errors, [cardId]: errorText(err) || "保存失败" }));
    } finally {
      if (mounted.current) setBusy(setSwitchBusy, cardId, false);
    }
  };

  const saveModel = async (p: ModelPurpose, pick: { provider: string; model: string } | null) => {
    if (modelBusy.has(p.id) || !Number.isFinite(p.revision)) return;
    setBusy(setModelBusy, p.id, true);
    setModelErrors((errors) => ({ ...errors, [p.id]: "" }));
    try {
      const draft = draftFor(p);
      const patch = pick
        ? modelPatch(p, {
            ...draft,
            provider: pick.provider,
            model: pick.model,
            effort: pick.provider === draft.provider ? draft.effort : "",
            orchestrator: pick.provider === draft.provider ? draft.orchestrator : undefined,
          })
        : resetPatch(p, draft.runtime, draft.config_dir);
      const result = await saveModelPurpose(p, patch);
      if (mounted.current) {
        setState((current) => {
          const purposes = new Map(current.purposes);
          purposes.set(result.purpose.id, result.purpose);
          return { ...current, purposes, providers: result.providers ?? current.providers };
        });
      }
    } catch (err) {
      if (mounted.current) setModelErrors((errors) => ({ ...errors, [p.id]: errorText(err) || "保存失败" }));
    } finally {
      if (mounted.current) setBusy(setModelBusy, p.id, false);
    }
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-page text-ink">
      <header className="shrink-0 px-6 pt-8">
        <div className="mx-auto flex max-w-5xl items-start gap-2">
          <IconButton icon="sidebar" label="侧栏" onClick={onToggleSidebar} className="mt-1" />
          <div className="min-w-0">
            <h1 className="text-xl font-semibold">后台智能</h1>
            <p className="mt-1 text-meta text-ink-3">
              所有会在后台调用模型的能力，统一在这里查看。默认关闭，开启需要你明确授权；本页可直接修改开关和模型覆盖，由配置文件或扩展管理的项目仍只读。
            </p>
          </div>
        </div>
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto">
        <main className="mx-auto max-w-5xl px-6 pb-8">
          <div className="mt-5 flex flex-wrap items-center gap-3 rounded-card border border-line bg-surface px-4 py-3 text-meta text-ink-2">
          <span>已知开启 <b className="text-ink">{enabledCount}</b> 项</span>
          <span className="text-line-strong">|</span>
          <span>模型用途近 7 天共 <b className="text-ink">{fmt(totalCalls7d)}</b> 次调用</span>
          <span className="ml-auto text-submeta text-ink-3">用量来自 model_usage，仅覆盖已归因的调用</span>
        </div>

        {state.loading ? <div className="mt-8 text-center text-meta text-ink-3">正在读取模型与设置状态…</div> : null}
        {state.error ? (
          <div className="mt-6 rounded-card border border-red/30 bg-red-tint px-4 py-3 text-meta text-red">
            读取失败：{state.error}。请确认中枢已连接后刷新。
          </div>
        ) : null}

        {!state.loading && !state.error
          ? GROUPS.map((group) => {
              const caps = CAPS.filter((c) => c.group === group);
              if (!caps.length) return null;
              return (
                <section key={group} className="mt-7">
                  <div className="mb-2 px-0.5 text-label font-semibold tracking-wide text-ink-3">{group}</div>
                  <div className="overflow-hidden rounded-card border border-line bg-surface">
                    {caps.map((cap) => {
                      const purpose = cap.purposes.map((id) => state.purposes.get(id)).find(Boolean);
                      const model = cap.id === "memory-dreaming"
                        ? "用途未确认"
                        : purpose?.effective?.model
                          ? purpose.effective.model.split("/").slice(-1)[0]
                          : cap.purposes.length ? "继承默认模型" : "随会话或不单独计模型";
                      const unattributed = UNATTRIBUTED.has(cap.id);
                      const usageIds = USAGE_PURPOSES[cap.id] ?? cap.purposes;
                      const calls = usageIds.reduce((n, id) => n + usageCalls(state.purposes.get(id)?.usage), 0);
                      const tokens = usageIds.reduce((n, id) => n + usageTokens(state.purposes.get(id)?.usage), 0);
                      const raw = cap.switchKey ? state.profile[cap.switchKey] : undefined;
                      const externalManaged = !!cap.switchKey && EXTERNAL_SWITCH_KEYS.has(cap.switchKey);
                      const profileManaged = !!cap.switchKey && PROFILE_SWITCH_KEYS.has(cap.switchKey);
                      const supervisionMode = cap.switchKind === "supervision" ? supervisionModeOf(state.profile) : "";
                      const legacySupervision = cap.switchKey === "auto_supervision_mode" && typeof state.profile.auto_supervision_mode !== "string";
                      const known = cap.switchKey === "kb_topics"
                        ? true
                        : cap.switchKind === "supervision"
                          ? SUPERVISION_MODES.includes(supervisionMode as (typeof SUPERVISION_MODES)[number])
                          : typeof raw === "boolean";
                      const on = cap.switchKind === "supervision"
                        ? supervisionMode === "all" || supervisionMode === "outcomes"
                        : cap.switchKey === "kb_topics" ? raw !== false
                        : cap.invert ? raw !== true : raw === true;
                      const targetIds = UNCONFIRMED_MODEL_CAPS.has(cap.id) ? [] : cap.purposes;
                      const modelPurposes = targetIds
                        .map((id) => state.purposes.get(id))
                        .filter((p): p is ModelPurpose => !!p && writableModelPurpose(p));
                      const saving = switchBusy.has(cap.id) || modelPurposes.some((p) => modelBusy.has(p.id));
                      const visibleModes = legacySupervision ? ["all", "off"] : SUPERVISION_MODES;
                      const extraSwitches = (BOOLEAN_CONTROLS[cap.id] ?? []).filter((field) => typeof state.profile[field.key] === "boolean");
                      const numberFields = (NUMBER_CONTROLS[cap.id] ?? []).flatMap((field) => {
                        const value = state.profile[field.key];
                        return typeof value === "number" && Number.isFinite(value) ? [{ ...field, value }] : [];
                      });
                      const showRecording = cap.id === "meeting-minutes";
                      const recordingPresent = showRecording && !!modules && [...modules.enabled, ...modules.disabled, ...modules.opt_in, ...modules.loaded].includes("recording");
                      const recordingOn = !!modules && isModuleSavedEnabled(modules, "recording");
                      const hasControls = externalManaged || profileManaged || extraSwitches.length > 0 || numberFields.length > 0 || modelPurposes.length > 0 || showRecording;
                      return (
                        <div key={cap.id} className="border-t border-line px-4 py-3.5 first:border-t-0">
                          <div className="flex items-start gap-4">
                            <div className="min-w-0 flex-1">
                              <div className="flex items-center gap-2">
                                <span className="text-card-title font-medium text-ink">{cap.title}</span>
                                <span className={
                                  "rounded-chip px-2 py-0.5 text-submeta " +
                                  (!cap.switchKey
                                    ? "bg-inset text-ink-3"
                                    : externalManaged
                                      ? "bg-inset text-ink-3"
                                      : known && on ? "bg-green-tint text-green" : known ? "bg-inset text-ink-3" : "bg-orange-tint text-orange")
                                }>
                                  {!cap.switchKey ? cap.noSwitchLabel ?? "无统一总开关" : externalManaged ? "外部管理" : known ? (on ? "已开启" : "已关闭") : NEW_GATE_KEYS.has(cap.switchKey ?? "") ? "需中枢更新" : "待确认"}
                                </span>
                                {cap.source ? <span className="text-submeta text-ink-3">{cap.source}</span> : null}
                              </div>
                              <div className="mt-0.5 text-meta text-ink-3">{cap.desc}</div>
                              <div className="mt-1.5 flex flex-wrap gap-x-4 gap-y-1 text-submeta text-ink-3">
                                <span>模型：{model}</span>
                                <span>频率：{cap.frequency}</span>
                                <span>
                                  近 7 天：{unattributed ? "用量未单独归因" : calls ? fmt(calls) + " 次调用" : "暂无已归因调用"}
                                  {!unattributed && tokens ? " · " + fmt(tokens) + " tokens" : ""}
                                </span>
                                {cap.usageNote ? <span>{cap.usageNote}</span> : null}
                              </div>
                            </div>
                          </div>

                          {hasControls ? (
                            <div className="mt-2.5 flex flex-wrap items-center gap-x-5 gap-y-2">
                              {externalManaged ? <span className="text-submeta text-ink-3">由配置文件或扩展管理</span> : null}
                              {profileManaged && !known ? <span className="text-submeta text-ink-3">当前中枢未提供可编辑开关</span> : null}
                              {profileManaged && known && cap.switchKind === "supervision" ? (
                                <label className="flex items-center gap-2 text-submeta text-ink-3">
                                  <span>督办模式</span>
                                  <select
                                    aria-label={cap.title + "督办模式"}
                                    value={supervisionMode}
                                    disabled={saving}
                                    onChange={(event) => void saveSetting(cap, cap.switchKey, event.target.value)}
                                    className="h-9 rounded-control border border-line bg-inset px-2 text-meta text-ink outline-none disabled:opacity-50"
                                  >
                                    {visibleModes.map((mode) => <option key={mode} value={mode}>{SUPERVISION_LABELS[mode]}</option>)}
                                  </select>
                                </label>
                              ) : null}
                              {profileManaged && known && cap.switchKind !== "supervision" ? (
                                <div className="flex items-center gap-2 text-submeta text-ink-3">
                                  <span>启用</span>
                                  <Switch
                                    on={on}
                                    disabled={saving}
                                    label={cap.title + "开关"}
                                    onChange={(next) => void saveSetting(cap, cap.switchKey, next)}
                                  />
                                </div>
                              ) : null}

                              {extraSwitches.map((field) => (
                                <div key={field.key} className="flex items-center gap-2 text-submeta text-ink-3">
                                  <span>{field.label}</span>
                                  <Switch
                                    on={state.profile[field.key] === true}
                                    disabled={saving}
                                    label={field.label}
                                    onChange={(next) => void saveSetting(cap, field.key, next)}
                                  />
                                </div>
                              ))}
                              {numberFields.map((field) => (
                                <NumberSetting
                                  key={field.key}
                                  label={field.label}
                                  value={field.value}
                                  min={field.min}
                                  max={field.max}
                                  unit={field.unit}
                                  disabled={saving}
                                  onCommit={(next) => saveSetting(cap, field.key, next)}
                                />
                              ))}
                              {showRecording ? (
                                modulesLoading ? <span className="text-submeta text-ink-3">正在读取录音模块…</span>
                                  : recordingPresent ? (
                                    <div className="flex items-center gap-2 text-submeta text-ink-3">
                                      <span>录音模块</span>
                                      <Switch on={recordingOn} disabled={saving} label="录音模块" onChange={(next) => void saveRecording(next)} />
                                    </div>
                                  ) : moduleLoadError ? <span className="text-submeta text-ink-3">录音模块状态未确认</span>
                                    : <span className="text-submeta text-ink-3">录音模块由扩展管理</span>
                              ) : null}

                              {modelPurposes.map((p) => (
                                <label key={p.id} className="flex min-w-0 flex-1 items-center gap-2 text-submeta text-ink-3 sm:flex-none">
                                  <span className="shrink-0">{modelPurposes.length > 1 ? p.name || p.id : "模型"}</span>
                                  <PurposeModelSelect
                                    p={p}
                                    providers={state.providers}
                                    disabled={saving}
                                    ariaLabel={cap.title + "模型"}
                                    onPick={(pick) => void saveModel(p, pick)}
                                  />
                                </label>
                              ))}
                              {saving ? <span className="text-submeta text-ink-3">保存中…</span> : null}
                            </div>
                          ) : null}

                          {switchErrors[cap.id] ? (
                            <p className="mt-2 text-submeta text-red">设置保存失败：{switchErrors[cap.id]}</p>
                          ) : null}
                          {showRecording && moduleLoadError ? (
                            <p className="mt-2 text-submeta text-red">录音模块读取失败：{moduleLoadError}</p>
                          ) : null}
                          {modelPurposes.map((p) => modelErrors[p.id] ? (
                            <p key={p.id} className="mt-2 text-submeta text-red">模型保存失败（{p.name || p.id}）：{modelErrors[p.id]}</p>
                          ) : null)}
                        </div>
                      );
                    })}
                  </div>
                </section>
              );
            })
          : null}

        <p className="mt-6 text-submeta text-ink-3">
          请求量是近似值：共享用途可能被多张能力卡引用，顶部汇总按用途去重；CLI Agent、主会话和部分扩展的调用尚未全部归因，也没有费用数据。
        </p>
        </main>
      </div>
    </div>
  );
}
