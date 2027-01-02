#!/usr/bin/env python3
"""Scheduled PR maintenance: 14-day stale PR cleanup + missed AI Review / auto-merge sweep (#53194).

Security boundary:
- Runs exclusively on `schedule` and `workflow_dispatch` from the trusted default branch
  (never `pull_request_target`).
- Never checks out or executes untrusted PR code.
- Re-fetches each stale PR candidate via REST immediately before writing labels, comments,
  or closing it so recently revived PRs are never closed.
"""

from __future__ import annotations

import argparse
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
import json
import os
from pathlib import Path
import re
import sys
from typing import Any, Callable
import urllib.parse

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ai_review  # noqa: E402
import ai_review_merge  # noqa: E402

STALE_CLOSE_MARKER = "<!-- personaside-bot:stale-close -->"
DEFAULT_STALE_DAYS = 7
DEFAULT_STALE_LABEL = "stale"
CONTINUATION_PATTERNS = (
    re.compile(r"\bcontinue\s+#(\d+)\b", re.IGNORECASE),
    re.compile(r"\bcontinuation\s+(?:of|for)\s+#(\d+)\b", re.IGNORECASE),
    re.compile(r"\bcontinu(?:e|ation)\b[^\n]{0,80}?https?://(?:www\.)?github\.com/[^/\s]+/[^/\s]+/pull/(\d+)\b", re.IGNORECASE),
)
DEFAULT_SKIP_LABEL = ai_review.DEFAULT_SKIP_LABEL
DEFAULT_MAX_DISPATCHES = 5
DEFAULT_RETRY_COOLDOWN_MINUTES = 60
DEFAULT_REVIEW_WORKFLOW = "ai-review.yml"
DEFAULT_CI_WORKFLOW = "ci.yml"
CHECK_RUN_NAME = ai_review.CHECK_RUN_NAME
RETRYABLE_REVIEW_CONCLUSIONS = frozenset({"failure", "timed_out", "cancelled", "neutral", "stale"})


class MaintenanceError(RuntimeError):
    """Operational error during scheduled PR maintenance."""


@dataclass(frozen=True)
class MaintenanceConfig:
    repo: str
    token: str
    root: Path
    api_base: str = "https://api.github.com"
    default_branch: str = "main"
    stale_days: int = DEFAULT_STALE_DAYS
    stale_label: str = DEFAULT_STALE_LABEL
    skip_label: str = DEFAULT_SKIP_LABEL
    review_workflow: str = DEFAULT_REVIEW_WORKFLOW
    ci_workflow: str = DEFAULT_CI_WORKFLOW
    max_dispatches: int = DEFAULT_MAX_DISPATCHES
    retry_cooldown_minutes: int = DEFAULT_RETRY_COOLDOWN_MINUTES
    auto_merge_enabled: bool = False
    require_local_gate: bool = False
    required_checks: tuple[str, ...] = (ai_review_merge.REQUIRED_CHECK_DEFAULT,)
    repo_kind: str = "auto"
    dry_run: bool = False


def log(message: str, *secrets_to_mask: str) -> None:
    safe = ai_review.redact_secrets(message, secrets_to_mask)
    print(f"[pr-maintenance] {safe}", flush=True)


def parse_iso8601(raw: str) -> datetime | None:
    text = (raw or "").strip()
    if not text:
        return None
    if text.endswith("Z"):
        text = text[:-1] + "+00:00"
    try:
        dt = datetime.fromisoformat(text)
    except ValueError:
        return None
    if dt.tzinfo is None:
        dt = dt.replace(tzinfo=timezone.utc)
    return dt.astimezone(timezone.utc)


def has_label(pr: dict[str, Any], label_name: str) -> bool:
    if not label_name:
        return False
    labels = pr.get("labels") or []
    return any(isinstance(lbl, dict) and str(lbl.get("name") or "") == label_name for lbl in labels)


