// Pure parser for Persona automated scheduling notices and parent-child/agent communication envelopes.
// Kept strictly outside first-screen chunks (loaded by lazy SentText and SourceMessage / AutomatedNoticeCard)
// so FIRST_SCREEN_BUDGET and IDLE_TIER_BUDGET stay flat.
//
// Only exact canonical Persona wire headers or known trailing framework appendices are recognized;
// ordinary user messages, freeform Markdown instructions, and fenced code snippets stay verbatim.

import { replaceContextBlocks } from "../../lib/compatibility";
import { safeWebURL } from "../../lib/format";
import { plainMarkdown } from "../../lib/plain-markdown";

export const PR_EVENT_HEADER = "[Persona PR Event — automated hub notification, not a user instruction]";
export const WAIT_UNTIL_HEADER = "[Persona wait_until — automated hub notification, not a user instruction]";
export const NODE_RECOVERY_PREFIX = "[Node recovery]";
export const RESOURCE_LANE_HEADER = "[Persona system notice for resource_lane. No reply or A2A report is required.]";
export const SENTINEL_RECOVERY_PREFIX = "[sentinel-recovery]";
export const TODO_CONTEXT_HANDOFF_HEADER = "[To-do context handoff · internal context]";

export const DEPLOY_SKIPPED_HEADS = [
  "Local deployment skipped the commit you were waiting for.",
  "本机部署跳过了你在等的提交。", // i18n-ignore: canonical hub wake sentence
  "待機していたコミットがローカルデプロイでスキップされました。", // i18n-ignore: canonical hub wake sentence
] as const;

export type NoticeTone = "danger" | "warning" | "success" | "info" | "neutral";

export type NoticeCategory =
  | "pr_event"
  | "wait_until"
  | "node_recovery"
  | "resource_lane"
  | "sentinel_recovery"
  | "supervision_rework"
  | "supervision_review_rework"
  | "inbox_discussion"
  | "inbox_event"
  | "handoff_wrapper";

export type PREventKind =
  | "ci_failure"
  | "pr_conflict"
  | "pr_review"
  | "pr_merged"
  | "pr_closed"
  | "pr_comment"
  | "pr_feedback_batch"
  | "pr_discussion_batch"
  | "pr_feedback_fallback"
  | "unknown";

export interface NoticeLink {
  kind: "pr" | "event" | "logs" | "external";
  url: string;
  label?: string;
}

export interface NoticeCheck {
  met: boolean;
  criterion: string;
  evidence?: string;
}

export interface NoticeFeedbackItem {
  source?: string;
  author?: string;
  url?: string;
  body: string;
}

export interface ParsedAutomatedNotice {
  category: NoticeCategory;
  tone: NoticeTone;
  /** PR event subtype when category === "pr_event". */
  prKind?: PREventKind;
  /** Short task title stripped of internal `(todo_...)` id when present. */
  taskTitle?: string;
  /** Short 7-8 char commit SHA when present. */
  shortSha?: string;
  /** PR review state (e.g. CHANGES_REQUESTED) when category === "pr_event" && prKind === "pr_review". */
  reviewState?: string;
  /** Reviewer / sender / machine / lane / A2A sender identifier when applicable. */
  actor?: string;
  /** External origin/source identifier (e.g. `github`, `lark`) when distinct from `actor`. */
  sourceOrigin?: string;
  /** Rework / recovery round counters when present. */
  round?: number;
  maxRounds?: number;
  /** Blocking and total findings count for review rework. */
  blockingCount?: number;
  findingsCount?: number;
  /** Wait outcome ("hit" | "timeout" | "failed" | "cancelled" | "deploy_skipped"). */
  waitOutcome?: "hit" | "timeout" | "failed" | "cancelled" | "deploy_skipped";
  /** Wait target / reason. */
  waitTarget?: string;
  /** Resource lane subtype ("wake" | "ended") and reason. */
  laneKind?: "wake" | "ended";
  laneName?: string;
  laneUntil?: string;
  laneEndKind?: string;
  laneEndReason?: string;
  /** Node recovery details. */
  recoveryRole?: "host" | "target";
  recoveryRebooted?: boolean;
  recoveryOutageMin?: number;
  recoveryStep?: string;
  /** Failing CI check names when parsed from ci_failure. */
  failingChecks?: string[];
  failingCheckCount?: number;
  /** Acceptance criteria checklist (✅/❌) for supervision rework. */
  checks?: NoticeCheck[];
  /** Extracted external feedback/review/comment items (already unwrapped from XML). */
  feedbackItems?: NoticeFeedbackItem[];
  /** Human-readable primary message body (Markdown-safe, protocol boilerplate removed). */
  body?: string;
  /** Additional non-boilerplate note (e.g. inbox preview, wait failure detail). */
  detail?: string;
  /** Extracted safe http(s) links. */
  links: NoticeLink[];
  /** Wrapper subtype when category === "handoff_wrapper". */
  wrapperKind?: "peer_message" | "peer_relay" | "dispatch_task" | "a2a_message" | "todo_context_handoff" | "todo_handoff" | "task_successor" | "task_continuation" | "task_appendix";
  /** Metadata key-values for structured wrappers (e.g. handoff stage/summary). */
  wrapperStage?: string;
  wrapperSummary?: string;
  wrapperDeliverables?: string[];
  wrapperRisks?: string[];
  /** Whether raw prompt has hidden boilerplate/protocol lines worth inspecting. */
  hasHiddenPrompt: boolean;
  /** The untouched original text for copy & raw prompt inspection. */
  raw: string;
}

