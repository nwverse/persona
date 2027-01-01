// Localized formatting and Borderless Seamless Flat renderer for Persona automated hub notices
// and parent-child / inter-agent communication envelopes.
// Loaded lazily from SentText, SentPreview, and SourceMessage so FIRST_SCREEN_BUDGET / IDLE_TIER_BUDGET stay flat.

import { useMemo, useState } from "react";
import { formatList, t } from "../../i18n";
import { copyText, cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { MarkdownOnDemand } from "../../ui/MarkdownOnDemand";
import { keepLineBreaks } from "../shell/chat/Messages";
import {
  firstPlainLine,
  parseAutomatedNotice,
  type NoticeLink,
  type NoticeTone,
  type ParsedAutomatedNotice,
} from "./automated-notice";

const TONE_BADGE: Record<NoticeTone, string> = {
  danger: "bg-danger-wash text-ink",
  warning: "bg-orange-tint text-orange",
  success: "bg-green-tint text-green",
  info: "bg-accent-tint text-accent-ink",
  neutral: "bg-hover text-ink-2",
};

const TONE_DOT: Record<NoticeTone, string> = {
  danger: "bg-red",
  warning: "bg-orange",
  success: "bg-green",
  info: "bg-accent",
  neutral: "bg-ink-3",
};

/** Localizes known English hub source titles ("PR event", "Wait until", "Node recovery", "Inbox") when present. */
export function localizeAutomatedSourceTitle(title: string | undefined): string | undefined {
  switch (title) {
    case "PR event":
      return t("chat-automated-notice.source_pr_event");
    case "Wait until":
      return t("chat-automated-notice.source_wait_until");
    case "Node recovery":
      return t("chat-automated-notice.source_node_recovery");
    case "Inbox":
      return t("chat-automated-notice.source_inbox");
    default:
      return title;
  }
}

/** Short status badge text for a parsed automated notice. */
export function noticeBadgeLabel(notice: ParsedAutomatedNotice): string {
  switch (notice.category) {
    case "pr_event": {
      switch (notice.prKind) {
        case "ci_failure":
          return notice.failingCheckCount && notice.failingCheckCount > 0
            ? t("chat-automated-notice.pr_ci_failure_count", { count: notice.failingCheckCount })
            : t("chat-automated-notice.pr_ci_failure");
        case "pr_conflict":
          return t("chat-automated-notice.pr_conflict");
        case "pr_review": {
          const st = notice.reviewState?.toUpperCase();
          if (st === "APPROVED") return t("chat-automated-notice.pr_review_approved");
          if (st === "CHANGES_REQUESTED") return t("chat-automated-notice.pr_review_changes");
          return t("chat-automated-notice.pr_review");
        }
        case "pr_merged":
          return t("chat-automated-notice.pr_merged");
        case "pr_closed":
          return t("chat-automated-notice.pr_closed");
        case "pr_comment":
          return t("chat-automated-notice.pr_comment");
        case "pr_feedback_batch":
          return t("chat-automated-notice.pr_feedback_batch", { count: notice.feedbackItems?.length ?? 1 });
        case "pr_discussion_batch":
          return t("chat-automated-notice.pr_discussion_batch", { count: notice.feedbackItems?.length ?? 1 });
        case "pr_feedback_fallback":
          return t("chat-automated-notice.pr_feedback_fallback");
        default:
          return t("chat-automated-notice.pr_generic");
      }
    }
    case "wait_until": {
      switch (notice.waitOutcome) {
        case "timeout":
          return t("chat-automated-notice.wait_timeout");
        case "failed":
          return t("chat-automated-notice.wait_failed");
        case "cancelled":
          return t("chat-automated-notice.wait_cancelled");
        case "deploy_skipped":
          return t("chat-automated-notice.wait_deploy_skipped");
        default:
          return t("chat-automated-notice.wait_hit");
      }
    }
    case "node_recovery":
      return notice.recoveryRebooted
        ? t("chat-automated-notice.node_rebooted")
        : t("chat-automated-notice.node_reconnected");
    case "resource_lane":
      return notice.laneKind === "ended"
        ? t("chat-automated-notice.lane_ended")
        : t("chat-automated-notice.lane_wake");
    case "sentinel_recovery":
      return t("chat-automated-notice.sentinel_recovery");
    case "supervision_rework":
      return notice.round && notice.maxRounds
        ? `${t("chat-automated-notice.rework_badge")} · ${t("chat-automated-notice.rework_round", { round: notice.round, max: notice.maxRounds })}`
        : t("chat-automated-notice.rework_short");
    case "supervision_review_rework":
      return notice.round && notice.maxRounds
        ? `${t("chat-automated-notice.review_rework_badge")} · ${t("chat-automated-notice.rework_round", { round: notice.round, max: notice.maxRounds })}`
        : t("chat-automated-notice.review_rework_badge");
    case "inbox_discussion":
      return t("chat-automated-notice.inbox_discussion_badge");
    case "inbox_event":
      return t("chat-automated-notice.inbox_event_badge");
    case "handoff_wrapper": {
      switch (notice.wrapperKind) {
        case "peer_message":
          return t("chat-automated-notice.wrapper_peer_message");
        case "peer_relay":
          return t("chat-automated-notice.wrapper_peer_relay");
        case "dispatch_task":
          return t("chat-automated-notice.wrapper_dispatch_task");
        case "a2a_message":
          return t("chat-automated-notice.wrapper_a2a_message");
        case "todo_context_handoff":
          return t("chat-automated-notice.wrapper_todo_context_handoff");
        case "todo_handoff":
          return t("chat-automated-notice.wrapper_todo_handoff");
        case "task_successor":
          return t("chat-automated-notice.wrapper_task_successor");
        case "task_continuation":
          return t("chat-automated-notice.wrapper_task_continuation");
        default:
          return "";
      }
    }
  }
}

/** One-line human-readable summary for collapsed SentLine capsules and SourceMessage summaries. */
export function summarizeAutomatedNotice(notice: ParsedAutomatedNotice): string {
  const badge = noticeBadgeLabel(notice);
  switch (notice.category) {
    case "pr_event": {
      if (notice.prKind === "ci_failure" && notice.failingChecks?.length) {
        const preview = formatList(notice.failingChecks.slice(0, 2));
        const names = notice.failingChecks.length > 2 ? `${preview}…` : preview;
        return t("chat-automated-notice.pr_ci_failure_preview", { badge, names });
      }
      if (notice.actor) {
        const excerpt = firstPlainLine(notice.feedbackItems?.[0]?.body, 56);
        return excerpt ? `${badge} · ${notice.actor} · ${excerpt}` : `${badge} · ${notice.actor}`;
      }
      const prLink = notice.links.find((l) => l.kind === "pr")?.label;
      const excerpt = firstPlainLine(notice.feedbackItems?.[0]?.body ?? notice.body, 56);
      if (excerpt) return `${badge} · ${excerpt}`;
      return prLink ? `${badge} · ${prLink}` : badge;
    }
    case "wait_until": {
      const extra = notice.waitTarget || firstPlainLine(notice.detail, 64);
      return extra ? `${badge} · ${extra}` : badge;
    }
    case "node_recovery": {
      const parts = [badge];
      if (notice.actor) parts.push(notice.actor);
      if (notice.recoveryOutageMin && notice.recoveryOutageMin > 0) {
        parts.push(t("chat-automated-notice.node_offline_min", { minutes: notice.recoveryOutageMin }));
      }
      return parts.join(" · ");
    }
    case "resource_lane":
      return notice.laneName ? `${badge} · ${notice.laneName}` : badge;
    case "sentinel_recovery":
      return notice.round && notice.maxRounds
        ? `${badge} · ${t("chat-automated-notice.sentinel_attempt", { round: notice.round, max: notice.maxRounds })}`
        : badge;
    case "supervision_rework": {
      const firstReq = firstPlainLine(notice.body, 72);
      const firstFailed = notice.checks?.find((c) => !c.met)?.criterion;
      const detail = firstReq || firstFailed;
      return detail ? `${badge} · ${detail}` : badge;
    }
    case "supervision_review_rework": {
      const countText = notice.blockingCount
        ? notice.findingsCount && notice.findingsCount > notice.blockingCount
          ? t("chat-automated-notice.review_rework_counts", { blocking: notice.blockingCount, total: notice.findingsCount })
          : t("chat-automated-notice.review_rework_blocking", { count: notice.blockingCount })
        : undefined;
      const firstFinding = firstPlainLine(notice.body, 64);
      return [badge, countText, firstFinding].filter(Boolean).join(" · ");
    }
    case "inbox_discussion": {
      const parts = [badge];
      if (notice.actor) parts.push(notice.actor);
      if (notice.findingsCount && notice.findingsCount > 1) {
        parts.push(t("chat-automated-notice.inbox_discussion_count", { count: notice.findingsCount }));
      }
      const excerpt = firstPlainLine(notice.detail, 56);
      if (excerpt) parts.push(excerpt);
      return parts.join(" · ");
    }
    case "inbox_event": {
      const head = notice.taskTitle || firstPlainLine(notice.body, 64);
      return [badge, notice.actor, head].filter(Boolean).join(" · ");
    }
    case "handoff_wrapper": {
      const bodyLine = firstPlainLine(notice.body ?? notice.wrapperSummary, 84);
      if (!badge) return bodyLine;
      const parts = [badge];
      if (notice.actor) parts.push(notice.actor);
      if (notice.wrapperStage) parts.push(notice.wrapperStage);
      if (bodyLine) parts.push(bodyLine);
      return parts.join(" · ");
    }
  }
}

function linkLabel(link: NoticeLink): string {
  if (link.kind === "pr") return link.label || t("chat-automated-notice.link_open_pr");
  if (link.kind === "logs") return t("chat-automated-notice.link_open_logs");
  if (link.kind === "event") return t("chat-automated-notice.link_open_event");
  return link.label || t("chat-automated-notice.link_open_external");
}

function escapeMdLabel(label: string): string {
  return label.replace(/[[\]\\]/g, "\\$&");
}

function noticeLinksMarkdown(links: readonly NoticeLink[]): string {
  return links
    .map((link) => `[${escapeMdLabel(linkLabel(link))}](<${link.url}>)`)
    .join(" · ");
}

function NoticeLinkPill({ link, mid, sid }: { link: NoticeLink; mid?: string; sid?: string }) {
  return (
    <span
      data-notice-link={link.kind}
      className="inline-flex max-w-full min-w-0 items-center gap-1 rounded-chip bg-hover px-2 py-0.5 text-label font-medium text-accent-ink"
    >
      <Icon name={link.kind === "pr" ? "pullRequest" : "external"} size={11} className="shrink-0" />
      <MarkdownOnDemand text={noticeLinksMarkdown([link])} mid={mid} sid={sid} compact />
    </span>
  );
}

export interface AutomatedNoticeCardProps {
  text: string;
  /** Pre-parsed notice when the caller already parsed it. */
  notice?: ParsedAutomatedNotice;
  /** Compact mode for folded SourceMessage preview (1–2 quiet lines, no action bar). */
  compact?: boolean;
  /** Chat machine id for MarkdownOnDemand link resolution. */
  mid?: string;
  /** Chat session id for MarkdownOnDemand link resolution. */
  sid?: string;
  /** Hide copy button when the parent container already provides one (defaults to true in expanded view). */
  showCopy?: boolean;
}

export default function AutomatedNoticeCard({
  text,
  notice: provided,
  compact = false,
  mid,
  sid,
  showCopy = true,
}: AutomatedNoticeCardProps) {
  const notice = useMemo(() => provided ?? parseAutomatedNotice(text), [provided, text]);
  const [rawOpen, setRawOpen] = useState(false);
  const [copied, setCopied] = useState(false);

  if (!notice) {
    return <MarkdownOnDemand text={keepLineBreaks(text)} mid={mid} sid={sid} small />;
  }

  const badge = noticeBadgeLabel(notice);

  // Compact folded view (used inside collapsed SourceMessage): clean 1–2 lines with badge, key items & short link.
  if (compact) {
    const summaryLine = summarizeAutomatedNotice(notice);
    const prLink = notice.links[0];
    return (
      <div
        data-automated-notice={notice.category}
        data-automated-notice-compact="true"
        className="flex min-w-0 flex-col gap-1"
      >
        <div className="flex min-w-0 flex-wrap items-center gap-1.5">
          {badge && (
            <span
              data-notice-badge
              className={cx(
                "inline-flex shrink-0 items-center gap-1.5 rounded-full px-2 py-0.5 text-submeta font-medium",
                TONE_BADGE[notice.tone],
              )}
            >
              <span aria-hidden="true" className={cx("size-1.5 shrink-0 rounded-full", TONE_DOT[notice.tone])} />
              {badge}
            </span>
          )}
          {notice.actor && (
            <span className="min-w-0 truncate text-label text-ink-3">{notice.actor}</span>
          )}
          {notice.shortSha && (
            <code className="shrink-0 rounded-chip bg-hover px-1.5 py-0.5 font-mono text-submeta text-ink-3">
              {notice.shortSha}
            </code>
          )}
          {prLink && <NoticeLinkPill link={prLink} mid={mid} sid={sid} />}
        </div>
        {notice.failingChecks && notice.failingChecks.length > 0 ? (
          <div className="flex min-w-0 flex-wrap gap-1" data-notice-checks-preview>
            {notice.failingChecks.slice(0, 3).map((chk, idx) => (
              <span key={`${chk}-${idx}`} className="max-w-full truncate rounded-chip bg-hover px-1.5 py-0.5 font-mono text-submeta text-ink-2">
                {chk}
              </span>
            ))}
            {notice.failingChecks.length > 3 && (
              <span className="text-submeta text-ink-3">+{notice.failingChecks.length - 3}</span>
            )}
          </div>
        ) : (
          <p className="m-0 line-clamp-2 min-w-0 text-[length:var(--chat-secondary)] leading-[1.5] text-ink-2 [overflow-wrap:anywhere]">
            {firstPlainLine(notice.body ?? notice.feedbackItems?.[0]?.body ?? notice.detail ?? notice.wrapperSummary, 160) || summaryLine}
          </p>
        )}
      </div>
    );
  }

  // Expanded structured view: Borderless Seamless Flat hierarchy, zero nested bordered boxes.
  const reviewCounts = notice.category === "supervision_review_rework" && notice.blockingCount
    ? (notice.findingsCount && notice.findingsCount > notice.blockingCount
      ? t("chat-automated-notice.review_rework_counts", { blocking: notice.blockingCount, total: notice.findingsCount })
      : t("chat-automated-notice.review_rework_blocking", { count: notice.blockingCount }))
    : undefined;

  const metaParts: string[] = [];
  if (notice.actor) {
    if (notice.category === "node_recovery") {
      metaParts.push(`${notice.recoveryRole === "target" ? t("chat-automated-notice.node_target") : t("chat-automated-notice.node_host")} · ${notice.actor}`);
    } else {
      metaParts.push(t("chat-automated-notice.by_actor", { actor: notice.actor }));
    }
  }
  if (notice.sourceOrigin) metaParts.push(notice.sourceOrigin);
  if (notice.recoveryOutageMin && notice.recoveryOutageMin > 0) {
    metaParts.push(t("chat-automated-notice.node_offline_min", { minutes: notice.recoveryOutageMin }));
  }
  if (notice.laneName) metaParts.push(notice.laneName);
  if (notice.laneUntil) metaParts.push(t("chat-automated-notice.lane_reserved_until", { until: notice.laneUntil }));
  if (notice.laneEndKind) {
    metaParts.push(notice.laneEndReason ? `${notice.laneEndKind} · ${notice.laneEndReason}` : notice.laneEndKind);
  }
  if (notice.category === "sentinel_recovery" && notice.round && notice.maxRounds) {
    metaParts.push(t("chat-automated-notice.sentinel_attempt", { round: notice.round, max: notice.maxRounds }));
  }
  if (notice.waitTarget) metaParts.push(notice.waitTarget);
  if (notice.wrapperStage) metaParts.push(notice.wrapperStage);
  if (reviewCounts) metaParts.push(reviewCounts);
  if (notice.category === "inbox_discussion" && notice.findingsCount && notice.findingsCount > 1) {
    metaParts.push(t("chat-automated-notice.inbox_discussion_count", { count: notice.findingsCount }));
  }

  const handleCopy = (e: React.MouseEvent) => {
    e.stopPropagation();
    void copyText(notice.raw).then((ok) => {
      if (!ok) return;
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1800);
    });
  };

  const toggleExpanded = (e: React.MouseEvent) => {
    e.stopPropagation();
    setRawOpen((v) => !v);
  };

  return (
    <div
      data-automated-notice={notice.category}
      className="flex w-full min-w-0 flex-col gap-2 text-ink select-text [overflow-wrap:anywhere]"
    >
      {/* Header row: status badge + secondary meta + short SHA + direct action links */}
      {(badge || metaParts.length > 0 || notice.shortSha || notice.links.length > 0) && (
        <header className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1.5">
          {badge && (
            <span
              data-notice-badge
              className={cx(
                "inline-flex shrink-0 items-center gap-1.5 rounded-full px-2 py-0.5 text-submeta font-medium",
                TONE_BADGE[notice.tone],
              )}
            >
              <span aria-hidden="true" className={cx("size-1.5 shrink-0 rounded-full", TONE_DOT[notice.tone])} />
              {badge}
            </span>
          )}
          {metaParts.map((part, idx) => (
            <span key={idx} className="min-w-0 truncate text-label text-ink-3">
              {part}
            </span>
          ))}
          {notice.shortSha && (
            <code
              data-notice-sha
              className="shrink-0 rounded-chip bg-hover px-1.5 py-0.5 font-mono text-submeta text-ink-3"
              title={t("chat-automated-notice.commit_sha", { sha: notice.shortSha })}
            >
              {notice.shortSha}
            </code>
          )}
          {notice.links.length > 0 && (
            <div className="flex min-w-0 flex-wrap items-center gap-1.5">
              {notice.links.map((link, idx) => (
                <NoticeLinkPill key={`${link.kind}-${idx}`} link={link} mid={mid} sid={sid} />
              ))}
            </div>
          )}
        </header>
      )}

      {/* Subject heading for inbox_event (preserved in expanded view so expanding never drops the subject) */}
      {notice.category === "inbox_event" && notice.taskTitle && (
        <p data-notice-subject className="m-0 text-meta font-medium text-ink">
          {notice.taskTitle}
        </p>
      )}

      {/* Affected step for node recovery */}
      {notice.recoveryStep && (
        <p className="m-0 text-label text-ink-2">
          {t("chat-automated-notice.node_step", { step: notice.recoveryStep })}
        </p>
      )}

      {/* CI failing checks list */}
      {notice.failingChecks && notice.failingChecks.length > 0 && (
        <ul data-notice-failing-checks className="m-0 flex list-none flex-col gap-1 p-0">
          {notice.failingChecks.map((check, idx) => (
            <li key={`${check}-${idx}`} className="flex min-w-0 items-start gap-1.5 text-label text-ink">
              <span aria-hidden="true" className="mt-[0.45em] size-1.5 shrink-0 rounded-full bg-red" />
              <span className="min-w-0 font-mono text-label text-ink">{check}</span>
            </li>
          ))}
        </ul>
      )}

      {/* Supervision rework acceptance checklist */}
      {notice.checks && notice.checks.length > 0 && (
        <div data-notice-acceptance-checks className="flex min-w-0 flex-col gap-1">
          <span className="text-submeta font-medium text-ink-3">{t("chat-automated-notice.checks_heading")}</span>
          <ul className="m-0 flex list-none flex-col gap-1 p-0">
            {notice.checks.map((ck, idx) => (
              <li key={idx} className="flex min-w-0 items-start gap-1.5 text-label leading-[1.5]">
                <Icon
                  name={ck.met ? "check" : "x"}
                  size={12}
                  className={cx("mt-0.5 shrink-0", ck.met ? "text-green" : "text-red")}
                />
                <span className="min-w-0 text-ink">
                  <span>{ck.criterion}</span>
                  {ck.evidence && <span className="text-ink-3">{t("chat-automated-notice.check_evidence", { evidence: ck.evidence })}</span>}
                </span>
              </li>
            ))}
          </ul>
        </div>
      )}

      {/* External PR reviews / comments (unwrapped from untrusted_external_content XML) */}
      {notice.feedbackItems && notice.feedbackItems.length > 0 && (
        <div data-notice-feedback-list className="flex min-w-0 flex-col gap-2">
          {notice.feedbackItems.map((item, idx) => (
            <div
              key={idx}
              className="flex min-w-0 flex-col gap-1 border-l-2 border-line pl-2.5"
            >
              {(item.author || item.url) && (
                <div className="flex min-w-0 flex-wrap items-center gap-2 text-submeta text-ink-3">
                  {item.author && <span className="font-medium text-ink-2">{item.author}</span>}
                  {item.url && <NoticeLinkPill link={{ kind: "event", url: item.url }} mid={mid} sid={sid} />}
                </div>
              )}
              {item.body && (
                <div className="min-w-0 text-ink-2">
                  <MarkdownOnDemand text={keepLineBreaks(item.body)} mid={mid} sid={sid} small />
                </div>
              )}
            </div>
          ))}
        </div>
      )}

      {/* Structured handoff summary / deliverables / risks */}
      {notice.wrapperSummary && (
        <p className="m-0 text-label leading-[1.55] text-ink-2">{notice.wrapperSummary}</p>
      )}
      {notice.wrapperDeliverables && notice.wrapperDeliverables.length > 0 && (
        <div className="flex min-w-0 flex-col gap-0.5">
          <span className="text-submeta font-medium text-ink-3">{t("chat-automated-notice.wrapper_deliverables")}</span>
          <ul className="m-0 list-disc space-y-0.5 pl-4 text-label text-ink-2">
            {notice.wrapperDeliverables.map((d, idx) => <li key={idx}>{d}</li>)}
          </ul>
        </div>
      )}
      {notice.wrapperRisks && notice.wrapperRisks.length > 0 && (
        <div className="flex min-w-0 flex-col gap-0.5">
          <span className="text-submeta font-medium text-ink-3">{t("chat-automated-notice.wrapper_risks")}</span>
          <ul className="m-0 list-disc space-y-0.5 pl-4 text-label text-ink-2">
            {notice.wrapperRisks.map((r, idx) => <li key={idx}>{r}</li>)}
          </ul>
        </div>
      )}

      {/* Primary human-readable body (rework requirements, review findings, handoff prompt, inbox body) */}
      {notice.body && (
        <div data-notice-body className="flex min-w-0 flex-col gap-1">
          {notice.category === "supervision_rework" && notice.checks && notice.checks.length > 0 && (
            <span className="text-submeta font-medium text-ink-3">{t("chat-automated-notice.requirements_heading")}</span>
          )}
          {notice.category === "supervision_review_rework" && (
            <span className="text-submeta font-medium text-ink-3">{t("chat-automated-notice.findings_heading")}</span>
          )}
          <div className="min-w-0 text-ink">
            <MarkdownOnDemand text={keepLineBreaks(notice.body)} mid={mid} sid={sid} small />
          </div>
        </div>
      )}

      {/* Extra detail excerpt (e.g. CI output summary, inbox preview, wait failure cause) */}
      {notice.detail && (
        <div data-notice-detail className="min-w-0 border-l-2 border-line pl-2.5 text-label leading-[1.55] text-ink-2">
          <MarkdownOnDemand text={keepLineBreaks(notice.detail)} mid={mid} sid={sid} small />
        </div>
      )}

      {/* Quiet footer actions: inspect raw prompt + copy original */}
      {(notice.hasHiddenPrompt || showCopy) && (
        <div className="flex min-w-0 flex-wrap items-center gap-3 pt-0.5">
          {notice.hasHiddenPrompt && (
            <button
              type="button"
              aria-expanded={rawOpen}
              data-notice-raw-toggle
              onClick={toggleExpanded}
              className="inline-flex cursor-pointer items-center gap-1 whitespace-nowrap text-submeta font-medium text-ink-3 transition-colors hover:text-ink"
            >
              <Icon
                name="chevronRight"
                size={11}
                stroke={2.2}
                className={cx("shrink-0 transition-transform duration-150", rawOpen && "rotate-90")}
              />
              {rawOpen ? t("chat-automated-notice.hide_raw_prompt") : t("chat-automated-notice.view_raw_prompt")}
            </button>
          )}
          {showCopy && (
            <button
              type="button"
              data-notice-copy
              onClick={handleCopy}
              className="inline-flex cursor-pointer items-center gap-1 whitespace-nowrap text-submeta font-medium text-accent-ink hover:underline"
            >
              <Icon name={copied ? "check" : "copy"} size={11} className="shrink-0" />
              {copied ? t("chat-automated-notice.copied") : t("chat-automated-notice.copy_raw")}
            </button>
          )}
        </div>
      )}

      {rawOpen && (
        <pre
          data-notice-raw-content
          className="m-0 max-h-72 overflow-auto rounded-control bg-inset px-2.5 py-2 font-mono text-submeta leading-[1.5] whitespace-pre-wrap text-ink-3 select-text [overflow-wrap:anywhere]"
        >
          {notice.raw}
        </pre>
      )}
    </div>
  );
}