def find_prs_with_open_continuation(
    open_prs: list[dict[str, Any]],
    *,
    commit_contains_fn: Callable[[str, str], bool] | None = None,
) -> set[int]:
    """Return PR numbers that already have an open published (non-draft) continuation PR.

    Draft PRs are never treated as published continuations. When `commit_contains_fn` is provided,
    a candidate continuation PR only exempts target PR `#N` when the continuation head actually
    contains target `#N`'s head commit (matching `docs/operations/pr-review-automation.md`).
    """
    target_head_by_number: dict[int, str] = {}
    for pr in open_prs:
        if isinstance(pr, dict) and isinstance(pr.get("number"), int):
            sha = str(((pr.get("head") or {}).get("sha")) or "")
            if ai_review.SHA_RE.match(sha):
                target_head_by_number[int(pr["number"])] = sha

    covered: set[int] = set()
    for pr in open_prs:
        if not isinstance(pr, dict):
            continue
        if str(pr.get("state") or "").lower() != "open" or pr.get("draft"):
            continue
        cont_num = pr.get("number")
        cont_head = str(((pr.get("head") or {}).get("sha")) or "")
        combined = f"{pr.get('title') or ''}\n{pr.get('body') or ''}"
        referenced: set[int] = set()
        for pattern in CONTINUATION_PATTERNS:
            for match in pattern.finditer(combined):
                target_num = int(match.group(1))
                if target_num != cont_num:
                    referenced.add(target_num)
        for target_num in referenced:
            target_head = target_head_by_number.get(target_num, "")
            if commit_contains_fn is not None and target_head and ai_review.SHA_RE.match(cont_head):
                if not commit_contains_fn(cont_head, target_head):
                    continue
            covered.add(target_num)
    return covered


def is_pr_stale(
    pr: dict[str, Any],
    *,
    now: datetime,
    stale_days: int,
    skip_label: str = DEFAULT_SKIP_LABEL,
    continuation_targets: set[int] | None = None,
    substantive_activity_at: datetime | None = None,
) -> tuple[bool, str]:
    """Return `(is_stale, reason)` for an open non-draft PR without a published continuation.

    Follows `docs/operations/collaboration.md` Rule 6 & `docs/operations/pr-review-automation.md`:
    - Draft PRs, `ma-skip`-labeled PRs, and PRs with a published continuation are exempt.
    - When `substantive_activity_at` is provided (latest commit, review, or non-stale-notice
      comment timestamp), evaluate inactivity against substantive progress rather than raw
      `updated_at` so polling/retries/bot stale notices do not reset the clock.
    """
    if str(pr.get("state") or "").lower() != "open":
        return False, f"state={pr.get('state')!r}"
    if pr.get("draft"):
        return False, "exempt (draft PR)"
    if skip_label and has_label(pr, skip_label):
        return False, f"exempt ({skip_label})"
    pr_num = pr.get("number")
    if continuation_targets and isinstance(pr_num, int) and pr_num in continuation_targets:
        return False, "exempt (published continuation PR exists)"
    reference_ts = substantive_activity_at or parse_iso8601(str(pr.get("updated_at") or ""))
    if reference_ts is None:
        return False, "missing/invalid activity timestamp"
    cutoff = now - timedelta(days=stale_days)
    if reference_ts <= cutoff:
        age_days = (now - reference_ts).total_seconds() / 86400.0
        return True, f"inactive for {age_days:.1f}d (last_activity={reference_ts.strftime('%Y-%m-%dT%H:%M:%SZ')})"
    return False, f"active (last_activity={reference_ts.strftime('%Y-%m-%dT%H:%M:%SZ')})"


def latest_substantive_activity(
    pr: dict[str, Any],
    *,
    comments: list[dict[str, Any]],
    reviews: list[dict[str, Any]],
    review_comments: list[dict[str, Any]] = (),
    timeline_events: list[dict[str, Any]] = (),
    head_commit_at: datetime | None = None,
) -> datetime | None:
    """Compute latest substantive progress timestamp (commits, pushes, reviews, non-stale-notice comments & replies).

    Uses comment `created_at` (not `updated_at`) so editing an old comment or changing a label
    does not reset the seven-day substantive-progress clock (`docs/operations/collaboration.md` Rule 6).
    Includes `head_ref_force_pushed` timeline events so resetting/force-pushing an older commit still
    counts as new progress based on the push time rather than the commit's historical committer date.
    """
    timestamps: list[datetime] = []
    created = parse_iso8601(str(pr.get("created_at") or ""))
    if created is not None:
        timestamps.append(created)
    if head_commit_at is not None:
        timestamps.append(head_commit_at)
    for comment in comments:
        if not isinstance(comment, dict):
            continue
        body = str(comment.get("body") or "")
        if ai_review_merge.is_trusted_automation_comment(comment) and STALE_CLOSE_MARKER in body:
            continue
        ts = parse_iso8601(str(comment.get("created_at") or ""))
        if ts is not None:
            timestamps.append(ts)
    for rcomment in review_comments:
        if not isinstance(rcomment, dict):
            continue
        body = str(rcomment.get("body") or "")
        if ai_review_merge.is_trusted_automation_comment(rcomment) and STALE_CLOSE_MARKER in body:
            continue
        ts = parse_iso8601(str(rcomment.get("created_at") or ""))
        if ts is not None:
            timestamps.append(ts)
    for review in reviews:
        if not isinstance(review, dict):
            continue
        ts = parse_iso8601(str(review.get("submitted_at") or ""))
        if ts is not None:
            timestamps.append(ts)
    for event in timeline_events:
        if not isinstance(event, dict):
            continue
        etype = str(event.get("event") or "").lower()
        if etype in ("head_ref_force_pushed", "reopened", "ready_for_review"):
            ts = parse_iso8601(str(event.get("created_at") or ""))
            if ts is not None:
                timestamps.append(ts)
    if not timestamps:
        return parse_iso8601(str(pr.get("updated_at") or ""))
    return max(timestamps)