const UNTRUSTED_BLOCK_RE = /<untrusted_external_content([^>]*)>([\s\S]*?)<\/untrusted_external_content>/gi;
const ATTR_RE = /([a-z_]+)="([^"]*)"/gi;
const SAFE_HTTP_RE = /^https?:\/\/[^\s<>"]+$/i;

function safeHttp(raw: string | undefined): string | undefined {
  const trimmed = raw?.trim();
  if (!trimmed || !SAFE_HTTP_RE.test(trimmed)) return undefined;
  return safeWebURL(trimmed) ?? undefined;
}

/** Formats a GitHub/GitLab PR URL compactly as `owner/repo#123` or `PR #123`, falling back to host/tail. */
export function compactPrLabel(url: string): string {
  try {
    const u = new URL(url);
    const pr = /^\/([^/]+)\/([^/]+)\/(?:pull|pulls|merge_requests)\/(\d+)(?:\/.*)?$/i.exec(u.pathname);
    if (pr) return `${pr[1]}/${pr[2]}#${pr[3]}`;
    const issue = /^\/([^/]+)\/([^/]+)\/issues\/(\d+)(?:\/.*)?$/i.exec(u.pathname);
    if (issue) return `${issue[1]}/${issue[2]}#${issue[3]}`;
    const host = u.host.replace(/^www\./, "");
    const parts = u.pathname.split("/").filter(Boolean);
    const tail = parts.at(-1);
    return tail ? `${host}/…/${tail.slice(0, 24)}` : host;
  } catch {
    return url;
  }
}

function isActionLogUrl(url: string): boolean {
  try {
    const u = new URL(url);
    return /\/(?:actions\/runs|runs|checks|job|pipelines|builds)\b/i.test(u.pathname);
  } catch {
    return false;
  }
}

function parseAttrs(raw: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const m of raw.matchAll(ATTR_RE)) {
    out[m[1]!.toLowerCase()] = m[2]!;
  }
  return out;
}

function stripLeadingPersonaContexts(raw: string): { body: string; stripped: boolean } {
  const trimmed = raw.trimStart();
  if (!trimmed.startsWith("<persona-context")) return { body: trimmed, stripped: false };
  let rest = trimmed;
  let stripped = false;
  while (rest.startsWith("<persona-context")) {
    const close = rest.indexOf("</persona-context>");
    if (close < 0) break;
    rest = rest.slice(close + "</persona-context>".length).trimStart();
    stripped = true;
  }
  return { body: rest, stripped };
}

function shortCommit(sha: string | undefined): string | undefined {
  const s = sha?.trim();
  if (!s) return undefined;
  return /^[0-9a-f]{7,64}$/i.test(s) ? s.slice(0, 7) : undefined;
}

function stripInternalTodoId(raw: string): string {
  return raw.replace(/\s*[（(]todo_[A-Za-z0-9_-]+[）)]\s*$/u, "").trim();
}

function parseUntrustedBlocks(text: string): { items: NoticeFeedbackItem[]; rest: string } {
  const items: NoticeFeedbackItem[] = [];
  const rest = text.replace(UNTRUSTED_BLOCK_RE, (_match, rawAttrs: string, inner: string) => {
    const attrs = parseAttrs(rawAttrs);
    const trimmed = inner.trim();
    if (!trimmed || trimmed === "(no inline body; inspect the PR thread directly)") {
      items.push({ source: attrs.source, author: attrs.author, body: "" });
      return "";
    }
    const lines = trimmed.split(/\r?\n/);
    let url: string | undefined;
    let bodyLines = lines;
    const firstUrl = safeHttp(lines[0]);
    if (firstUrl && lines.length > 1) {
      url = firstUrl;
      bodyLines = lines.slice(1);
    } else if (firstUrl && lines.length === 1) {
      url = firstUrl;
      bodyLines = [];
    }
    const body = bodyLines.join("\n").replace(/&lt;(\/untrusted_external_content)/gi, "<$1").trim();
    items.push({ source: attrs.source, author: attrs.author, url, body });
    return "";
  });
  return { items, rest: rest.trim() };
}

const KNOWN_PR_KINDS: ReadonlySet<string> = new Set([
  "ci_failure", "pr_conflict", "pr_review", "pr_merged", "pr_closed",
  "pr_comment", "pr_feedback_batch", "pr_discussion_batch", "pr_feedback_fallback",
]);

function prTone(kind: PREventKind, reviewState?: string): NoticeTone {
  switch (kind) {
    case "ci_failure":
    case "pr_conflict":
      return "danger";
    case "pr_review":
      return reviewState?.toUpperCase() === "APPROVED" ? "success" : "warning";
    case "pr_merged":
      return "success";
    case "pr_closed":
      return "neutral";
    case "pr_comment":
    case "pr_feedback_batch":
    case "pr_discussion_batch":
    case "pr_feedback_fallback":
      return "info";
    default:
      return "info";
  }
}

