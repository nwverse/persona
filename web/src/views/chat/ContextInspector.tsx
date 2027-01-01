import { Fragment, useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { contextTier, type ContextTier } from "../../lib/context-usage";
import {
  formatToolPayload,
  handoffPreview,
  inspectorTurns,
  recoveryPreview,
  parseContextBlock,
  PREVIEW_LIMIT,
  segmentPreview,
  type buildContextInspector,
  type ContextSegment,
  type InjectionSemanticKind,
  type InspectorBucketKey,
} from "../../lib/context-inspector";
import { formatHitRate, unattributedContextTokens, type SessionInsights } from "../../lib/session-insights";
import { formatTokens, USAGE_COLOR } from "../../lib/tokens";
import { cx } from "../../ui/atoms";
import { DisclosureBody, DisclosureHeader, DisclosureSection } from "../../ui/DisclosureSection";
import { ErrorDetailsText } from "../../ui/ErrorNotice";
import { Icon } from "../../ui/icons";
import { MarkdownOnDemand } from "../../ui/MarkdownOnDemand";
import { useModalFocus } from "../../ui/overlay";

export const INSPECTOR_COLORS: Record<InspectorBucketKey, string> = {
  system_and_rules: USAGE_COLOR.cache_write,
  skills: "var(--hue-amber)",
  tools_and_mcp: USAGE_COLOR.cache_read,
  injections: USAGE_COLOR.in,
  turns_and_outputs: USAGE_COLOR.out,
  conversation: "var(--hue-pink)",
  tool_outputs: USAGE_COLOR.out,
};
const TIER_TEXT: Record<ContextTier, string> = { ok: "text-ink", warn: "text-orange", danger: "text-orange" };
export const inspectorColor = (key: InspectorBucketKey) => INSPECTOR_COLORS[key];
export const formatShare = (pct: number): string => {
  const clamped = Math.min(100, Math.max(0, Number.isFinite(pct) ? pct : 0));
  if (clamped > 0 && clamped < 0.5) return "<1%";
  return `${Math.round(clamped)}%`;
};
export const inspectorLabel = (key: InspectorBucketKey) =>
  key === "conversation" || key === "tool_outputs"
    ? t(`chat-sessioninsights.breakdown_${key}`)
    : t(`chat-sessioninsights.inspector_${key}`);

function injectionKindLabel(kind?: InjectionSemanticKind): string | null {
  if (!kind) return null;
  if (kind === "recovery") return t("chat-sessioninsights.inspector_kind_recovery");
  if (kind === "context") return t("chat-sessioninsights.inspector_kind_context");
  return t(`chat-sessioninsights.inspector_inj_${kind}`);
}

const isMemoryIndex = (s: ContextSegment) => s.contextKind === "memory" && s.document?.label === "MEMORY.md";
const restored = (s: ContextSegment) => s.contextKind === "handoff" || s.contextKind === "recovery";

function segmentLabel(s: ContextSegment) {
  if (restored(s) || isMemoryIndex(s)) return injectionKindLabel(s.contextKind)!;
  if (s.primaryRule && s.document) return t(`chat-sessioninsights.inspector_rules_${s.document.scope}`);
  if (s.kind === "runtime") return t(s.id.startsWith("system") ? "chat-sessioninsights.inspector_prompt" : "chat-sessioninsights.inspector_builtin_tools");
  if (s.label === "skills" && !s.document && s.kind === "system") return t("chat-sessioninsights.inspector_skills");
  if (s.label?.startsWith("global ")) return t("chat-sessioninsights.inspector_global", { file: s.label.slice(7) });
  if (s.label) return s.label;
  if (s.flag === "INJ" && s.contextKind) return injectionKindLabel(s.contextKind) ?? t(`chat-sessioninsights.inspector_kind_${s.kind}`);
  return t(`chat-sessioninsights.inspector_kind_${s.kind}`);
}

const history = (key: InspectorBucketKey) => key === "turns_and_outputs" || key === "conversation" || key === "tool_outputs";
const scopeLabel = (s: ContextSegment) => s.document ? t(`chat-sessioninsights.inspector_scope_${s.document.scope}`) : "";
const size = (tokens: number) => t("chat-sessioninsights.inspector_size", { tokens: formatTokens(tokens) });
const counts = (s: ContextSegment) => s.server && t("chat-sessioninsights.inspector_tool_counts", { eager: s.server.eager_tools, lazy: s.server.lazy_tools });

function segmentExcerpt(s: ContextSegment): string | undefined {
  if (s.document && s.bucket === "skills") return s.document.description;
  if (s.server && !s.server.configured_only) return counts(s);
  if (!s.itemId || s.flag === "INJ" || s.kind === "tool") return undefined;
  const raw = s.parts[0]?.text;
  if (!raw) return undefined;
  return raw.slice(0, 200);
}

function formatToolSections(segment: ContextSegment): { sections: { label?: string; text: string; isJson: boolean }[]; truncated: boolean } {
  const rawParts = segment.parts
    .map(p => ({ role: p.role, text: p.text ?? (p.input ? JSON.stringify(p.input) : "") }))
    .filter(p => p.text.trim().length > 0);
  if (!rawParts.length) return { sections: [], truncated: Boolean(segment.truncated) };
  const multi = rawParts.length > 1;
  let room = PREVIEW_LIMIT;
  let truncated = Boolean(segment.truncated);
  const sections: { label?: string; text: string; isJson: boolean }[] = [];
  for (const part of rawParts) {
    if (room <= 0) {
      truncated = true;
      break;
    }
    const formatted = formatToolPayload(part.text);
    const clipped = formatted.text.length > room;
    const text = clipped ? formatted.text.slice(0, room) : formatted.text;
    room -= text.length;
    truncated ||= formatted.truncated || clipped;
    const label = multi && part.role
      ? t(part.role === "input" ? "chat-sessioninsights.inspector_tool_input" : "chat-sessioninsights.inspector_tool_output")
      : undefined;
    sections.push({ label, text, isJson: formatted.isJson });
  }
  return { sections, truncated };
}

function RestoredContext({ body, recovery, filter }: { body: string; recovery: boolean; filter: string }) {
  const handoff = recovery ? null : handoffPreview(body);
  const records = recovery ? recoveryPreview(body) : null;
  const structured = handoff?.turns.length || (records && Object.values(records).some(rows => rows.length));
  const history = handoff?.history;
  const contains = (value: string) => Boolean(filter && value.toLowerCase().includes(filter));
  return <div className="space-y-5 leading-relaxed text-ink-2">
    <p>{t(recovery ? "chat-sessioninsights.inspector_recovery_hint" : "chat-sessioninsights.inspector_handoff_hint")}</p>
    {!structured ? <p className="whitespace-pre-wrap">{body}</p> : <>
      {history && <DisclosureSection header={t("chat-sessioninsights.inspector_history")} lazy
        key={String(contains(history))} defaultOpen={contains(history)} className="text-submeta text-ink-3">
        <ErrorDetailsText text={history} />
      </DisclosureSection>}
      {handoff?.turns.map(({ role, text, quotes }, i) => <section key={i} className="space-y-1.5">
        <h4 className="font-semibold text-ink">{t(`chat-sessioninsights.inspector_${role}`)}</h4>
        {text.trim() && <p className={cx("whitespace-pre-wrap", role === "user" && "border-l-2 border-accent pl-3")}>{text.trim()}</p>}
        {quotes.length > 0 && <DisclosureSection header={t("chat-sessioninsights.inspector_quote_details")} lazy
          key={String(quotes.some(contains))} defaultOpen={quotes.some(contains)} className="text-submeta text-ink-3">
          <ErrorDetailsText text={quotes.join("\n")} />
        </DisclosureSection>}
      </section>)}
      {records && (["pending", "rules", "decisions"] as const).map(key => records[key].length > 0 &&
        <section key={key} className="space-y-2">
          <h4 className="font-semibold text-ink">{t(`chat-sessioninsights.inspector_${key}`)}</h4>
          {records[key].map((value, i) =>
            <p key={i} className="whitespace-pre-wrap border-l-2 border-line pl-3">{value}</p>)}
        </section>)}
    </>}
  </div>;
}

function Reader({ segment: s, filter, onJumpToItem }: { segment: ContextSegment; filter: string; onJumpToItem?: (id: string) => void }) {
  const { text, truncated } = segmentPreview(s);
  const server = s.server;
  const parsedBlock = !server && !s.document && s.flag === "INJ" && text ? parseContextBlock(text) : null;
  const attrs = parsedBlock?.attrs ?? s.contextAttrs;
  const source = s.document ? [scopeLabel(s), (s.primaryRule || isMemoryIndex(s)) && s.document.label]
    : server ? [t(server.configured_only ? "chat-sessioninsights.inspector_configured" : "chat-sessioninsights.inspector_tools_and_mcp")]
    : s.flag === "estimated" ? [] : [t(`chat-sessioninsights.inspector_label_${s.flag}`)];
  const meta = [...source, attrs?.from && attrs.to && `${attrs.from} → ${attrs.to}`, attrs?.model, s.tokens > 0 && size(s.tokens)].filter(Boolean);

  const toolPayload = s.kind === "tool" ? formatToolSections(s) : null;
  const isMarkdownBody = !server && s.kind !== "tool" && s.kind !== "tools" && s.kind !== "runtime";
  const bodyText = parsedBlock ? parsedBlock.body : text;
  const rawMatch = Boolean(filter && text.toLowerCase().includes(filter) &&
    (!bodyText.toLowerCase().includes(filter) || (s.contextKind === "recovery" &&
      bodyText.split("\n").some(line => line.startsWith("[") && line.toLowerCase().includes(filter)))));
  const displayTruncated = toolPayload ? toolPayload.truncated : truncated;

  return <div className="mx-auto max-w-3xl space-y-3 text-label [overflow-wrap:anywhere]" data-inspector-payload>
    <div className="flex flex-wrap items-center gap-1.5 text-submeta text-ink-3">
      <span className="tabular-nums">{meta.join(" · ")}</span>
      {s.itemId && onJumpToItem && <button type="button" onClick={() => onJumpToItem(s.itemId!)}
        className="ml-auto min-h-8 rounded-lg px-2 text-submeta text-accent hover:bg-hover">{t("chat-sessioninsights.inspector_jump")}</button>}
    </div>
    <h3 className="text-lg font-semibold leading-snug text-ink">{segmentLabel(s)}</h3>
    {s.document?.description && <p className="text-label leading-relaxed text-ink-2">{s.document.description}</p>}
    {isMemoryIndex(s) && <p className="leading-relaxed text-ink-2">{t("chat-sessioninsights.inspector_memory_hint")}</p>}
    {server ? <>
      <p className="text-submeta text-ink-3">{server.configured_only ? t("chat-sessioninsights.inspector_configured_hint") : counts(s)}</p>
      {(["eager", "lazy"] as const).map(kind => {
        const names = server[`${kind}_tool_names`];
        if (!names?.length) return null;
        return <section key={kind} className="space-y-1.5">
          <h4 className="text-submeta font-medium text-ink-2">{t(`chat-sessioninsights.inspector_${kind}`)} · {names.length}</h4>
          <div className="flex flex-wrap gap-1.5">{names.map(name =>
            <code key={name} className="rounded-md bg-inset px-2 py-0.5 font-mono text-submeta text-ink-2">{name}</code>)}</div>
        </section>;
      })}
      {!server.configured_only && <p className="text-submeta text-ink-3">{t("chat-sessioninsights.inspector_trim")}</p>}
    </> : toolPayload ? <>
      {toolPayload.sections.length > 0 ? <div className="space-y-2.5">
        {toolPayload.sections.map((section, idx) => (
          <section key={idx} className="space-y-1">
            {section.label && <h4 className="text-submeta font-medium text-ink-3">{section.label}</h4>}
            <pre data-inspector-json={section.isJson ? "true" : undefined}
              className="overflow-x-auto overflow-y-auto whitespace-pre-wrap break-words rounded-lg border border-line bg-inset p-3 font-mono text-submeta leading-relaxed text-ink-2 [overflow-wrap:anywhere]">{section.text}</pre>
          </section>
        ))}
      </div> : <p className="text-ink-3">{t("chat-sessioninsights.inspector_payload_missing")}</p>}
      {displayTruncated && <p className="text-submeta text-ink-3">{t("chat-sessioninsights.inspector_truncated")}</p>}
    </> : <>
      {s.kind === "tools" && <p className="text-submeta text-ink-3">{t("chat-sessioninsights.inspector_tools_missing")}</p>}
      {bodyText ? (
        restored(s) ? <RestoredContext body={bodyText} recovery={s.contextKind === "recovery"} filter={filter} /> :
        isMarkdownBody ? (
          <div data-inspector-markdown className="rounded-lg border border-line bg-inset/40 px-3.5 py-3 text-ink-2">
            <MarkdownOnDemand text={bodyText} small compact readOnly />
          </div>
        ) : (
          <pre className="overflow-x-auto whitespace-pre-wrap break-words rounded-lg border border-line bg-inset p-3 font-mono text-submeta leading-relaxed text-ink-2 [overflow-wrap:anywhere]">{bodyText}</pre>
        )
      ) : (
        <p className="text-ink-3">{t(s.kind === "runtime" ? "chat-sessioninsights.inspector_runtime_missing" : "chat-sessioninsights.inspector_payload_missing")}</p>
      )}
      {displayTruncated && <p className="text-submeta text-ink-3">{t("chat-sessioninsights.inspector_truncated")}</p>}
    </>}
    {s.flag === "INJ" && text && <DisclosureSection data-inspector-raw lazy header={t("ui-disclosure.raw")} key={String(rawMatch)} defaultOpen={rawMatch}
      className="border-t border-line pt-2" headerClassName="flex min-h-8 items-center gap-2 rounded-lg text-submeta text-ink-2 hover:bg-hover">
      <ErrorDetailsText text={text} />
    </DisclosureSection>}
  </div>;
}

export function ContextInspector({ data, selected, title, current: currentTokens, model, insights, loading, compact, bar, onSelect, onBack, onJumpToItem }: {
  data: ReturnType<typeof buildContextInspector>;
  selected: InspectorBucketKey;
  title: string;
  current: number;
  model?: string;
  insights: SessionInsights;
  loading: boolean;
  compact: ReactNode;
  bar: (select: (key: InspectorBucketKey) => void) => ReactNode;
  onSelect: (key: InspectorBucketKey) => void;
  onBack: () => void;
  onJumpToItem?: (id: string) => void;
}) {
  const root = useRef<HTMLDivElement>(null);
  const tree = useRef<HTMLDivElement>(null);
  const heading = useId();
  useModalFocus(root);
  const [query, setQuery] = useState("");
  const [choice, setChoice] = useState<{ section: string; id: string }>();
  const [reading, setReading] = useState(false);
  const [collapsed, setCollapsed] = useState(() => new Set<string>([
    ...data.buckets.filter(b => history(b.key) && b.key !== selected).map(b => b.key),
    "send_order",
  ]));
  const [expanded, setExpanded] = useState(() => new Set<string>());
  const turns = useMemo(() => inspectorTurns(data.sendOrder), [data]);
  const filter = query.trim().toLowerCase();
  const matches = useMemo(() => (s: ContextSegment) => !filter || [segmentLabel(s), scopeLabel(s), s.label, s.document?.label, s.document?.description, injectionKindLabel(s.contextKind),
    s.server?.eager_tool_names?.join(" "), s.server?.lazy_tool_names?.join(" "), segmentPreview(s).text]
    .some(value => value?.toLowerCase().includes(filter)), [filter]);
  const sections = useMemo(() => {
    const bucketSections = data.buckets.map(b => {
      const top = history(b.key) ? data.top.filter(s => s.bucket === b.key && matches(s)) : [];
      const segments = b.segments.filter(matches);
      const rows = b.key === "conversation"
        ? data.sendOrder.filter(s => (s.bucket === "conversation" || s.bucket === "tool_outputs") && matches(s))
        : segments;
      const count = (b.key === "skills" || b.key === "tools_and_mcp") ? [...top, ...segments].filter(s => s.document || s.server).length : 0;
      const tok = b.unavailable ? "—" : formatTokens(b.tokens);
      return {
        key: b.key as string,
        bucketKey: b.key,
        isOrder: false,
        label: inspectorLabel(b.key),
        color: inspectorColor(b.key),
        meta: count > 0 ? `${count} · ${tok}` : tok,
        top,
        segments,
        rows: [...rows, ...top.filter(s => !rows.includes(s))],
      };
    });
    const orderRows = data.sendOrder.filter(matches);
    const orderSection = {
      key: "send_order",
      bucketKey: undefined as InspectorBucketKey | undefined,
      isOrder: true,
      label: t("chat-sessioninsights.inspector_view_order"),
      color: "var(--ink-3)",
      meta: t("chat-sessioninsights.inspector_order_count", { count: orderRows.length }),
      top: [] as ContextSegment[],
      segments: orderRows,
      rows: orderRows,
    };
    return [...bucketSections, orderSection];
  }, [data, matches]);
  const current = sections.find(s => s.key === selected);
  const chosenSection = choice ? sections.find(s => s.key === choice.section) : undefined;
  const chosen = chosenSection?.rows.find(s => s.id === choice?.id)
    ?? (filter && (chosenSection?.key === "conversation" || chosenSection?.key === "turns_and_outputs")
      ? turns.find(turn => turn.question?.id === choice?.id && turn.replies.some(matches))?.question : undefined);
  const activeSection = chosen ? chosenSection : current?.rows.length ? current
    : filter ? sections.find(s => !s.isOrder && s.rows.length) : undefined;
  const active = chosen ?? activeSection?.rows[0];
  const { context, tokens } = insights;
  const hit = tokens && formatHitRate(tokens.cacheHitRate);
  const unattributedTokens = unattributedContextTokens(data.breakdown, currentTokens);

  useEffect(() => {
    if (filter) {
      tree.current?.querySelector('[aria-pressed="true"]')?.scrollIntoView?.({ block: "nearest" });
      return;
    }
    if (choice) return;
    tree.current?.querySelector(`[data-inspector-group="${selected}"]`)?.scrollIntoView?.({ block: "start" });
  }, [selected, loading, filter, choice]);

  const select = (key: InspectorBucketKey) => {
    setQuery("");
    setChoice(undefined);
    setReading(false);
    setCollapsed(old => { const next = new Set(old); next.delete(key); return next; });
    onSelect(key);
    tree.current?.querySelector(`[data-inspector-group="${key}"]`)?.scrollIntoView?.({ block: "start" });
  };
  const row = (s: ContextSegment, sectionKey: string, orderIndex?: number, turnTokens?: number) => {
    const bucketKey = s.bucket ?? selected;
    const excerpt = segmentExcerpt(s);
    const question = turnTokens !== undefined;
    const label = question && excerpt?.trim() ? excerpt : segmentLabel(s);
    const showScope = s.bucket === "system_and_rules" && s.document && !s.primaryRule;
    const tokens = turnTokens ?? s.tokens;
    const pressed = active === s && sectionKey === activeSection?.key;
    return <button type="button" data-inspector-segment={s.kind} key={s.id} aria-pressed={pressed}
      onClick={() => { setChoice({ section: sectionKey, id: s.id }); onSelect(sectionKey === "conversation" ? "conversation" : bucketKey); setReading(true); }}
      className={cx("flex min-h-8 min-w-0 w-full items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-label",
        pressed ? "bg-hover-2 text-ink" : "text-ink-2 hover:bg-hover")}>
      {orderIndex !== undefined && (
        <span className="inline-flex shrink-0 items-center gap-1.5 text-submeta tabular-nums text-ink-3">
          <span aria-hidden className="size-2 rounded-full" style={{ backgroundColor: inspectorColor(bucketKey) }} />
          <span className="w-4 text-right">{orderIndex}</span>
        </span>
      )}
      <span className="min-w-0 flex-1 truncate">
        {showScope && <span className="text-ink-3">{scopeLabel(s)} · </span>}
        <span className="font-medium">{label}</span>
        {orderIndex !== undefined && s.primaryRule && s.label &&
          <span className="ml-2 text-submeta text-ink-3">{s.label}</span>}
        {!question && excerpt && <span className="ml-2 text-submeta text-ink-3">{excerpt}</span>}
      </span>
      {(tokens > 0 || question) && <span className="shrink-0 text-submeta tabular-nums text-ink-3"
        title={question ? t("chat-sessioninsights.inspector_turn_total", { tokens }) : undefined}>
        {question && !tokens && data.buckets.find(b => b.key === bucketKey)?.unavailable ? "—" : formatTokens(tokens)}
      </span>}
    </button>;
  };

  const toggleExpanded = (id: string) => {
    if (filter) return;
    setExpanded(old => {
      const next = new Set(old);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const turnRows = (key: string) => turns.map(({ question, replies, tokens }) => {
    const children = replies.filter(matches);
    if (!question) return children.map(s => row(s, key));
    if (!matches(question) && !children.length) return null;
    const open = filter ? children.length > 0 : expanded.has(question.id);
    return <div key={question.id} data-inspector-turn>
      <div className="flex items-center">
        {children.length > 0 ? <DisclosureHeader open={open}
          onToggle={() => toggleExpanded(question.id)}
          className="flex size-8 shrink-0 items-center justify-center rounded-lg text-ink-3 hover:bg-hover">
          <span className="sr-only">{t("chat-sessioninsights.inspector_replies")}</span>
        </DisclosureHeader> : <span className="w-8 shrink-0" />}
        {row(question, key, undefined, tokens)}
      </div>
      <DisclosureBody open={open} lazy className="ml-4 border-l border-line pl-2">
        {children.map(s => row(s, key))}
      </DisclosureBody>
    </div>;
  });

  return <div ref={root} role="dialog" tabIndex={-1} aria-labelledby={heading} data-context-inspector
    className="@container absolute inset-0 z-40 flex min-w-0 flex-col overflow-hidden bg-surface text-ink outline-none">
    <header className="space-y-2.5 border-b border-line px-4 py-3 @min-[44rem]:px-6">
      <div className="flex flex-wrap items-center gap-2">
        <button type="button" data-insights-back onClick={onBack} className="-ml-2 inline-flex min-h-8 items-center gap-1 rounded-lg px-2 text-label text-ink-2 hover:bg-hover">
          <Icon name="chevronLeft" size={15} />{t("chat-sessioninsights.inspector_back")}
        </button>
        <h2 id={heading} className="text-meta font-semibold">{t("chat-sessioninsights.inspector_title")}</h2>
        <span className="min-w-0 flex-1 truncate text-label text-ink-3">{title}</span>
        {model && <span className="max-w-40 truncate rounded-chip bg-inset px-2 py-0.5 text-submeta text-ink-2">{model}</span>}
        <input type="search" value={query} onChange={e => { setQuery(e.target.value); setReading(false); }}
          aria-label={t("chat-sessioninsights.inspector_search")} placeholder={t("chat-sessioninsights.inspector_search")}
          className="min-h-8 min-w-0 flex-auto rounded-lg border border-line bg-inset px-2.5 text-label @min-[56rem]:max-w-64" />
        {compact}
      </div>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2 text-submeta tabular-nums text-ink-3">
        <div className="min-w-32 flex-1 basis-full @min-[44rem]:basis-32">
          {bar(select)}
        </div>
        {context && (
          <span data-inspector-usage className={cx("font-medium", TIER_TEXT[contextTier(context)])}>
            {formatTokens(context.tokens)} / {formatTokens(context.window)} ({context.used}%)
          </span>
        )}
        {!context && currentTokens > 0 && <span>{t("context.current_tokens", { tokens: formatTokens(currentTokens) })}</span>}
        {hit && <span>{t("chat-sessioninsights.cache_hit_rate")} {hit}</span>}
        {tokens && <span>{t("chat-sessioninsights.tokens_section")} {formatTokens(tokens.total)}</span>}
      </div>
    </header>
    <div className="flex min-h-0 flex-1">
      <div ref={tree} data-inspector-tree className={cx("w-full overflow-y-auto overscroll-contain p-3 @min-[44rem]:block @min-[44rem]:w-[34%] @min-[44rem]:min-w-72 @min-[44rem]:max-w-sm @min-[44rem]:border-r @min-[44rem]:border-line", reading && "hidden")}>
        {loading && <p role="status" className="px-2 py-1 text-submeta text-ink-3">{t("chat-sessioninsights.inspector_loading")}</p>}
        {sections.map(b => {
          const unattributedRow = b.isOrder && !filter && unattributedTokens > 0 ? (
            <div
              data-inspector-unattributed-row
              title={t("chat-sessioninsights.breakdown_unattributed_hint")}
              className="mb-1.5 flex min-h-9 w-full items-center gap-2 rounded-lg px-2 text-left text-label text-ink-3"
            >
              <span aria-hidden className="size-3 shrink-0" />
              <span aria-hidden className="size-2 shrink-0 rounded-full bg-ink-3" />
              <span className="min-w-0 flex-1 truncate font-medium">{t("chat-sessioninsights.breakdown_unattributed")}</span>
              <span className="shrink-0 text-submeta font-normal tabular-nums text-ink-3">
                {formatTokens(unattributedTokens)}
              </span>
            </div>
          ) : null;
          if (filter && !b.rows.length) return unattributedRow;
          const configured = b.segments.filter(s => s.server?.configured_only);
          const grouped = b.bucketKey === "conversation" || b.bucketKey === "turns_and_outputs";
          const open = !collapsed.has(b.key) || (Boolean(filter) && !b.isOrder);
          return <Fragment key={b.key}>
            {unattributedRow}
            <section
              data-inspector-group={b.bucketKey}
              data-inspector-order-group={b.isOrder ? "" : undefined}
              className={cx("mb-1.5", b.isOrder && "mt-2 border-t border-line pt-2")}
            >
              <button type="button" aria-expanded={open} disabled={Boolean(filter) && !b.isOrder} onClick={() => {
                if (!open) {
                  if (b.bucketKey) select(b.bucketKey);
                  else setCollapsed(old => { const next = new Set(old); next.delete(b.key); return next; });
                } else {
                  setCollapsed(old => new Set(old).add(b.key));
                }
              }} className="flex min-h-9 w-full items-center gap-2 rounded-lg px-2 text-left text-label font-semibold hover:bg-hover">
                <Icon name="chevron" size={12} className={cx("shrink-0 text-ink-3", !open && "-rotate-90")} />
                <span className="size-2 shrink-0 rounded-full" style={{ backgroundColor: b.color }} />
                <span className="min-w-0 flex-1 truncate">{b.label}</span>
                <span className="shrink-0 text-submeta font-normal tabular-nums text-ink-3">{b.meta}</span>
              </button>
              {open && <div className="pl-3" data-inspector-order-list={b.isOrder ? "" : undefined}>
                {grouped ? turnRows(b.key) : b.segments.map(s => {
                  if (b.isOrder) return row(s, b.key, data.sendOrder.indexOf(s) + 1);
                  if (!s.server?.configured_only) return row(s, b.key);
                  if (s !== configured[0]) return null;
                  return <DisclosureSection key={filter || "configured"} defaultOpen={Boolean(filter)} lazy
                    header={<><span className="flex-1">{t("chat-sessioninsights.inspector_configured_group")}</span>
                      <span className="tabular-nums text-ink-3">{t("chat-sessioninsights.inspector_order_count", { count: configured.length })}</span></>}
                    headerClassName="flex min-h-8 w-full items-center gap-2 rounded-lg px-2.5 text-label text-ink-2 hover:bg-hover">
                    <p className="px-2.5 py-1 text-submeta leading-relaxed text-ink-3">{t("chat-sessioninsights.inspector_configured_hint")}</p>
                    {configured.map(service => row(service, b.key))}
                  </DisclosureSection>;
                })}
                {b.top.length > 0 && <DisclosureSection data-inspector-top lazy key={filter ? "found" : "top"} defaultOpen={Boolean(filter && b.top.some(s => !b.segments.includes(s)))}
                  header={t("chat-sessioninsights.inspector_top")}
                  headerClassName="flex min-h-8 w-full items-center gap-2 rounded-lg px-2.5 text-submeta text-ink-3 hover:bg-hover">
                  {b.top.map(s => row(s, b.key))}
                </DisclosureSection>}
                {!loading && !b.rows.length && <p className="px-2.5 pb-2 text-submeta text-ink-3">{t("chat-sessioninsights.inspector_empty")}</p>}
              </div>}
            </section>
          </Fragment>;
        })}
        {filter && !active && <p className="p-3 text-label text-ink-3">{t("chat-sessioninsights.inspector_no_results")}</p>}
        {data.limited && <p className="p-2 text-submeta text-ink-3">{t("chat-sessioninsights.inspector_limited")}</p>}
        <p className="p-2 text-submeta text-ink-3">{t("chat-sessioninsights.inspector_scope")}</p>
      </div>
      <div key={active?.id} data-inspector-reader className={cx("min-w-0 flex-1 overflow-y-auto overscroll-contain p-4 @min-[44rem]:block @min-[44rem]:p-6", !reading && "hidden")}>
        <button type="button" onClick={() => setReading(false)} className="mb-3 inline-flex min-h-8 items-center text-label text-accent @min-[44rem]:hidden">
          <Icon name="chevronLeft" size={14} />{t("chat-sessioninsights.breakdown_section")}
        </button>
        {active ? <Reader filter={filter} segment={active} onJumpToItem={onJumpToItem} />
          : <p className="text-label text-ink-3">{t(loading ? "chat-sessioninsights.inspector_loading" : filter ? "chat-sessioninsights.inspector_no_results" : "chat-sessioninsights.inspector_empty")}</p>}
      </div>
    </div>
  </div>;
}