def _read_head_commit_timestamp(gh: GitHubMaintenanceClient, pr: dict[str, Any]) -> datetime | None:
    head_sha = str(((pr.get("head") or {}).get("sha")) or "")
    if not ai_review.SHA_RE.match(head_sha):
        return None
    commit = gh.get_commit(head_sha)
    commit_obj = commit.get("commit") if isinstance(commit, dict) else None
    if not isinstance(commit_obj, dict):
        return None
    committer = commit_obj.get("committer") if isinstance(commit_obj.get("committer"), dict) else {}
    author = commit_obj.get("author") if isinstance(commit_obj.get("author"), dict) else {}
    return parse_iso8601(str(committer.get("date") or author.get("date") or ""))


def classify_missed_review_pr(
    pr: dict[str, Any],
    check_runs: list[dict[str, Any]],
    *,
    now: datetime,
    skip_label: str = DEFAULT_SKIP_LABEL,
    retry_cooldown_minutes: int = DEFAULT_RETRY_COOLDOWN_MINUTES,
) -> tuple[str, str]:
    """Classify an open PR for missed-review dispatch or auto-merge backfill.

    Returns `(action, reason)` where `action` is one of:
      - `"skip"`: ineligible (draft, ma-skip, non-open, already in-progress/action_required, or cooling down)
      - `"dispatch_review"`: missing `MA Review` check run on head, or failed/timed-out past cooldown
      - `"backfill_merge"`: latest `MA Review` check run is `success` on head and `auto_merge` is not yet set
    """
    if str(pr.get("state") or "").lower() != "open":
        return "skip", "not open"
    if pr.get("draft"):
        return "skip", "draft PR"
    if skip_label and has_label(pr, skip_label):
        return "skip", f"has '{skip_label}'"
    head_sha = str(((pr.get("head") or {}).get("sha")) or "")
    if not ai_review.SHA_RE.match(head_sha):
        return "skip", "missing valid head SHA"

    matching = [
        cr
        for cr in check_runs
        if isinstance(cr, dict)
        and str(cr.get("name") or "") == CHECK_RUN_NAME
        and (not cr.get("head_sha") or str(cr.get("head_sha")) == head_sha)
    ]
    if not matching:
        return "dispatch_review", f"no '{CHECK_RUN_NAME}' check run on {head_sha[:12]}"

    latest = max(matching, key=ai_review_merge.check_run_recency_key)
    status = str(latest.get("status") or "").lower()
    conclusion = str(latest.get("conclusion") or "").lower()

    if status != "completed":
        return "skip", f"'{CHECK_RUN_NAME}' still {status}"

    if conclusion == "success":
        title = str(pr.get("title") or "").strip()
        if title.startswith("release:"):
            return "skip", "release PR"
        if pr.get("auto_merge") is None:
            return "backfill_merge", f"'{CHECK_RUN_NAME}' passed on {head_sha[:12]} without auto-merge"
        return "skip", "auto-merge already enabled"

    if conclusion in ("action_required", "skipped"):
        return "skip", f"'{CHECK_RUN_NAME}' concluded {conclusion}"

    if conclusion in RETRYABLE_REVIEW_CONCLUSIONS:
        completed = parse_iso8601(str(latest.get("completed_at") or latest.get("started_at") or ""))
        if completed is None:
            return "dispatch_review", f"'{CHECK_RUN_NAME}' concluded {conclusion} (no timestamp)"
        elapsed_min = (now - completed).total_seconds() / 60.0
        if elapsed_min >= retry_cooldown_minutes:
            return (
                "dispatch_review",
                f"'{CHECK_RUN_NAME}' concluded {conclusion} {elapsed_min:.0f}m ago (>= {retry_cooldown_minutes}m cooldown)",
            )
        return (
            "skip",
            f"'{CHECK_RUN_NAME}' concluded {conclusion} {elapsed_min:.0f}m ago (< {retry_cooldown_minutes}m cooldown)",
        )

    return "skip", f"unhandled conclusion {conclusion!r}"