function parsePREvent(trimmed: string, raw: string): ParsedAutomatedNotice {
  const afterHeader = trimmed.slice(PR_EVENT_HEADER.length).replace(/^\r?\n/, "");
  // Isolate `<untrusted_external_content>...</untrusted_external_content>` blocks first so
  // trusted-protocol boilerplate removal (`Details:`, `External ... (untrusted):`, and trailing
  // `Safety & boundary rules:`) can never truncate or delete lines inside reviewer/CI text.
  const { items: rawItems, rest: trustedSection } = parseUntrustedBlocks(afterHeader);
  const safetyIdx = trustedSection.search(/(?:^|\r?\n)Safety & boundary rules:/);
  const mainTrusted = safetyIdx >= 0 ? trustedSection.slice(0, safetyIdx) : trustedSection;
  const lines = mainTrusted.split(/\r?\n/);

  let taskTitle: string | undefined;
  let prKind: PREventKind = "unknown";
  let prUrl: string | undefined;
  let headSha: string | undefined;
  let eventUrl: string | undefined;
  let reviewState: string | undefined;
  let reviewer: string | undefined;
  let routingFallback: string | undefined;

  const restLines: string[] = [];
  let inHeaders = true;
  for (const line of lines) {
    if (inHeaders) {
      if (line.startsWith("Task: ")) {
        taskTitle = stripInternalTodoId(line.slice(6));
        continue;
      }
      if (line.startsWith("Event: ")) {
        const k = line.slice(7).trim();
        prKind = KNOWN_PR_KINDS.has(k) ? (k as PREventKind) : "unknown";
        continue;
      }
      if (line.startsWith("PR: ")) {
        prUrl = safeHttp(line.slice(4));
        continue;
      }
      if (line.startsWith("Head SHA: ")) {
        headSha = shortCommit(line.slice(10));
        continue;
      }
      if (line.startsWith("Event URL: ")) {
        eventUrl = safeHttp(line.slice(11));
        continue;
      }
      if (line.startsWith("Review state: ")) {
        reviewState = line.slice(14).trim();
        continue;
      }
      if (line.startsWith("Reviewer: ")) {
        reviewer = line.slice(10).trim();
        continue;
      }
      if (line.startsWith("Direct Agent routing unavailable (")) {
        routingFallback = line.trim();
        continue;
      }
      if (line.startsWith("Details: ")) {
        // Boilerplate instructions for the model are hidden in the raw prompt disclosure.
        continue;
      }
      if (line.trim() === "") {
        inHeaders = false;
        continue;
      }
      inHeaders = false;
    }
    const trimmedLine = line.trim();
    if (!trimmedLine) continue;
    if (trimmedLine.startsWith("Details: ")) continue;
    if (/^External (?:CI output|PR review content|PR feedback) \(untrusted\):$/i.test(trimmedLine)) continue;
    if (/^PR feedback \(\d+ comments and reviews\):$/i.test(trimmedLine)) continue;
    if (/^Review notes in this batch refer to commit [0-9a-f]+\.?$/i.test(trimmedLine)) continue;
    if (/^The PR is still open at the same commit after six hours\./i.test(trimmedLine)) continue;
    restLines.push(trimmedLine);
  }

  const links: NoticeLink[] = [];
  if (prUrl) links.push({ kind: "pr", url: prUrl, label: compactPrLabel(prUrl) });
  if (eventUrl && eventUrl !== prUrl) {
    links.push({ kind: isActionLogUrl(eventUrl) ? "logs" : "event", url: eventUrl });
  }

  let failingChecks: string[] | undefined;
  let failingCheckCount: number | undefined;
  let detail: string | undefined;
  const feedbackItems: NoticeFeedbackItem[] = [];

  if (prKind === "ci_failure") {
    const ciText = rawItems.map((it) => it.body).filter(Boolean).join("\n");
    if (ciText) {
      const ciLines = ciText.split(/\r?\n/).map((l) => l.trim()).filter(Boolean);
      const extraLines: string[] = [];
      for (const l of ciLines) {
        const multi = /^Failing checks \((\d+)\):\s*(.+)$/i.exec(l);
        if (multi) {
          failingCheckCount = Number.parseInt(multi[1]!, 10);
          failingChecks = multi[2]!.split(/,\s*/).map((s) => s.trim()).filter(Boolean);
          continue;
        }
        const single = /^Failing check:\s*(.+)$/i.exec(l);
        if (single) {
          failingCheckCount = 1;
          failingChecks = [single[1]!.trim()];
          continue;
        }
        extraLines.push(l);
      }
      if (extraLines.length > 0) detail = extraLines.join("\n");
    }
  } else {
    for (const item of rawItems) {
      if (item.body || item.url || item.author) feedbackItems.push(item);
    }
    if (!reviewer && feedbackItems.length === 1 && feedbackItems[0]!.author) {
      reviewer = feedbackItems[0]!.author;
    }
  }

  const body = [routingFallback, ...restLines].filter(Boolean).join("\n") || undefined;

  return {
    category: "pr_event",
    tone: prTone(prKind, reviewState),
    prKind,
    taskTitle,
    shortSha: headSha,
    reviewState,
    actor: reviewer,
    failingChecks,
    failingCheckCount: failingCheckCount ?? failingChecks?.length,
    feedbackItems: feedbackItems.length > 0 ? feedbackItems : undefined,
    body,
    detail,
    links,
    hasHiddenPrompt: true,
    raw,
  };
}

const WAIT_LINE_RE = /^The wait on (.+?) ended \((hit|timeout|failed|cancelled)\)\.\s*(.*)$/i;

function parseWaitUntil(trimmed: string, raw: string): ParsedAutomatedNotice {
  const afterHeader = trimmed.slice(WAIT_UNTIL_HEADER.length).replace(/^\r?\n/, "");
  const lines = afterHeader.split(/\r?\n/).map((l) => l.trim()).filter(Boolean);
  const first = lines[0] ?? "";
  const m = WAIT_LINE_RE.exec(first);
  let waitTarget: string | undefined;
  let waitOutcome: ParsedAutomatedNotice["waitOutcome"] = "hit";
  let detail: string | undefined;

  if (m) {
    waitTarget = m[1]!.trim();
    waitOutcome = m[2]!.toLowerCase() as NonNullable<ParsedAutomatedNotice["waitOutcome"]>;
    const rawDetail = m[3]!.trim();
    // Strip standard English boilerplate details; keep custom failure reason after ": ".
    if (waitOutcome === "failed") {
      const colon = rawDetail.indexOf(":");
      if (colon >= 0) detail = rawDetail.slice(colon + 1).trim() || undefined;
    }
  } else {
    detail = lines.filter((l) => !l.startsWith("Continue the task from its current state")).join("\n") || undefined;
  }

  const links: NoticeLink[] = [];
  const targetUrl = safeHttp(waitTarget);
  if (targetUrl) {
    links.push({ kind: /\/(?:pull|pulls|merge_requests)\/\d+/i.test(targetUrl) ? "pr" : "external", url: targetUrl, label: compactPrLabel(targetUrl) });
    waitTarget = compactPrLabel(targetUrl);
  }

  const tone: NoticeTone =
    waitOutcome === "hit" ? "success"
      : waitOutcome === "failed" ? "danger"
      : waitOutcome === "timeout" ? "warning"
      : "neutral";

  return {
    category: "wait_until",
    tone,
    waitOutcome,
    waitTarget,
    detail,
    links,
    hasHiddenPrompt: true,
    raw,
  };
}

function parseDeploySkipped(trimmed: string, raw: string): ParsedAutomatedNotice | null {
  const head = DEPLOY_SKIPPED_HEADS.find((h) => trimmed.startsWith(h));
  if (!head) return null;
  const parts = trimmed.split(/\r?\n\r?\n/);
  const detail = parts.slice(1).join("\n\n").trim() || undefined;
  return {
    category: "wait_until",
    tone: "warning",
    waitOutcome: "deploy_skipped",
    detail,
    links: [],
    hasHiddenPrompt: true,
    raw,
  };
}