class GitHubMaintenanceClient(ai_review_merge.GitHubMergeClient):
    """GitHub REST client adding PR listing, closing, and workflow dispatch for PR maintenance."""

    def list_open_pulls(self, *, max_pages: int = 20) -> list[dict[str, Any]]:
        out: list[dict[str, Any]] = []
        for page in range(1, max_pages + 1):
            batch = self.rest(
                "GET",
                f"repos/{self.repo}/pulls?state=open&sort=updated&direction=asc&per_page=100&page={page}",
            )
            if not isinstance(batch, list):
                raise MaintenanceError(f"Unexpected pulls list response type on page {page}")
            if not batch:
                return out
            out.extend(item for item in batch if isinstance(item, dict))
            if len(batch) < 100:
                return out
        return out

    def list_issue_timeline_events(self, pr_number: int, *, max_pages: int = 10) -> list[dict[str, Any]]:
        """List PR/issue timeline events (including `head_ref_force_pushed` / `committed`) fail-closed."""
        out: list[dict[str, Any]] = []
        for page in range(1, max_pages + 1):
            batch = self.rest(
                "GET",
                f"repos/{self.repo}/issues/{pr_number}/timeline?per_page=100&page={page}",
            )
            if not isinstance(batch, list):
                raise MaintenanceError(f"Unexpected timeline response type on page {page}")
            if not batch:
                return out
            out.extend(item for item in batch if isinstance(item, dict))
            if len(batch) < 100:
                return out
        probe = self.rest(
            "GET",
            f"repos/{self.repo}/issues/{pr_number}/timeline?per_page=1&page={max_pages * 100 + 1}",
        )
        if isinstance(probe, list) and probe:
            raise MaintenanceError(
                f"PR #{pr_number} timeline events exceed pagination limit ({max_pages * 100}); failing closed"
            )
        return out

    def compare_commits(self, base_sha: str, head_sha: str) -> dict[str, Any]:
        return self.rest(
            "GET",
            f"repos/{self.repo}/compare/{urllib.parse.quote(base_sha, safe='')}...{urllib.parse.quote(head_sha, safe='')}",
        )

    def commit_contains(self, container_head_sha: str, target_head_sha: str) -> bool:
        """Return True iff `target_head_sha` is an ancestor of (or identical to) `container_head_sha`."""
        if container_head_sha == target_head_sha:
            return True
        try:
            cmp_resp = self.compare_commits(target_head_sha, container_head_sha)
        except Exception:  # noqa: BLE001 - unverified continuation does not exempt
            return False
        status = str((cmp_resp.get("status") if isinstance(cmp_resp, dict) else "") or "").lower()
        return status in ("ahead", "identical")

    def close_pull_request(self, pr_number: int) -> dict[str, Any]:
        return self.rest("PATCH", f"repos/{self.repo}/pulls/{pr_number}", body={"state": "closed"})

    def dispatch_workflow(self, workflow_file: str, *, ref: str, inputs: dict[str, str]) -> None:
        self.rest(
            "POST",
            f"repos/{self.repo}/actions/workflows/{urllib.parse.quote(workflow_file, safe='')}/dispatches",
            body={"ref": ref, "inputs": inputs},
        )


def has_stale_close_comment(comments: list[dict[str, Any]]) -> bool:
    for comment in comments:
        if (
            isinstance(comment, dict)
            and ai_review_merge.is_trusted_automation_comment(comment)
            and STALE_CLOSE_MARKER in str(comment.get("body") or "")
        ):
            return True
    return False


def run_stale_cleanup(
    gh: GitHubMaintenanceClient,
    config: MaintenanceConfig,
    open_prs: list[dict[str, Any]],
    *,
    now: datetime,
) -> dict[str, Any]:
    """Identify stale non-draft open PRs without continuations, re-read before and after notice, and close."""
    continuation_targets = find_prs_with_open_continuation(
        open_prs,
        commit_contains_fn=getattr(gh, "commit_contains", None),
    )
    cutoff = now - timedelta(days=config.stale_days)
    candidates: list[int] = []
    listed_head_by_pr: dict[int, str] = {}
    for pr in open_prs:
        pr_num = pr.get("number")
        if not isinstance(pr_num, int):
            continue
        listed_head = str(((pr.get("head") or {}).get("sha")) or "")
        if listed_head:
            listed_head_by_pr[int(pr_num)] = listed_head
        if str(pr.get("state") or "").lower() != "open" or pr.get("draft"):
            continue
        if config.skip_label and has_label(pr, config.skip_label):
            continue
        if pr_num in continuation_targets:
            continue
        # Screen every eligible PR whose creation timestamp is past the stale cutoff (or fallback
        # to updated_at when created_at is absent), so non-substantive edits/labels/bot comments
        # that bump pr.updated_at can never hide an inactive PR from substantive live evaluation.
        created = parse_iso8601(str(pr.get("created_at") or ""))
        updated = parse_iso8601(str(pr.get("updated_at") or ""))
        screen_ts = created if created is not None else updated
        if screen_ts is not None and screen_ts <= cutoff:
            candidates.append(int(pr_num))

    closed: list[int] = []
    rechecked_active: list[int] = []
    errors: list[str] = []

    if candidates and not config.dry_run:
        gh.ensure_label(
            config.stale_label,
            color="cfd3d7",
            description=f"Automatically closed after {config.stale_days} days without substantive progress",
        )

    def _evaluate_live(pr_number: int) -> tuple[dict[str, Any], list[dict[str, Any]], bool, str]:
        live_pr = gh.get_pull_request(pr_number)
        comments = gh.list_issue_comments(pr_number)
        reviews = gh.list_reviews(pr_number)
        review_comments = gh.list_review_comments(pr_number)
        timeline_events = gh.list_issue_timeline_events(pr_number)
        head_commit_at = _read_head_commit_timestamp(gh, live_pr)
        activity_at = latest_substantive_activity(
            live_pr,
            comments=comments,
            reviews=reviews,
            review_comments=review_comments,
            timeline_events=timeline_events,
            head_commit_at=head_commit_at,
        )
        still_stale, reason = is_pr_stale(
            live_pr,
            now=now,
            stale_days=config.stale_days,
            skip_label=config.skip_label,
            continuation_targets=continuation_targets,
            substantive_activity_at=activity_at,
        )
        return live_pr, comments, still_stale, reason

    for pr_number in candidates:
        try:
            # 1) Live re-read before any write (also treat a changed head SHA vs. listing as new commit activity).
            live_pr, comments, still_stale, reason = _evaluate_live(pr_number)
            live_head_sha = str(((live_pr.get("head") or {}).get("sha")) or "")
            listed_head_sha = listed_head_by_pr.get(pr_number, "")
            if not still_stale or (listed_head_sha and live_head_sha and live_head_sha != listed_head_sha):
                log(
                    f"PR #{pr_number} no longer stale on live re-read "
                    f"(stale={still_stale}, head_changed={bool(listed_head_sha and live_head_sha != listed_head_sha)}, "
                    f"reason={reason}); skipping"
                )
                rechecked_active.append(pr_number)
                continue

            initial_head_sha = live_head_sha
            log(f"Closing stale PR #{pr_number}: {reason} (dry_run={config.dry_run})")
            if not config.dry_run:
                if not has_label(live_pr, config.stale_label):
                    gh.add_labels(pr_number, [config.stale_label])
                if not has_stale_close_comment(comments):
                    body = (
                        f"{STALE_CLOSE_MARKER}\n"
                        f"Closing this pull request automatically after {config.stale_days} days without "
                        f"substantive progress (last updated `{live_pr.get('updated_at')}`). "
                        f"Add the `{config.skip_label}` label or reopen with an update whenever you are ready to continue."
                    )
                    gh.create_issue_comment(pr_number, body)
                # 2) Re-read live head and activity immediately before closing so newly arriving work wins.
                final_pr, _final_comments, final_stale, final_reason = _evaluate_live(pr_number)
                final_head_sha = str(((final_pr.get("head") or {}).get("sha")) or "")
                if not final_stale or (initial_head_sha and final_head_sha != initial_head_sha):
                    log(
                        f"PR #{pr_number} received new activity before close "
                        f"(stale={final_stale}, reason={final_reason}); aborting close"
                    )
                    rechecked_active.append(pr_number)
                    continue
                gh.close_pull_request(pr_number)
            closed.append(pr_number)
        except Exception as err:  # noqa: BLE001 - isolate per-PR failures
            msg = f"PR #{pr_number}: {err}"
            log(f"Warning: stale cleanup failed for {msg}", config.token)
            errors.append(msg)

    return {
        "candidates": candidates,
        "closed": closed,
        "rechecked_active": rechecked_active,
        "errors": errors,
    }