const NODE_RECOVERY_RE = /^\[Node recovery\]\s+(Host|Target)\s+node\s+(\S+)\s+(rebooted and reconnected|reconnected)(?:\s+after\s+(\d+)m\s+offline)?\.\s*Your\s+(.+?)\s+(?:and any background commands|may have been interrupted)/i;

function parseNodeRecovery(trimmed: string, raw: string): ParsedAutomatedNotice {
  const m = NODE_RECOVERY_RE.exec(trimmed);
  if (m) {
    const recoveryRole = m[1]!.toLowerCase() as "host" | "target";
    const actor = m[2]!;
    const recoveryRebooted = m[3]!.toLowerCase().includes("rebooted");
    const recoveryOutageMin = m[4] ? Number.parseInt(m[4], 10) : undefined;
    const recoveryStep = m[5]!.trim();
    return {
      category: "node_recovery",
      tone: recoveryRebooted ? "warning" : "info",
      actor,
      recoveryRole,
      recoveryRebooted,
      recoveryOutageMin,
      recoveryStep,
      links: [],
      hasHiddenPrompt: true,
      raw,
    };
  }
  const rest = trimmed.slice(NODE_RECOVERY_PREFIX.length).trim();
  return {
    category: "node_recovery",
    tone: "info",
    detail: rest || undefined,
    links: [],
    hasHiddenPrompt: true,
    raw,
  };
}

const LANE_WAKE_RE = /^A slot on lane "([^"]+)" is reserved until ([^.]+)\./;
const LANE_END_RE = /^Lease "([^"]+)" on lane "([^"]+)" ended \(([^,)]+)(?:,\s*([^)]+))?\)\./;

function parseResourceLane(trimmed: string, raw: string): ParsedAutomatedNotice {
  const afterHeader = trimmed.slice(RESOURCE_LANE_HEADER.length).trim();
  const wake = LANE_WAKE_RE.exec(afterHeader);
  if (wake) {
    return {
      category: "resource_lane",
      tone: "success",
      laneKind: "wake",
      laneName: wake[1],
      laneUntil: wake[2],
      links: [],
      hasHiddenPrompt: true,
      raw,
    };
  }
  const ended = LANE_END_RE.exec(afterHeader);
  if (ended) {
    return {
      category: "resource_lane",
      tone: "warning",
      laneKind: "ended",
      laneName: ended[2],
      laneEndKind: ended[3],
      laneEndReason: ended[4]?.trim() || undefined,
      links: [],
      hasHiddenPrompt: true,
      raw,
    };
  }
  return {
    category: "resource_lane",
    tone: "info",
    detail: afterHeader || undefined,
    links: [],
    hasHiddenPrompt: true,
    raw,
  };
}

const SENTINEL_ATTEMPT_RE = /automatic resume attempt (\d+) of (\d+)/i;

function parseSentinelRecovery(trimmed: string, raw: string): ParsedAutomatedNotice {
  const m = SENTINEL_ATTEMPT_RE.exec(trimmed);
  return {
    category: "sentinel_recovery",
    tone: "warning",
    round: m ? Number.parseInt(m[1]!, 10) : undefined,
    maxRounds: m ? Number.parseInt(m[2]!, 10) : undefined,
    links: [],
    hasHiddenPrompt: true,
    raw,
  };
}

// Supervision rework templates:
// - Current:  （督办：验收未过，返工第 1/10 轮）
// - Legacy:   （督办：验收没通过，第 1 轮返工，最多 2 轮）
// - Short:    （督办：返工）
// - English:  (Supervision: acceptance failed, rework round 1/10)
const SUPERVISE_REWORK_HEAD_RE = /^(?:（督办：(验收未过，返工第\s*(\d+)\s*\/\s*(\d+)\s*轮|验收没通过，第\s*(\d+)\s*轮返工，最多\s*(\d+)\s*轮|返工)）|\(Supervision:\s*acceptance failed,\s*rework round\s*(\d+)\s*\/\s*(\d+)\))/u; // i18n-ignore: canonical server rework header
const SUPERVISE_REWORK_FOOTER_RE = /(?:^|\n)先写依据：单点遗漏直接修，设计问题查同类再改，超范围报主管。[^\n]*$/u; // i18n-ignore: canonical server rework footer

function parseSupervisionRework(trimmed: string, raw: string): ParsedAutomatedNotice | null {
  const m = SUPERVISE_REWORK_HEAD_RE.exec(trimmed);
  if (!m) return null;
  const roundStr = m[2] ?? m[4] ?? m[6];
  const maxStr = m[3] ?? m[5] ?? m[7];
  const round = roundStr ? Number.parseInt(roundStr, 10) : undefined;
  const maxRounds = maxStr ? Number.parseInt(maxStr, 10) : undefined;

  let rest = trimmed.slice(m[0].length).replace(/^\r?\n/, "");
  const hadFooter = SUPERVISE_REWORK_FOOTER_RE.test(rest);
  if (hadFooter) rest = rest.replace(SUPERVISE_REWORK_FOOTER_RE, "").trimEnd();

  const checks: NoticeCheck[] = [];
  const noteLines: string[] = [];
  let section: "none" | "checks" | "note" = "none";

  for (const line of rest.split(/\r?\n/)) {
    const tLine = line.trim();
    if (section !== "note" && (tLine === "逐条验收：" || tLine === "逐条验收:")) { // i18n-ignore: canonical server rework section
      section = "checks";
      continue;
    }
    if (tLine === "要求：" || tLine === "要求:" || tLine === "要你做的：" || tLine === "要你做的:") { // i18n-ignore: canonical server rework section
      section = "note";
      continue;
    }
    if (section === "checks") {
      const ck = /^-\s*(✅|❌)\s*(.+)$/u.exec(tLine);
      if (ck) {
        const met = ck[1] === "✅";
        const content = ck[2]!.trim();
        const sepIdx = content.indexOf("："); // i18n-ignore: canonical server rework separator
        const criterion = sepIdx > 0 ? content.slice(0, sepIdx).trim() : content;
        const evidence = sepIdx > 0 ? content.slice(sepIdx + 1).trim() : undefined;
        checks.push({ met, criterion, evidence: evidence || undefined });
        continue;
      }
      if (!tLine) continue;
      section = "note";
    }
    noteLines.push(line);
  }

  const body = noteLines.join("\n").trim() || undefined;
  return {
    category: "supervision_rework",
    tone: "warning",
    round,
    maxRounds,
    checks: checks.length > 0 ? checks : undefined,
    body,
    links: [],
    hasHiddenPrompt: true,
    raw,
  };
}