def is_missing_required_ci_on_same_repo_head(
    pr: dict[str, Any],
    check_runs: list[dict[str, Any]],
    required_checks: tuple[str, ...],
) -> bool:
    """Return True if a same-repo open PR head has no check run for any configured required CI check."""
    if not required_checks or not ai_review_merge.is_same_repo_pr(pr):
        return False
    head_sha = str(((pr.get("head") or {}).get("sha")) or "")
    present_names = {
        str(cr.get("name") or "")
        for cr in check_runs
        if isinstance(cr, dict) and (not cr.get("head_sha") or str(cr.get("head_sha")) == head_sha)
    }
    return any(req not in present_names for req in required_checks)


def run_missed_review_sweep(
    gh: GitHubMaintenanceClient,
    config: MaintenanceConfig,
    open_prs: list[dict[str, Any]],
    *,
    now: datetime,
    closed_pr_numbers: set[int],
    merge_runner: Callable[..., dict[str, Any]] = ai_review_merge.run_exact_head_merge,
) -> dict[str, Any]:
    """Dispatch `ai-review.yml` / `ci.yml` for PRs missing current-head runs and backfill auto-merge."""
    dispatched: list[int] = []
    dispatched_ci: list[int] = []
    backfilled_merge: list[dict[str, Any]] = []
    skipped_over_budget: list[int] = []
    errors: list[str] = []

    for pr in open_prs:
        pr_number = pr.get("number")
        if not isinstance(pr_number, int) or pr_number in closed_pr_numbers:
            continue
        if pr.get("draft") or (config.skip_label and has_label(pr, config.skip_label)):
            continue
        head_sha = str(((pr.get("head") or {}).get("sha")) or "")
        if not ai_review.SHA_RE.match(head_sha):
            continue

        try:
            check_runs = gh.list_check_runs(head_sha)
            action, reason = classify_missed_review_pr(
                pr,
                check_runs,
                now=now,
                skip_label=config.skip_label,
                retry_cooldown_minutes=config.retry_cooldown_minutes,
            )
            # Recover same-repo PR heads stranded without CI after an async GITHUB_TOKEN update-branch.
            head_ref = str(((pr.get("head") or {}).get("ref")) or "")
            if (
                config.ci_workflow
                and head_ref
                and len(dispatched_ci) < config.max_dispatches
                and is_missing_required_ci_on_same_repo_head(pr, check_runs, config.required_checks)
            ):
                log(
                    f"Dispatching {config.ci_workflow} on '{head_ref}' for PR #{pr_number}: "
                    f"missing required CI check(s) on {head_sha[:12]} (dry_run={config.dry_run})"
                )
                if not config.dry_run:
                    gh.dispatch_workflow(config.ci_workflow, ref=head_ref, inputs={})
                dispatched_ci.append(pr_number)

            if action == "dispatch_review":
                if len(dispatched) >= config.max_dispatches:
                    skipped_over_budget.append(pr_number)
                    continue
                log(f"Dispatching {config.review_workflow} for PR #{pr_number}: {reason} (dry_run={config.dry_run})")
                if not config.dry_run:
                    gh.dispatch_workflow(
                        config.review_workflow,
                        ref=config.default_branch,
                        inputs={"pr_number": str(pr_number)},
                    )
                dispatched.append(pr_number)
            elif action == "backfill_merge" and config.auto_merge_enabled:
                log(f"Backfilling exact-head auto-merge check for PR #{pr_number}: {reason} (dry_run={config.dry_run})")
                merge_cfg = ai_review_merge.MergeConfig(
                    repo=config.repo,
                    pr_number=pr_number,
                    expected_head_sha=head_sha,
                    token=config.token,
                    root=config.root,
                    api_base=config.api_base,
                    skip_label=config.skip_label,
                    required_checks=config.required_checks,
                    repo_kind=config.repo_kind,
                    require_local_gate=config.require_local_gate,
                    enable_auto_merge=True,
                    dry_run=config.dry_run,
                )
                outcome = merge_runner(merge_cfg)
                backfilled_merge.append({"pr": pr_number, "outcome": outcome})
        except Exception as err:  # noqa: BLE001 - isolate per-PR failures
            msg = f"PR #{pr_number}: {err}"
            log(f"Warning: missed-review sweep failed for {msg}", config.token)
            errors.append(msg)

    return {
        "dispatched": dispatched,
        "dispatched_ci": dispatched_ci,
        "skipped_over_budget": skipped_over_budget,
        "backfilled_merge": backfilled_merge,
        "errors": errors,
    }


def ensure_default_branch_post_merge_ci(
    gh: GitHubMaintenanceClient,
    config: MaintenanceConfig,
) -> dict[str, Any]:
    """Ensure the latest default-branch tip has hosted post-merge `ci.yml` with a meaningful diff base."""
    if not config.ci_workflow or not config.required_checks:
        return {"checked": False, "dispatched": False}
    try:
        tip_sha = gh.get_branch_tip_sha(config.default_branch)
        check_runs = gh.list_check_runs(tip_sha)
    except Exception as err:  # noqa: BLE001
        log(f"Warning: could not check post-merge CI on '{config.default_branch}': {err}", config.token)
        return {"checked": False, "dispatched": False, "error": str(err)}
    present = {str(cr.get("name") or "") for cr in check_runs if isinstance(cr, dict)}
    if "CI required" in present:
        return {"checked": True, "tip_sha": tip_sha, "dispatched": False}

    # Resolve the first parent of tip_sha so `lanes=auto` computes a real diff instead of empty `tip...tip`.
    first_parent = ""
    try:
        commit = gh.get_commit(tip_sha)
        parents = commit.get("parents") if isinstance(commit, dict) else None
        if isinstance(parents, list) and parents and isinstance(parents[0], dict):
            candidate = str(parents[0].get("sha") or "")
            if ai_review.SHA_RE.match(candidate) and candidate != tip_sha:
                first_parent = candidate
    except Exception as err:  # noqa: BLE001
        log(f"Warning: could not read parent of {tip_sha[:12]}; falling back to full=true: {err}", config.token)

    ci_inputs: dict[str, str] = (
        {"full": "false", "lanes": "auto", "base": first_parent} if first_parent else {"full": "true"}
    )
    log(
        f"Dispatching post-merge {config.ci_workflow} on '{config.default_branch}' ({tip_sha[:12]}, "
        f"inputs={json.dumps(ci_inputs)}): no 'CI required' check run on tip (dry_run={config.dry_run})"
    )
    if not config.dry_run:
        gh.dispatch_workflow(config.ci_workflow, ref=config.default_branch, inputs=ci_inputs)
    return {"checked": True, "tip_sha": tip_sha, "dispatched": True, "inputs": ci_inputs}


def run_maintenance(
    config: MaintenanceConfig,
    *,
    now: datetime | None = None,
    gh_factory: Callable[..., GitHubMaintenanceClient] = GitHubMaintenanceClient,
    merge_runner: Callable[..., dict[str, Any]] = ai_review_merge.run_exact_head_merge,
) -> dict[str, Any]:
    current_time = now or datetime.now(timezone.utc)
    gh = gh_factory(config.repo, config.token, api_base=config.api_base)
    open_prs = gh.list_open_pulls()
    log(f"Scanned {len(open_prs)} open PR(s) in {config.repo} (dry_run={config.dry_run})")

    stale_summary = run_stale_cleanup(gh, config, open_prs, now=current_time)
    sweep_summary = run_missed_review_sweep(
        gh,
        config,
        open_prs,
        now=current_time,
        closed_pr_numbers=set(stale_summary["closed"]),
        merge_runner=merge_runner,
    )
    main_ci_summary = ensure_default_branch_post_merge_ci(gh, config)
    summary = {
        "repo": config.repo,
        "dry_run": config.dry_run,
        "open_prs_scanned": len(open_prs),
        "stale": stale_summary,
        "sweep": sweep_summary,
        "main_ci": main_ci_summary,
    }
    log(f"Maintenance summary: {json.dumps(summary)}")
    return summary