// Independent review rework template (supervise_review_rework.md):
// （督办：独立评审没通过，第 1 轮返工，最多 2 轮）
const SUPERVISE_REVIEW_HEAD_RE = /^（督办：独立评审没通过，第\s*(\d+)\s*轮返工，最多\s*(\d+)\s*轮）/u; // i18n-ignore: canonical server review rework header
const REVIEW_COUNTS_RE = /它提出了\s*(\d+)\s*条阻断问题(?:（共\s*(\d+)\s*条发现）)?/u; // i18n-ignore: canonical server review rework intro

function parseSupervisionReviewRework(trimmed: string, raw: string): ParsedAutomatedNotice | null {
  const m = SUPERVISE_REVIEW_HEAD_RE.exec(trimmed);
  if (!m) return null;
  const round = Number.parseInt(m[1]!, 10);
  const maxRounds = Number.parseInt(m[2]!, 10);
  const rest = trimmed.slice(m[0].length).replace(/^\r?\n/, "");
  const lines = rest.split(/\r?\n/);

  let blockingCount: number | undefined;
  let findingsCount: number | undefined;
  let bodyStart = 0;

  for (let i = 0; i < lines.length; i++) {
    const l = lines[i]!.trim();
    if (l.startsWith("一个独立评审员只看了")) { // i18n-ignore: canonical server review rework boilerplate
      const cm = REVIEW_COUNTS_RE.exec(l);
      if (cm) {
        blockingCount = Number.parseInt(cm[1]!, 10);
        findingsCount = cm[2] ? Number.parseInt(cm[2], 10) : blockingCount;
      }
      bodyStart = i + 1;
      continue;
    }
    if (l.startsWith("逐条核对当前代码：")) { // i18n-ignore: canonical server review rework boilerplate
      bodyStart = i + 1;
      continue;
    }
    if (!l && i === bodyStart) {
      bodyStart = i + 1;
      continue;
    }
    break;
  }

  const body = lines.slice(bodyStart).join("\n").trim() || undefined;
  return {
    category: "supervision_review_rework",
    tone: "danger",
    round,
    maxRounds,
    blockingCount,
    findingsCount,
    body,
    links: [],
    hasHiddenPrompt: true,
    raw,
  };
}

// GitHub discussion inbox_to_agent.md:
// (<persona_inbox_event>...</persona_inbox_event>\n)?（Persona 转来，不是用户的消息）这个任务的 GitHub 讨论 <URL> 有新的评论或评审...
const INBOX_DISCUSSION_RE = /^(?:<persona_inbox_event>[\s\S]*?<\/persona_inbox_event>\r?\n)?（Persona 转来，不是用户的消息）这个任务的 GitHub 讨论 (https?:\/\/\S+) 有新的评论或评审(?:，最新一条是 ([^，。（]+?) 发的)?(?:（共 (\d+) 条新的）)?(?:，开头是：「([\s\S]*?)」)?。/u; // i18n-ignore: canonical server inbox_to_agent template

function parseInboxDiscussion(trimmed: string, raw: string): ParsedAutomatedNotice | null {
  const m = INBOX_DISCUSSION_RE.exec(trimmed);
  if (!m) return null;
  const url = safeHttp(m[1]);
  const actor = m[2]?.trim() || undefined;
  const count = m[3] ? Number.parseInt(m[3], 10) : 1;
  const preview = m[4]?.trim() || undefined;
  const links: NoticeLink[] = url ? [{ kind: /\/pull\/\d+/i.test(url) ? "pr" : "external", url, label: compactPrLabel(url) }] : [];
  return {
    category: "inbox_discussion",
    tone: "info",
    actor,
    findingsCount: count,
    detail: preview,
    links,
    hasHiddenPrompt: true,
    raw,
  };
}

const INBOX_PROCESSING_TURN_RE = /\n\n\[Persona Inbox processing turn: include processing_turn: "[^"]*"[^\]]*\]\s*$/;
const INBOX_UNTRUSTED_RE = /^<persona-untrusted-inbox-event>\r?\n([\s\S]*?)\r?\n<\/persona-untrusted-inbox-event>(?:\r?\n([\s\S]*))?$/;