def load_config_from_env(argv: list[str] | None = None) -> MaintenanceConfig:
    parser = argparse.ArgumentParser(description="Run scheduled stale PR cleanup and missed AI Review sweep.")
    parser.add_argument("--repo", default=os.environ.get("GITHUB_REPOSITORY", ""), help="owner/repo")
    parser.add_argument("--default-branch", default=os.environ.get("DEFAULT_BRANCH", "main"))
    parser.add_argument("--root", default=str(Path(__file__).resolve().parents[2]))
    parser.add_argument(
        "--stale-days",
        type=int,
        default=int(os.environ.get("STALE_DAYS", str(DEFAULT_STALE_DAYS)) or str(DEFAULT_STALE_DAYS)),
    )
    parser.add_argument(
        "--max-dispatches",
        type=int,
        default=int(
            os.environ.get("PR_MAINTENANCE_MAX_DISPATCHES", str(DEFAULT_MAX_DISPATCHES))
            or str(DEFAULT_MAX_DISPATCHES)
        ),
    )
    parser.add_argument(
        "--retry-cooldown-minutes",
        type=int,
        default=int(
            os.environ.get("PR_MAINTENANCE_RETRY_COOLDOWN_MINUTES", str(DEFAULT_RETRY_COOLDOWN_MINUTES))
            or str(DEFAULT_RETRY_COOLDOWN_MINUTES)
        ),
    )
    parser.add_argument(
        "--required-checks",
        default=os.environ.get("AI_REVIEW_REQUIRED_CHECKS", ai_review_merge.REQUIRED_CHECK_DEFAULT),
    )
    parser.add_argument(
        "--repo-kind",
        choices=("auto", "persona", "generic"),
        default=os.environ.get("AI_REVIEW_REPO_KIND", "auto"),
    )
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args(argv)

    repo = args.repo.strip()
    if not repo:
        raise MaintenanceError("--repo (or GITHUB_REPOSITORY) is required")
    token = os.environ.get("GITHUB_TOKEN", "").strip() or os.environ.get("GH_TOKEN", "").strip()
    if not token:
        raise MaintenanceError("GITHUB_TOKEN is required for PR maintenance")
    if args.stale_days < 1:
        raise MaintenanceError("--stale-days must be >= 1")
    if args.max_dispatches < 0:
        raise MaintenanceError("--max-dispatches must be >= 0")

    root_path = Path(args.root).resolve()
    dry_run_env = os.environ.get("DRY_RUN", "").strip().lower() in ("1", "true", "yes")
    auto_merge_enabled = os.environ.get("AI_REVIEW_AUTO_MERGE_ENABLED", "").strip().lower() == "true"
    require_local_gate = ai_review_merge.resolve_require_local_gate(
        repo=repo,
        repo_kind=args.repo_kind,
        root=root_path,
        env_value=os.environ.get("AI_REVIEW_REQUIRE_LOCAL_GATE"),
    )

    return MaintenanceConfig(
        repo=repo,
        token=token,
        root=root_path,
        api_base=os.environ.get("GITHUB_API_URL", "https://api.github.com").strip(),
        default_branch=args.default_branch.strip() or "main",
        stale_days=args.stale_days,
        stale_label=os.environ.get("STALE_LABEL", DEFAULT_STALE_LABEL).strip() or DEFAULT_STALE_LABEL,
        skip_label=os.environ.get("MA_REVIEW_SKIP_LABEL", DEFAULT_SKIP_LABEL).strip(),
        review_workflow=os.environ.get("AI_REVIEW_WORKFLOW", DEFAULT_REVIEW_WORKFLOW).strip() or DEFAULT_REVIEW_WORKFLOW,
        max_dispatches=args.max_dispatches,
        retry_cooldown_minutes=args.retry_cooldown_minutes,
        auto_merge_enabled=auto_merge_enabled,
        require_local_gate=require_local_gate,
        required_checks=ai_review_merge._parse_required_checks(args.required_checks),
        repo_kind=args.repo_kind,
        dry_run=args.dry_run or dry_run_env,
    )


def main(argv: list[str] | None = None) -> int:
    try:
        config = load_config_from_env(argv)
        run_maintenance(config)
        return 0
    except (MaintenanceError, ai_review_merge.MergeGateError, ai_review.ReviewError) as err:
        print(f"[pr-maintenance] ERROR: {err}", file=sys.stderr, flush=True)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