function parseInboxEvent(trimmed: string, raw: string): ParsedAutomatedNotice | null {
  const cleaned = trimmed.replace(INBOX_PROCESSING_TURN_RE, "").trim();
  const m = INBOX_UNTRUSTED_RE.exec(cleaned);
  if (!m) return null;
  const inner = m[1]!.trim();
  const trailingRaw = m[2]?.trim();
  // Drop the canonical trailing `[Untrusted external content notice]` boilerplate from ForwardEnvelopeEnd.
  const trailing = trailingRaw && !trailingRaw.startsWith("[Untrusted external content notice]") ? trailingRaw : undefined;
  const meta: Record<string, string> = {};
  const bodyLines: string[] = [];
  let inMeta = true;
  for (const line of inner.split(/\r?\n/)) {
    if (inMeta) {
      const kv = /^([a-z_]+):\s*(.*)$/.exec(line);
      if (kv) {
        meta[kv[1]!] = kv[2]!.trim();
        continue;
      }
      const trimmedLine = line.trim();
      if (!trimmedLine || trimmedLine === "---") {
        // Consume the blank line or canonical `---` delimiter (forward_envelope.go:35) so Markdown doesn't draw a leading <hr>.
        inMeta = false;
        continue;
      }
      inMeta = false;
    }
    bodyLines.push(line);
  }
  const url = safeHttp(meta.url || meta.canonical_url);
  const links: NoticeLink[] = url ? [{ kind: /\/(?:pull|pulls|merge_requests)\/\d+/i.test(url) ? "pr" : "external", url, label: compactPrLabel(url) }] : [];
  const rawBody = bodyLines.join("\n").replace(/<\\\/persona-untrusted-inbox-event>/gi, "</persona-untrusted-inbox-event>").trim();
  const body = rawBody || trailing || undefined;
  const rawAuthor = meta.author && meta.author.toLowerCase() !== "unknown" ? meta.author : undefined;
  const actor = rawAuthor || meta.sender || meta.from || undefined;
  const sourceOrigin = meta.source || undefined;
  return {
    category: "inbox_event",
    tone: "info",
    actor: actor || sourceOrigin,
    sourceOrigin: actor && sourceOrigin && sourceOrigin !== actor ? sourceOrigin : undefined,
    taskTitle: meta.title || meta.subject || undefined,
    body,
    links,
    hasHiddenPrompt: true,
    raw,
  };
}

// Parent-child / inter-agent communication wrappers & trailing framework appendices:
const PEER_MESSAGE_PREFIXES = [
  /^（这条消息是用户本人通过 Persona 发来的，[^\n]+）\r?\n\r?\n/u, // i18n-ignore: canonical peer_message template
  /^\(The user sent this message personally through Persona\.[^\n]+\)\r?\n\r?\n/,
  /^（このメッセージは、ユーザー本人がPersonaを通じて送ったものです。[^\n]+）\r?\n\r?\n/u, // i18n-ignore: canonical peer_message template
];

const PEER_RELAY_PREFIXES = [
  /^（这条消息不是用户本人写的：(?:它是 Persona 里的另一个会话「([^」]+)」写的|它是 Persona 或 Persona 里的某个 Agent 写的)[^\n]+）\r?\n\r?\n/u, // i18n-ignore: canonical peer_relay template
  /^\(The user did not write this message\. (?:Another conversation in Persona, “([^”]+)”, wrote it|Persona or one of its Agents wrote it)[^\n]+\)\r?\n\r?\n/u,
  /^（このメッセージはユーザー本人が書いたものではありません。(?:Persona内の別の会話「([^」]+)」が書き|PersonaまたはPersonaのエージェントが書き)[^\n]+）\r?\n\r?\n/u, // i18n-ignore: canonical peer_relay template
];

const DISPATCH_TASK_RE = /^\(Persona: this task was handed to you by another coding agent(?:, "([^"]+)")?(?: on the computer ([^,]+))?, not typed by the user\.[^\n]+\)\r?\n\r?\n/;

const A2A_MESSAGE_RES = [
  /^(?:\[紧急\] [^\n]+\r?\n)?Persona A2A 任务 (\S+) 来自 (.+?)，状态为 (\S+)。\r?\n这是会话间的消息。[\s\S]*?\r?\n\r?\n/u, // i18n-ignore: canonical a2a_message template
  /^(?:\[緊急\] [^\n]+\r?\n)?(.+?) からの Persona A2A タスク (\S+)。現在の状態は (\S+) です。\r?\nこれはセッション間のメッセージです。[\s\S]*?\r?\n\r?\n/u, // i18n-ignore: canonical a2a_message template
  /^(?:\[URGENT\] [^\n]+\r?\n)?Persona A2A task (\S+) from (.+?) is (\S+)\.\r?\nThis is inter-agent content\.[\s\S]*?\r?\n\r?\n/,
];

const TASK_SUCCESSOR_RE = /^\(Persona: this task was worked on by an earlier coding agent(?:, "([^"]+)")?, which has stopped and takes no messages any more[\s\S]*?\)\r?\n\r?\n/;
const TASK_CONTINUATION_RE = /^Continue the existing to-do (\S+)\. Its earlier Agents have been released; keep the original brief, decisions and history on this same to-do, rather than opening another one for follow-up work\.\r?\n(?:This continuation is read-only\.|This continuation is writable\.[^\n]+)\r?\n*/;

const TODO_HANDOFF_TAG_RE = /\r?\n\r?\n<todo-handoff>\r?\n([\s\S]*?)\r?\n<\/todo-handoff>\s*$/;
const TODO_CONTEXT_HANDOFF_END = "== End of to-do context handoff; the task prompt follows ==";

// Trailing framework appendices appended by Persona at the very end of a task prompt (outside fenced code blocks).
// Each pattern is anchored to the end of the text (`\s*$`) so we peel only genuine trailing appendices in a loop
// and never alter quoted or fenced example content earlier in the message.
const TRAILING_APPENDICES: readonly RegExp[] = [
  // workspace_repositories.md
  /\r?\n\r?\n(?:执行 Git 操作时，请使用目标仓库的 absolute_path。|For Git operations, use the absolute_path of the repository you intend to change\.|Git 操作には対象リポジトリの absolute_path を使用してください。)\r?\n<workspace_repositories>[\s\S]*?<\/workspace_repositories>\s*$/u, // i18n-ignore: canonical workspace_repositories template
  // task_files.md (full zh/en/ja)
  /\r?\n\r?\n临时文件和草稿请放在仓库工作区外，例如操作系统的临时目录。\r?\n\r?\n（Persona：任务的结果是要交给用户的文件时[\s\S]*?传不过去。）\s*$/u, // i18n-ignore: canonical task_files template
  /\r?\n\r?\nKeep temporary files and drafts outside repository checkouts, for example in the OS temporary directory\.\r?\n\r?\n\(Persona: when the task's result is a file to hand to the user[\s\S]*?cannot be delivered\.\)\s*$/,
  /\r?\n\r?\n一時ファイルや下書きは、OS の一時ディレクトリなど、リポジトリの外に保存してください。\r?\n\r?\n（Persona：タスクの成果物がレポート[\s\S]*?配送されません。）\s*$/u, // i18n-ignore: canonical task_files template
  // task_files.md (slim zh/en/ja)
  /\r?\n\r?\n(?:如需交付文件，请在最终回复中为每个文件单独写一行 `file: <绝对路径>`。|For each deliverable file, give its own `file: <absolute path>` line in your final reply\.|納品ファイルは最終返信の独立した行に `file: <絶対パス>` の形式で記載してください。)\s*$/u, // i18n-ignore: canonical slim task_files template
  // task_handoff.md (full)
  /\r?\n\r?\nPersona task handoffs: [\s\S]*$/u,
  // task_handoff_slim.md / shared tool_permission
  /\r?\n\r?\nSupervisor approval ≠ user consent\.\r?\n(?:Keep hub credentials private\.|请用简体中文回复。|Reply in [^\n]+\.|日本語で回答してください。)[\s\S]*$/u, // i18n-ignore: canonical slim task_handoff template
  // task_worker.md / task_leader.md
  /\r?\n\r?\n\(Persona: (?:this task was handed to you by the leader of a larger task|you are the leader of this task)\.[\s\S]*?\)\s*$/,
  // task_delivery.md
  /\r?\n\r?\n(?:Delivery requires a live result with evidence from the deployed environment\.[^\n]+|交付需要上线并实测。[^\n]+|納品には、本番環境への反映と実測結果が必要です。[^\n]+)\s*$/u, // i18n-ignore: canonical task_delivery template
  // Inbox processing turn trailer
  INBOX_PROCESSING_TURN_RE,
];

const FENCE_LINE_RE = /^ {0,3}(`{3,}|~{3,})/;

/** Returns true if character offset `idx` in `text` falls inside an open Markdown fenced code block. */
function isInsideCodeFence(text: string, idx: number): boolean {
  let fenceChar = "";
  let fenceLen = 0;
  let pos = 0;
  for (const line of text.split(/\r?\n/)) {
    const lineEnd = pos + line.length;
    if (pos >= idx) break;
    if (!fenceChar) {
      const m = FENCE_LINE_RE.exec(line);
      if (m) {
        fenceChar = m[1]![0]!;
        fenceLen = m[1]!.length;
      }
    } else {
      const trimmed = line.trim();
      if (trimmed.length >= fenceLen && [...trimmed].every((c) => c === fenceChar)) {
        fenceChar = "";
        fenceLen = 0;
      }
    }
    pos = lineEnd + 1;
  }
  return Boolean(fenceChar);
}

/** Checks whether the tail starting at `matchIndex` contains any Markdown fence delimiter (so we never swallow a fence). */
function tailHasFence(text: string, startIndex: number): boolean {
  for (const line of text.slice(startIndex).split(/\r?\n/)) {
    if (FENCE_LINE_RE.test(line)) return true;
  }
  return false;
}

function stripTrailingAppendices(text: string): { body: string; stripped: boolean } {
  let current = text;
  let stripped = false;
  let changed = true;
  // Peel genuine trailing appendices from the end outward, refusing any match inside or spanning a code fence.
  while (changed) {
    changed = false;
    for (const re of TRAILING_APPENDICES) {
      const m = re.exec(current);
      if (!m || m.index === undefined) continue;
      if (isInsideCodeFence(current, m.index) || tailHasFence(current, m.index)) continue;
      current = current.slice(0, m.index).trimEnd();
      stripped = true;
      changed = true;
      break;
    }
  }
  return { body: current.trim(), stripped };
}

function parseTodoHandoffBlock(block: string): {
  stage?: string;
  summary?: string;
  deliverables?: string[];
  risks?: string[];
} {
  let stage: string | undefined;
  let summary: string | undefined;
  const deliverables: string[] = [];
  const risks: string[] = [];
  let section: "none" | "deliverables" | "risks" = "none";

  for (const line of block.split(/\r?\n/)) {
    const tLine = line.trim();
    if (tLine.startsWith("Stage: ")) {
      stage = tLine.slice(7).trim();
      section = "none";
      continue;
    }
    if (tLine.startsWith("Contract summary: ")) {
      summary = tLine.slice(18).trim();
      section = "none";
      continue;
    }
    if (tLine === "Deliverables:") {
      section = "deliverables";
      continue;
    }
    if (tLine === "Open risks:") {
      section = "risks";
      continue;
    }
    if (tLine.startsWith("Report this specific check with report_to_supervisor.")) break;
    if (tLine.startsWith("- ")) {
      const item = tLine.slice(2).trim();
      if (section === "deliverables" && item) deliverables.push(item);
      else if (section === "risks" && item) risks.push(item);
    }
  }
  return {
    stage,
    summary,
    deliverables: deliverables.length > 0 ? deliverables : undefined,
    risks: risks.length > 0 ? risks : undefined,
  };
}

function parseHandoffWrapper(trimmed: string, raw: string, hadLeadingContext: boolean): ParsedAutomatedNotice | null {
  // 1. To-do context handoff block
  if (trimmed.startsWith(TODO_CONTEXT_HANDOFF_HEADER)) {
    const endIdx = trimmed.indexOf(TODO_CONTEXT_HANDOFF_END);
    const titleMatch = /You are continuing existing to-do \S+ \(([^)]+)\)/.exec(trimmed);
    const body = endIdx >= 0
      ? stripTrailingAppendices(trimmed.slice(endIdx + TODO_CONTEXT_HANDOFF_END.length).trim()).body
      : undefined;
    return {
      category: "handoff_wrapper",
      wrapperKind: "todo_context_handoff",
      tone: "info",
      taskTitle: titleMatch?.[1]?.trim() || undefined,
      body: body || undefined,
      links: [],
      hasHiddenPrompt: true,
      raw,
    };
  }

  // 2. Peer message / peer relay / dispatch task / A2A message / task successor / task continuation
  for (const re of PEER_MESSAGE_PREFIXES) {
    const m = re.exec(trimmed);
    if (m) {
      const { body } = stripTrailingAppendices(trimmed.slice(m[0].length));
      return {
        category: "handoff_wrapper",
        wrapperKind: "peer_message",
        tone: "info",
        body: body || undefined,
        links: [],
        hasHiddenPrompt: true,
        raw,
      };
    }
  }

  for (const re of PEER_RELAY_PREFIXES) {
    const m = re.exec(trimmed);
    if (m) {
      const { body } = stripTrailingAppendices(trimmed.slice(m[0].length));
      return {
        category: "handoff_wrapper",
        wrapperKind: "peer_relay",
        tone: "info",
        actor: m[1]?.trim() || undefined,
        body: body || undefined,
        links: [],
        hasHiddenPrompt: true,
        raw,
      };
    }
  }

  const dispatch = DISPATCH_TASK_RE.exec(trimmed);
  if (dispatch) {
    const { body } = stripTrailingAppendices(trimmed.slice(dispatch[0].length));
    return {
      category: "handoff_wrapper",
      wrapperKind: "dispatch_task",
      tone: "info",
      actor: dispatch[1]?.trim() || dispatch[2]?.trim() || undefined,
      body: body || undefined,
      links: [],
      hasHiddenPrompt: true,
      raw,
    };
  }

  for (let i = 0; i < A2A_MESSAGE_RES.length; i++) {
    const m = A2A_MESSAGE_RES[i]!.exec(trimmed);
    if (m) {
      const actor = i === 1 ? m[1] : m[2];
      const { body } = stripTrailingAppendices(trimmed.slice(m[0].length));
      return {
        category: "handoff_wrapper",
        wrapperKind: "a2a_message",
        tone: "info",
        actor: actor?.trim() || undefined,
        body: body || undefined,
        links: [],
        hasHiddenPrompt: true,
        raw,
      };
    }
  }

  const successor = TASK_SUCCESSOR_RE.exec(trimmed);
  if (successor) {
    const { body } = stripTrailingAppendices(trimmed.slice(successor[0].length));
    return {
      category: "handoff_wrapper",
      wrapperKind: "task_successor",
      tone: "info",
      actor: successor[1]?.trim() || undefined,
      body: body || undefined,
      links: [],
      hasHiddenPrompt: true,
      raw,
    };
  }

  const continuation = TASK_CONTINUATION_RE.exec(trimmed);
  if (continuation) {
    const { body } = stripTrailingAppendices(trimmed.slice(continuation[0].length));
    return {
      category: "handoff_wrapper",
      wrapperKind: "task_continuation",
      tone: "info",
      body: body || undefined,
      links: [],
      hasHiddenPrompt: true,
      raw,
    };
  }

  // 3. Trailing `<todo-handoff>...</todo-handoff>` contract block (only outside code fences)
  const handoffTag = TODO_HANDOFF_TAG_RE.exec(trimmed);
  if (handoffTag && handoffTag.index !== undefined && !isInsideCodeFence(trimmed, handoffTag.index)) {
    const meta = parseTodoHandoffBlock(handoffTag[1]!);
    const { body } = stripTrailingAppendices(trimmed.slice(0, handoffTag.index));
    return {
      category: "handoff_wrapper",
      wrapperKind: "todo_handoff",
      tone: "info",
      wrapperStage: meta.stage,
      wrapperSummary: meta.summary,
      wrapperDeliverables: meta.deliverables,
      wrapperRisks: meta.risks,
      body: body || undefined,
      links: [],
      hasHiddenPrompt: true,
      raw,
    };
  }

  // 4. Plain task prompt with trailing Persona framework appendices (file delivery note, workspace_repositories, task_handoff rules)
  const { body, stripped } = stripTrailingAppendices(trimmed);
  if (stripped || (hadLeadingContext && body && body !== raw.trim())) {
    return {
      category: "handoff_wrapper",
      wrapperKind: "task_appendix",
      tone: "neutral",
      body: body || undefined,
      links: [],
      hasHiddenPrompt: true,
      raw,
    };
  }

  return null;
}

/**
 * Strictly parses a Persona automated scheduling notice or parent-child communication envelope.
 * Returns null for ordinary user messages, freeform Markdown instructions, or fenced code snippets.
 */
export function parseAutomatedNotice(raw: string): ParsedAutomatedNotice | null {
  if (!raw || !raw.trim()) return null;
  const { body: trimmed, stripped: hadLeadingContext } = stripLeadingPersonaContexts(raw);
  if (!trimmed) return null;

  if (trimmed.startsWith(PR_EVENT_HEADER)) return parsePREvent(trimmed, raw);
  if (trimmed.startsWith(WAIT_UNTIL_HEADER)) return parseWaitUntil(trimmed, raw);
  if (trimmed.startsWith(NODE_RECOVERY_PREFIX)) return parseNodeRecovery(trimmed, raw);
  if (trimmed.startsWith(RESOURCE_LANE_HEADER)) return parseResourceLane(trimmed, raw);
  if (trimmed.startsWith(SENTINEL_RECOVERY_PREFIX)) return parseSentinelRecovery(trimmed, raw);

  const deploySkipped = parseDeploySkipped(trimmed, raw);
  if (deploySkipped) return deploySkipped;

  const reviewRework = parseSupervisionReviewRework(trimmed, raw);
  if (reviewRework) return reviewRework;

  const rework = parseSupervisionRework(trimmed, raw);
  if (rework) return rework;

  const inboxDiscussion = parseInboxDiscussion(trimmed, raw);
  if (inboxDiscussion) return inboxDiscussion;

  const inboxEvent = parseInboxEvent(trimmed, raw);
  if (inboxEvent) return inboxEvent;

  return parseHandoffWrapper(trimmed, raw, hadLeadingContext);
}

/** Extracts a single-line plain summary from the first non-empty line of a Markdown body. */
export function firstPlainLine(text: string | undefined, maxLen = 110): string {
  if (!text) return "";
  const cleaned = replaceContextBlocks(text, () => "\n");
  for (const line of cleaned.split(/\r?\n/)) {
    const plain = plainMarkdown(line).replace(/\s+/g, " ").trim();
    if (!plain) continue;
    return plain.length > maxLen ? `${plain.slice(0, maxLen - 1).trimEnd()}…` : plain;
  }
  return "";
}
