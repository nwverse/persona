#!/usr/bin/env python3
"""Exact-head auto-merge and trusted gate evaluator for CI AI Review (#53194).

Security boundary:
- Runs exclusively from the repository's trusted default branch on the CI runner.
- Never checks out or executes untrusted PR code/scripts/hooks; all repository gates
  (`privacy_check.py`, `changed_ratchets.py`, and optional `merge_wire_types.py`) are
  executed from the trusted default-branch checkout against fetched immutable Git objects.
- Never uses admin merge, never modifies rulesets, and never force-pushes.
- Performs GitHub write operations (update-branch, squash merge, enablePullRequestAutoMerge,
  labels, conflict notice comments) using a short-lived repository-scoped `GITHUB_TOKEN`
  (or explicit token), separate from the Ark MA sandbox which receives zero GitHub tokens.
"""

from __future__ import annotations

import argparse
from dataclasses import dataclass
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time
from typing import Any, Callable
import urllib.parse

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ai_review  # noqa: E402

CONFLICT_MARKER_PREFIX = "<!-- personaside-bot:conflict head="
MA_MERGED_LABEL = "ma-merged"
DEFAULT_SKIP_LABEL = ai_review.DEFAULT_SKIP_LABEL
CHECK_RUN_NAME = ai_review.CHECK_RUN_NAME
TRUSTED_AUTOMATION_LOGINS = frozenset(
    {
        "github-actions",
        "github-actions[bot]",
        "personaside-bot",
        "personaside-bot[bot]",
    }
)
REQUIRED_CHECK_DEFAULT = "CI required"
LOCAL_GATE_CONTEXT = "persona/local-gate"
LOCAL_GATE_WRITER_PERMISSIONS = frozenset({"write", "maintain", "admin"})
LOCAL_GATE_BASE_RE = re.compile(r"^BASE=([0-9a-fA-F]{40})\s+NEW_FAILURES=0$")
EXTENSIONS_PUBLISH_PREFIXES = (
    "extensions/",
    "pluginkit/",
    "scripts/extensions/",
)
EXTENSIONS_PUBLISH_EXACT = frozenset(
    {
        "catalog/l10n.json",
        ".github/workflows/extensions-publish.yml",
    }
)
SHA_RE = ai_review.SHA_RE
REPO_RE = ai_review.REPO_RE

# Keep issue-link detection aligned with scripts/operations/pr_watch_merge.py and scripts/hooks/pr_text_check.py.
_FENCE_RE = re.compile(r"^[ \t>]*(`{3,}|~{3,})(.*)$")
_INLINE_CODE_RE = re.compile(r"(?<!`)(`+)(?!`)((?:(?!\n[ \t]*\n)[\s\S])*?[^`])\1(?!`)")
_HTML_COMMENT_RE = re.compile(r"<!--[\s\S]*?-->")


class MergeGateError(RuntimeError):
    """Operational error while checking or executing exact-head auto-merge."""


@dataclass(frozen=True)
class MergeConfig:
    repo: str
    pr_number: int
    expected_head_sha: str
    token: str
    root: Path
    api_base: str = "https://api.github.com"
    skip_label: str = DEFAULT_SKIP_LABEL
    required_checks: tuple[str, ...] = (REQUIRED_CHECK_DEFAULT,)
    merged_label: str = MA_MERGED_LABEL
    repo_kind: str = "auto"  # "auto" | "persona" | "generic"
    require_local_gate: bool = False
    review_workflow: str = "ai-review.yml"
    ci_workflow: str = "ci.yml"
    extensions_publish_workflow: str = "extensions-publish.yml"
    enable_auto_merge: bool = True
    dry_run: bool = False


def log(message: str, *secrets_to_mask: str) -> None:
    safe = ai_review.redact_secrets(message, secrets_to_mask)
    print(f"[ai-review-merge] {safe}", flush=True)


def linked_issue_numbers(body: str, repo: str) -> list[int]:
    """Return sorted issue numbers linked in `body` for `repo` (ignoring code blocks/spans/HTML comments)."""
    kept: list[str] = []
    fence: str | None = None
    for line in (body or "").splitlines():
        match = _FENCE_RE.match(line)
        if fence is not None:
            if (
                match
                and match.group(1)[0] == fence[0]
                and len(match.group(1)) >= len(fence)
                and not match.group(2).strip()
            ):
                fence = None
            continue
        if match and not (match.group(1)[0] == "`" and "`" in match.group(2)):
            fence = match.group(1)
            continue
        kept.append(line)
    text = _HTML_COMMENT_RE.sub(" ", "\n".join(kept))
    text = _INLINE_CODE_RE.sub(" ", text)
    owner, name = repo.split("/", 1)
    own = re.escape(owner) + "/" + re.escape(name)
    keyword = re.compile(
        r"\b(?:fix(?:e[sd])?|close[sd]?|resolve[sd]?|refs?)(?::\s*|\s+)(?:" + own + r")?#(\d+)\b",
        re.IGNORECASE,
    )
    link = re.compile(r"\bhttps?://(?:www\.)?github\.com/" + own + r"/issues/(\d+)\b", re.IGNORECASE)
    found = {int(m.group(1)) for m in keyword.finditer(text)} | {int(m.group(1)) for m in link.finditer(text)}
    return sorted(found)


def is_bot_pr(pr: dict[str, Any]) -> bool:
    user = pr.get("user") if isinstance(pr.get("user"), dict) else {}
    user_type = str(user.get("type") or "").lower()
    login = str(user.get("login") or "").lower()
    return user_type == "bot" or login.endswith("[bot]")


def build_squash_message(pr: dict[str, Any]) -> tuple[str, str, str]:
    """Return `(commit_headline, commit_body, full_message)` for the exact PR snapshot."""
    number = pr.get("number")
    title = str(pr.get("title") or "").strip()
    body = str(pr.get("body") or "")
    headline = f"{title} (#{number})"
    full = f"{headline}\n\n{body}" if body else headline
    return headline, body, full


def conflict_marker(head_sha: str) -> str:
    return f"{CONFLICT_MARKER_PREFIX}{head_sha} -->"


def is_trusted_automation_comment(comment: dict[str, Any]) -> bool:
    """Return True only when the comment was authored by our trusted workflow/bot automation account."""
    user = comment.get("user") if isinstance(comment.get("user"), dict) else {}
    login = str(user.get("login") or "").lower()
    return login in TRUSTED_AUTOMATION_LOGINS


def has_conflict_comment_for_head(comments: list[dict[str, Any]], head_sha: str) -> bool:
    marker = conflict_marker(head_sha)
    for comment in comments:
        if not isinstance(comment, dict):
            continue
        if is_trusted_automation_comment(comment) and marker in str(comment.get("body") or ""):
            return True
    return False


def has_unresolved_changes_requested(reviews: list[dict[str, Any]], head_sha: str) -> bool:
    """Return True if any reviewer's latest state-bearing review is CHANGES_REQUESTED (especially on current head).

    GitHub treats each reviewer's most recent APPROVED / CHANGES_REQUESTED / DISMISSED review
    as authoritative. We fail closed whenever any reviewer's latest state-bearing review is
    CHANGES_REQUESTED (whether filed on the current head or left unresolved across pushes).
    """
    latest_by_reviewer: dict[str, tuple[str, str]] = {}
    for review in reviews:
        if not isinstance(review, dict):
            continue
        login = str(((review.get("user") or {}).get("login")) or "").lower()
        if not login:
            continue
        state = str(review.get("state") or "").upper()
        commit_id = str(review.get("commit_id") or "")
        if state in ("APPROVED", "CHANGES_REQUESTED", "DISMISSED"):
            latest_by_reviewer[login] = (state, commit_id)
    for state, _commit_id in latest_by_reviewer.values():
        if state == "CHANGES_REQUESTED":
            return True
    return False


def check_run_recency_key(cr: dict[str, Any]) -> tuple[int, str, str]:
    """Order check runs so newer in-progress/queued reruns always supersede older completed runs."""
    return (
        int(cr.get("id") or 0),
        str(cr.get("started_at") or ""),
        str(cr.get("completed_at") or ""),
    )


def evaluate_ma_review_check(check_runs: list[dict[str, Any]], head_sha: str) -> tuple[bool, str]:
    """Verify the latest `MA Review` check run on `head_sha` completed with conclusion `success`."""
    matching = [
        cr
        for cr in check_runs
        if isinstance(cr, dict)
        and str(cr.get("name") or "") == CHECK_RUN_NAME
        and (not cr.get("head_sha") or str(cr.get("head_sha")) == head_sha)
    ]
    if not matching:
        return False, f"no '{CHECK_RUN_NAME}' check run found on {head_sha[:12]}"
    latest = max(matching, key=check_run_recency_key)
    status = str(latest.get("status") or "").lower()
    conclusion = str(latest.get("conclusion") or "").lower()
    if status == "completed" and conclusion == "success":
        return True, "MA Review succeeded"
    return False, f"latest '{CHECK_RUN_NAME}' check run is status={status!r}, conclusion={conclusion!r}"


def classify_required_checks(
    check_runs: list[dict[str, Any]],
    commit_statuses: list[dict[str, Any]],
    required_names: tuple[str, ...],
) -> tuple[str, dict[str, str]]:
    """Classify required checks into `'green'`, `'pending'`, or `'failed'`.

    Inspects both Check Runs and Commit Statuses (latest entry per name).
    If a required check is absent, it is treated as `'pending'` (so native auto-merge can wait for it).
    """
    if not required_names:
        return "green", {}

    latest_checks: dict[str, tuple[str, str]] = {}
    for cr in sorted(
        (c for c in check_runs if isinstance(c, dict)),
        key=check_run_recency_key,
    ):
        name = str(cr.get("name") or "")
        if not name:
            continue
        status = str(cr.get("status") or "").lower()
        conclusion = str(cr.get("conclusion") or "").lower()
        latest_checks[name] = (status, conclusion)

    latest_statuses: dict[str, str] = {}
    for st in commit_statuses:
        if not isinstance(st, dict):
            continue
        ctx = str(st.get("context") or "")
        state = str(st.get("state") or "").lower()
        if ctx and ctx not in latest_statuses:
            # Combined status API returns newest first; first seen wins.
            latest_statuses[ctx] = state

    details: dict[str, str] = {}
    any_pending = False
    for name in required_names:
        if name in latest_checks:
            status, conclusion = latest_checks[name]
            if status != "completed":
                details[name] = f"pending ({status})"
                any_pending = True
            elif conclusion in ("success", "neutral", "skipped"):
                details[name] = f"green ({conclusion})"
            else:
                details[name] = f"failed ({conclusion or 'unknown'})"
                return "failed", details
        elif name in latest_statuses:
            st_state = latest_statuses[name]
            if st_state == "success":
                details[name] = "green (status:success)"
            elif st_state == "pending":
                details[name] = "pending (status:pending)"
                any_pending = True
            else:
                details[name] = f"failed (status:{st_state})"
                return "failed", details
        else:
            details[name] = "pending (not reported yet)"
            any_pending = True

    return ("pending" if any_pending else "green"), details


class GitHubMergeClient:
    """Repository-scoped GitHub REST + GraphQL client for exact-head merge operations."""

    def __init__(
        self,
        repo: str,
        token: str,
        *,
        api_base: str = "https://api.github.com",
        request_fn: Callable[..., tuple[int, Any]] = ai_review.http_request,
    ):
        if not REPO_RE.match(repo):
            raise MergeGateError(f"Invalid repository name: {repo!r}")
        self.repo = repo
        self.owner, self.name = repo.split("/", 1)
        self._token = token
        self.api_base = api_base.rstrip("/")
        self._request = request_fn

    @property
    def token(self) -> str:
        return self._token

    def _headers(self) -> dict[str, str]:
        return {
            "Authorization": f"Bearer {self._token}",
            "Accept": "application/vnd.github+json",
            "X-GitHub-Api-Version": "2022-11-28",
            "User-Agent": "personaside-bot-ai-review-merge",
        }

    def rest(
        self,
        method: str,
        path: str,
        *,
        body: dict[str, Any] | None = None,
        timeout: float = 60.0,
        allow_retry: bool = False,
    ) -> Any:
        url = f"{self.api_base}/{path.lstrip('/')}"
        try:
            _, data = self._request(
                method,
                url,
                headers=self._headers(),
                body=body,
                timeout=timeout,
                allow_retry=allow_retry,
                secrets_to_mask=(self._token,),
            )
            return data
        except ai_review.ReviewError as err:
            raise MergeGateError(str(err)) from None

    def graphql(self, query: str, variables: dict[str, Any], *, allow_retry: bool = False) -> dict[str, Any]:
        data = self.rest("POST", "graphql", body={"query": query, "variables": variables}, allow_retry=allow_retry)
        if isinstance(data, dict) and data.get("errors"):
            raise MergeGateError(f"GitHub GraphQL error: {json.dumps(data['errors'])[:400]}")
        return data.get("data") or {}

    def get_pull_request(self, pr_number: int) -> dict[str, Any]:
        return self.rest("GET", f"repos/{self.repo}/pulls/{pr_number}")

    def get_branch_tip_sha(self, branch: str) -> str:
        """Read the live target branch tip SHA from GitHub (`GET /git/ref/heads/<branch>`)."""
        resp = self.rest("GET", f"repos/{self.repo}/git/ref/heads/{urllib.parse.quote(branch, safe='/')}")
        sha = str(((resp.get("object") if isinstance(resp, dict) else None) or {}).get("sha") or "")
        if not SHA_RE.match(sha):
            raise MergeGateError(f"Could not resolve live tip SHA for branch {branch!r}")
        return sha

    def list_reviews(self, pr_number: int, *, max_pages: int = 20) -> list[dict[str, Any]]:
        out: list[dict[str, Any]] = []
        for page in range(1, max_pages + 1):
            batch = self.rest("GET", f"repos/{self.repo}/pulls/{pr_number}/reviews?per_page=100&page={page}")
            if not isinstance(batch, list):
                raise MergeGateError(f"Unexpected reviews response type on page {page}")
            if not batch:
                return out
            out.extend(item for item in batch if isinstance(item, dict))
            if len(batch) < 100:
                return out
        probe = self.rest("GET", f"repos/{self.repo}/pulls/{pr_number}/reviews?per_page=1&page={max_pages * 100 + 1}")
        if isinstance(probe, list) and probe:
            raise MergeGateError(
                f"PR #{pr_number} reviews exceed pagination limit ({max_pages * 100}); failing closed"
            )
        return out

    def list_check_runs(self, head_sha: str, *, max_pages: int = 10) -> list[dict[str, Any]]:
        out: list[dict[str, Any]] = []
        for page in range(1, max_pages + 1):
            resp = self.rest(
                "GET",
                f"repos/{self.repo}/commits/{urllib.parse.quote(head_sha, safe='')}/check-runs?per_page=100&page={page}",
            )
            batch = resp.get("check_runs") if isinstance(resp, dict) else None
            if not isinstance(batch, list):
                raise MergeGateError(f"Unexpected check-runs response on page {page}")
            out.extend(item for item in batch if isinstance(item, dict))
            if len(batch) < 100:
                return out
        return out

    def list_commit_statuses(self, head_sha: str) -> list[dict[str, Any]]:
        resp = self.rest(
            "GET",
            f"repos/{self.repo}/commits/{urllib.parse.quote(head_sha, safe='')}/status",
        )
        statuses = resp.get("statuses") if isinstance(resp, dict) else None
        return [item for item in statuses if isinstance(item, dict)] if isinstance(statuses, list) else []

    def get_commit(self, sha: str) -> dict[str, Any]:
        return self.rest("GET", f"repos/{self.repo}/commits/{urllib.parse.quote(sha, safe='')}")

    def list_review_comments(self, pr_number: int, *, max_pages: int = 10) -> list[dict[str, Any]]:
        """List inline PR review comments (including thread replies) with fail-closed truncation check."""
        out: list[dict[str, Any]] = []
        for page in range(1, max_pages + 1):
            batch = self.rest("GET", f"repos/{self.repo}/pulls/{pr_number}/comments?per_page=100&page={page}")
            if not isinstance(batch, list):
                raise MergeGateError(f"Unexpected review comments response on page {page}")
            if not batch:
                return out
            out.extend(item for item in batch if isinstance(item, dict))
            if len(batch) < 100:
                return out
        probe = self.rest(
            "GET", f"repos/{self.repo}/pulls/{pr_number}/comments?per_page=1&page={max_pages * 100 + 1}"
        )
        if isinstance(probe, list) and probe:
            raise MergeGateError(
                f"PR #{pr_number} inline review comments exceed pagination limit ({max_pages * 100}); failing closed"
            )
        return out

    def list_issue_comments(self, pr_number: int, *, max_pages: int = 10) -> list[dict[str, Any]]:
        out: list[dict[str, Any]] = []
        for page in range(1, max_pages + 1):
            batch = self.rest("GET", f"repos/{self.repo}/issues/{pr_number}/comments?per_page=100&page={page}")
            if not isinstance(batch, list):
                raise MergeGateError(f"Unexpected issue comments response on page {page}")
            if not batch:
                return out
            out.extend(item for item in batch if isinstance(item, dict))
            if len(batch) < 100:
                return out
        probe = self.rest(
            "GET", f"repos/{self.repo}/issues/{pr_number}/comments?per_page=1&page={max_pages * 100 + 1}"
        )
        if isinstance(probe, list) and probe:
            raise MergeGateError(
                f"PR #{pr_number} issue comments exceed pagination limit ({max_pages * 100}); failing closed"
            )
        return out

    def create_issue_comment(self, pr_number: int, body: str) -> dict[str, Any]:
        return self.rest("POST", f"repos/{self.repo}/issues/{pr_number}/comments", body={"body": body})

    def ensure_label(self, name: str, *, color: str = "0e8a16", description: str = "") -> None:
        try:
            self.rest("GET", f"repos/{self.repo}/labels/{urllib.parse.quote(name, safe='')}")
            return
        except MergeGateError as err:
            if "HTTP 404" not in str(err):
                log(f"Warning: could not check label {name!r}: {err}")
                return
        try:
            self.rest(
                "POST",
                f"repos/{self.repo}/labels",
                body={"name": name, "color": color, "description": description},
            )
        except MergeGateError as err:
            if "422" not in str(err):
                log(f"Warning: could not create label {name!r}: {err}")

    def add_labels(self, pr_number: int, labels: list[str]) -> None:
        self.rest("POST", f"repos/{self.repo}/issues/{pr_number}/labels", body={"labels": labels})

    def get_branch_required_check_contexts(self, branch: str) -> set[str] | None:
        """Return required status check contexts enforced by GitHub branch rulesets, or None if unreadable."""
        try:
            rules = self.rest("GET", f"repos/{self.repo}/rules/branches/{urllib.parse.quote(branch, safe='')}")
        except MergeGateError as err:
            log(f"Warning: unable to read branch rules for {branch!r}: {err}")
            return None
        if not isinstance(rules, list):
            return None
        contexts: set[str] = set()
        for rule in rules:
            if not isinstance(rule, dict) or rule.get("type") != "required_status_checks":
                continue
            params = rule.get("parameters") if isinstance(rule.get("parameters"), dict) else {}
            for item in params.get("required_status_checks") or []:
                if isinstance(item, dict) and item.get("context"):
                    contexts.add(str(item["context"]))
        return contexts

    def list_commit_statuses_detailed(self, head_sha: str, *, max_pages: int = 5) -> list[dict[str, Any]]:
        """Return raw commit statuses (newest first) including creator metadata."""
        out: list[dict[str, Any]] = []
        for page in range(1, max_pages + 1):
            batch = self.rest(
                "GET",
                f"repos/{self.repo}/commits/{urllib.parse.quote(head_sha, safe='')}/statuses?per_page=100&page={page}",
            )
            if not isinstance(batch, list):
                return out
            if not batch:
                return out
            out.extend(item for item in batch if isinstance(item, dict))
            if len(batch) < 100:
                return out
        return out

    def get_collaborator_permission(self, username: str) -> str:
        resp = self.rest(
            "GET",
            f"repos/{self.repo}/collaborators/{urllib.parse.quote(username, safe='')}/permission",
        )
        return str((resp.get("permission") if isinstance(resp, dict) else "") or "").lower()

    def list_pull_files(self, pr_number: int, *, max_pages: int = 10) -> list[str]:
        paths: list[str] = []
        for page in range(1, max_pages + 1):
            batch = self.rest("GET", f"repos/{self.repo}/pulls/{pr_number}/files?per_page=100&page={page}")
            if not isinstance(batch, list) or not batch:
                return paths
            for item in batch:
                if isinstance(item, dict) and item.get("filename"):
                    paths.append(str(item["filename"]))
            if len(batch) < 100:
                return paths
        return paths

    def dispatch_workflow(self, workflow_file: str, *, ref: str, inputs: dict[str, Any] | None = None) -> None:
        self.rest(
            "POST",
            f"repos/{self.repo}/actions/workflows/{urllib.parse.quote(workflow_file, safe='')}/dispatches",
            body={"ref": ref, "inputs": inputs or {}},
        )

    def update_branch(self, pr_number: int, expected_head_sha: str) -> dict[str, Any]:
        return self.rest(
            "PUT",
            f"repos/{self.repo}/pulls/{pr_number}/update-branch",
            body={"expected_head_sha": expected_head_sha},
        )

    def squash_merge(
        self,
        pr_number: int,
        *,
        head_sha: str,
        commit_title: str,
        commit_message: str,
    ) -> dict[str, Any]:
        return self.rest(
            "PUT",
            f"repos/{self.repo}/pulls/{pr_number}/merge",
            body={
                "sha": head_sha,
                "merge_method": "squash",
                "commit_title": commit_title,
                "commit_message": commit_message,
            },
        )

    def disable_pull_request_auto_merge(self, pull_request_node_id: str) -> dict[str, Any]:
        mutation = """
        mutation($prId: ID!) {
          disablePullRequestAutoMerge(input: {pullRequestId: $prId}) {
            pullRequest {
              number
              autoMergeRequest {
                enabledAt
              }
            }
          }
        }
        """
        return self.graphql(mutation, {"prId": pull_request_node_id})

    def enable_pull_request_auto_merge(
        self,
        pull_request_node_id: str,
        *,
        expected_head_oid: str,
        commit_headline: str,
        commit_body: str,
    ) -> dict[str, Any]:
        mutation = """
        mutation($prId: ID!, $headOid: GitObjectID!, $headline: String!, $body: String!) {
          enablePullRequestAutoMerge(
            input: {
              pullRequestId: $prId
              mergeMethod: SQUASH
              expectedHeadOid: $headOid
              commitHeadline: $headline
              commitBody: $body
            }
          ) {
            pullRequest {
              number
              autoMergeRequest {
                enabledAt
                mergeMethod
              }
            }
          }
        }
        """
        return self.graphql(
            mutation,
            {
                "prId": pull_request_node_id,
                "headOid": expected_head_oid,
                "headline": commit_headline,
                "body": commit_body,
            },
        )


def fetch_pr_objects_for_gates(
    root: Path,
    *,
    repo: str,
    pr_number: int,
    base_branch: str,
    expected_head_sha: str,
    token: str = "",
    remote_url: str | None = None,
) -> tuple[str, str]:
    """Fetch immutable base and PR head Git objects into private refs without checking out PR files.

    Returns `(fetched_base_sha, fetched_head_sha)` and raises `MergeGateError` if the fetched PR
    head does not exactly match `expected_head_sha`.
    """
    source = remote_url or f"https://github.com/{repo}.git"
    base_ref = f"refs/ai-review-merge/{pr_number}/base"
    head_ref = f"refs/ai-review-merge/{pr_number}/head"

    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env["GIT_TERMINAL_PROMPT"] = "0"
    secrets_to_mask: tuple[str, ...] = ()
    if token and remote_url is None:
        import base64

        basic = base64.b64encode(f"x-access-token:{token}".encode("utf-8")).decode("ascii")
        env["GIT_CONFIG_COUNT"] = "1"
        env["GIT_CONFIG_KEY_0"] = "http.extraheader"
        env["GIT_CONFIG_VALUE_0"] = f"AUTHORIZATION: basic {basic}"
        secrets_to_mask = (token, basic)

    def run_git(*args: str) -> str:
        proc = subprocess.run(
            ["git", "-c", "core.hooksPath=/dev/null", "-C", str(root), *args],
            env=env,
            capture_output=True,
            text=True,
            timeout=180,
        )
        if proc.returncode != 0:
            err = ai_review.redact_secrets((proc.stderr or proc.stdout)[:400], secrets_to_mask)
            raise MergeGateError(f"git {args[0]} failed while fetching PR objects: {err}")
        return proc.stdout.strip()

    # Fetch base branch and PR head with enough commit history to compute merge-base and diffs.
    # If the runner checked out the default branch with `fetch-depth: 1`, deepen/unshallow the
    # fetched commit graph (blobless) so `git merge-base` succeeds even when `main` has advanced.
    is_shallow = run_git("rev-parse", "--is-shallow-repository") == "true"
    fetch_cmd = [
        "fetch",
        "-q",
        "--no-tags",
        "--filter=blob:none",
    ]
    if is_shallow:
        fetch_cmd.append("--unshallow")
    fetch_cmd.extend(
        [
            source,
            f"+refs/heads/{base_branch}:{base_ref}",
            f"+refs/pull/{pr_number}/head:{head_ref}",
        ]
    )
    try:
        run_git(*fetch_cmd)
    except MergeGateError:
        if is_shallow:
            # Fallback if remote/shallow boundary does not accept --unshallow with explicit refspecs.
            run_git(
                "fetch",
                "-q",
                "--no-tags",
                "--deepen=200",
                source,
                f"+refs/heads/{base_branch}:{base_ref}",
                f"+refs/pull/{pr_number}/head:{head_ref}",
            )
        else:
            raise
    fetched_base = run_git("rev-parse", base_ref)
    fetched_head = run_git("rev-parse", head_ref)
    if not SHA_RE.match(fetched_base) or not SHA_RE.match(fetched_head):
        raise MergeGateError("Fetched base/head refs did not resolve to full 40-char SHAs")
    if fetched_head != expected_head_sha:
        raise MergeGateError(
            f"PR #{pr_number} head moved while fetching objects "
            f"(expected {expected_head_sha[:12]}, got {fetched_head[:12]})"
        )
    # Verify merge-base is reachable; if still shallow, deepen incrementally until reachable.
    for depth_step in (500, 2000):
        mb_proc = subprocess.run(
            ["git", "-c", "core.hooksPath=/dev/null", "-C", str(root), "merge-base", fetched_base, fetched_head],
            env=env,
            capture_output=True,
            text=True,
            timeout=60,
        )
        if mb_proc.returncode == 0 and SHA_RE.match(mb_proc.stdout.strip()):
            break
        run_git(
            "fetch",
            "-q",
            "--no-tags",
            f"--deepen={depth_step}",
            source,
            f"+refs/heads/{base_branch}:{base_ref}",
            f"+refs/pull/{pr_number}/head:{head_ref}",
        )
    return fetched_base, fetched_head


def _sanitize_gate_env(root: Path, base_env: dict[str, str] | None = None) -> dict[str, str]:
    """Build a credential-free subprocess environment for running repository gate scripts.

    Strips GitHub tokens, Actions runtime tokens, private keys, and cloud/model credentials so
    even a gate that inspects a merged worktree can never read a write-scoped token.
    """
    source = os.environ if base_env is None else base_env
    sensitive_exact = frozenset(
        {
            "GITHUB_TOKEN",
            "GH_TOKEN",
            "ACTIONS_RUNTIME_TOKEN",
            "ACTIONS_ID_TOKEN_REQUEST_TOKEN",
            "ACTIONS_CACHE_SERVICE_V2",
            "PERSONASIDE_BOT_PRIVATE_KEY",
            "MA_REVIEW_ARK_API_KEY",
            "MA_REVIEW_BYOK_MODEL_KEY",
        }
    )
    sensitive_substrings = ("TOKEN", "SECRET", "PRIVATE_KEY", "API_KEY", "PASSWORD", "CREDENTIAL", "AUTH")
    cleaned: dict[str, str] = {}
    for key, value in source.items():
        upper = key.upper()
        if upper in sensitive_exact:
            continue
        if any(sub in upper for sub in sensitive_substrings) and upper not in ("PYTHONUTF8",):
            continue
        cleaned[key] = value
    cleaned["PYTHONUTF8"] = "1"
    cleaned["PERSONA_PRIVACY_ROOT"] = str(Path(root).resolve())
    return cleaned


def run_trusted_public_gates(
    root: Path,
    *,
    base_sha: str,
    head_sha: str,
    squash_message: str,
    repo: str = "",
    pr_title: str = "",
    pr_body: str = "",
    is_bot: bool = False,
    repo_kind: str = "auto",
    run_cmd: Callable[..., subprocess.CompletedProcess[str]] = subprocess.run,
    which_fn: Callable[[str], str | None] = shutil.which,
) -> tuple[bool, list[str]]:
    """Run trusted default-branch repository gates in a credential-free child environment.

    Adapts gracefully across repositories (such as `nwverse/persona-extensions`) by running each
    optional script only when present in the trusted checkout. In `persona` mode (or when a
    script exists on disk), failures fail closed.
    """
    failures: list[str] = []
    root = Path(root).resolve()
    base_env = _sanitize_gate_env(root)

    with tempfile.TemporaryDirectory(prefix="ai-review-merge-gates-") as tmp:
        msg_path = Path(tmp) / "squash-message.txt"
        msg_path.write_text(squash_message, encoding="utf-8")

        text_check_script = root / "scripts" / "hooks" / "pr_text_check.py"
        if text_check_script.is_file() and repo:
            title_path = Path(tmp) / "pr-title.txt"
            body_path = Path(tmp) / "pr-body.txt"
            title_path.write_text(pr_title, encoding="utf-8")
            body_path.write_text(pr_body, encoding="utf-8")
            text_cmd = [
                sys.executable,
                "-I",
                "-B",
                str(text_check_script),
                "--repo",
                repo,
                "--title-file",
                str(title_path),
                "--body-file",
                str(body_path),
            ]
            if is_bot:
                text_cmd.append("--bot")
            if pr_title.strip().startswith("release:"):
                text_cmd.append("--release")
            proc = run_cmd(
                text_cmd,
                cwd=str(root),
                env=base_env,
                capture_output=True,
                text=True,
                timeout=60,
            )
            if proc.returncode != 0:
                detail = (proc.stderr or proc.stdout).strip()[-1000:]
                failures.append(f"pr_text_check failed (exit {proc.returncode}): {detail}")
        elif repo_kind == "persona" and repo:
            failures.append("pr_text_check script missing in trusted persona checkout")

        privacy_script = root / "scripts" / "privacy_check.py"
        if privacy_script.is_file():
            proc = run_cmd(
                [
                    sys.executable,
                    "-I",
                    "-B",
                    str(privacy_script),
                    "--range",
                    f"{base_sha}..{head_sha}",
                    "--message",
                    str(msg_path),
                ],
                cwd=str(root),
                env=base_env,
                capture_output=True,
                text=True,
                timeout=300,
            )
            if proc.returncode != 0:
                detail = (proc.stderr or proc.stdout).strip()[-1000:]
                failures.append(f"privacy_check failed (exit {proc.returncode}): {detail}")
        elif repo_kind == "persona":
            failures.append("privacy_check script missing in trusted persona checkout")

        ratchets_script = root / "scripts" / "ci" / "changed_ratchets.py"
        if ratchets_script.is_file():
            proc = run_cmd(
                [
                    sys.executable,
                    "-B",
                    str(ratchets_script),
                    "--root",
                    str(root),
                    "--base",
                    base_sha,
                    "--head",
                    head_sha,
                ],
                cwd=str(root),
                env=base_env,
                capture_output=True,
                text=True,
                timeout=300,
            )
            if proc.returncode != 0:
                detail = (proc.stderr or proc.stdout).strip()[-1000:]
                failures.append(f"changed_ratchets failed (exit {proc.returncode}): {detail}")
        elif repo_kind == "persona":
            failures.append("changed_ratchets script missing in trusted persona checkout")

        # Trusted exact-merge gates that execute ONLY trusted default-branch code (zero PR code
        # execution on the privileged runner):
        # - `merge_gofmt.py` reads .go blobs from Git objects and runs gofmt.
        # - `voice_package_record.py` computes digests via git merge-tree/worktree without executing PR scripts.
        # - `merge_assistant_root.py` checks out the trusted base before running the base's `TestAssistantRootMerge`
        #   over copied `.go` files (zero PR code compilation).
        # - `merge_wire_types.py` runs `go test ./internal/archguard/wirecount` inside the merged worktree;
        #   if the PR modifies `server/internal/archguard/wirecount/**`, `server/go.mod`, or `server/go.sum`,
        #   running it in the merged tree would compile PR-controlled Go code on the privileged runner, so we
        #   skip running it directly in that case (fail-closed: deferring to manual merge / hosted `CI required`
        #   on the unprivileged pull_request runner).
        # - `merge_docs_checks.py` executes `scripts/test/test_doc_*.py` from the merged PR tree
        #   (`merge_docs_checks.py:60`), so we NEVER execute it on the privileged merge runner; docs checks
        #   are enforced by hosted `CI required` on the unprivileged `pull_request` runner.
        pr_changed_paths = list_changed_files_from_git(root, base_sha, head_sha) or []
        touches_wirecount_code = any(
            p.startswith("server/internal/archguard/wirecount/") or p in ("server/go.mod", "server/go.sum")
            for p in pr_changed_paths
        )
        merge_gate_scripts = (
            ("merge_gofmt", root / "scripts" / "ci" / "merge_gofmt.py"),
            ("voice_package_record", root / "scripts" / "ci" / "voice_package_record.py"),
            ("merge_wire_types", root / "scripts" / "ci" / "merge_wire_types.py"),
            ("merge_assistant_root", root / "scripts" / "ci" / "merge_assistant_root.py"),
        )
        for gate_name, gate_script in merge_gate_scripts:
            if not gate_script.is_file():
                continue
            if gate_name == "merge_wire_types" and touches_wirecount_code:
                failures.append(
                    "merge_wire_types refused on privileged runner because PR modifies wirecount/go.mod; "
                    "requires unprivileged CI / maintainer merge"
                )
                continue
            proc = run_cmd(
                [
                    sys.executable,
                    "-B",
                    str(gate_script),
                    "--root",
                    str(root),
                    "--base",
                    base_sha,
                    "--head",
                    head_sha,
                ],
                cwd=str(root),
                env=base_env,
                capture_output=True,
                text=True,
                timeout=300,
            )
            if proc.returncode != 0:
                detail = (proc.stderr or proc.stdout).strip()[-1000:]
                failures.append(f"{gate_name} failed (exit {proc.returncode}): {detail}")

    return (len(failures) == 0), failures


def extract_core_change_section_lines(body: str, heading: str) -> list[str]:
    """Return non-empty lines inside the exact `heading` section, ignoring HTML comments and fenced headings."""
    text = re.sub(r"<!--.*?-->", "", body or "", flags=re.S)
    fence: str | None = None
    in_section = False
    section_lines: list[str] = []
    for line in text.splitlines():
        stripped = line.strip()
        opening = re.match(r"(`{3,}|~{3,})", stripped)
        if fence:
            if (
                opening
                and stripped[0] == fence[0]
                and len(opening.group(1)) >= len(fence)
                and stripped == opening.group(1)
            ):
                fence = None
            elif in_section and stripped:
                section_lines.append(stripped)
            continue
        if opening:
            fence = opening.group(1)
            continue
        if re.match(r"#{1,6}\s", stripped):
            if in_section:
                break
            in_section = stripped == heading
            continue
        if in_section and stripped:
            section_lines.append(stripped)
    return section_lines


_TEMPLATE_CORE_PROMPTS: tuple[str, ...] = (
    "why can this neither extend an existing extensions/<id>/ nor ship as a new standalone extensions/<id>/ using the existing extension points and scopes? name the missing capability or hard requirement.",
    "why can this not be a standalone extension under top-level extensions/<id>/ using the existing extension points and scopes?",
    "why can it not be split into a minimal generic core seam (an experimental single-domain seam is allowed) plus the business logic in an existing or new extensions/<id>/?",
    "why can it not be split into a minimal generic core seam (an experimental single-domain seam is allowed) plus the business logic in an extension?",
    "confirm the change does not hardcode one channel, one vendor or one vertical workflow into core; name the domain-neutral capability it adds (domain-noun strip test).",
    "confirm the change does not hardcode one channel, one vendor or one vertical workflow into core; name the domain-neutral capability.",
)


def _strip_known_core_prompt(text: str) -> str:
    """Remove copied PR-template / core-change-check question prompts so unanswered prompts fail closed."""
    normalized = re.sub(r"\s+", " ", text.strip()).lower()
    for prompt in _TEMPLATE_CORE_PROMPTS:
        if normalized == prompt:
            return ""
        if normalized.startswith(prompt):
            remainder = text.strip()[len(prompt) :]
            return re.sub(r"^[\s:*_\-–—.]+", "", remainder).strip()
    # Also reject lines that only repeat a bare question ending with '?' without an answer after it.
    if normalized.endswith("?") and any(
        normalized.startswith(prefix)
        for prefix in (
            "why can this ",
            "why can it not be split ",
        )
    ):
        return ""
    return text.strip()


def missing_core_q1_q3_answers(body: str, *, heading: str, placeholder_re: re.Pattern[str]) -> list[str]:
    """Return which of Q1, Q2, Q3 lack a substantive (non-placeholder, non-prompt) answer under `heading`.

    Aggregates all lines belonging to each question into one paragraph before stripping known
    PR-template prompts so line-wrapped copies of the template questions never pass as answers.
    """
    section_lines = extract_core_change_section_lines(body, heading)
    if not section_lines:
        return ["Q1", "Q2", "Q3"]

    raw_chunks: dict[str, list[str]] = {"Q1": [], "Q2": [], "Q3": []}
    current_q: str | None = None
    q_marker = re.compile(r"^(?:[-*>]\s*)?(?:\*\*|__)?(Q[123])(?:\*\*|__)?(?:\s*[:\-–—.]|\s+|$)(.*)$", re.IGNORECASE)
    for line in section_lines:
        match = q_marker.match(line)
        if match:
            current_q = match.group(1).upper()
            remainder = re.sub(r"^[\s:*_\-–—.]+", "", match.group(2)).strip()
            if remainder:
                raw_chunks[current_q].append(remainder)
        elif current_q is not None:
            cleaned_line = re.sub(r"^[-*>]\s*", "", line).strip()
            if cleaned_line:
                raw_chunks[current_q].append(cleaned_line)

    missing: list[str] = []
    for q in ("Q1", "Q2", "Q3"):
        combined = " ".join(raw_chunks[q]).strip()
        stripped = _strip_known_core_prompt(combined)
        if not stripped or placeholder_re.fullmatch(stripped):
            missing.append(q)
    return missing


def list_changed_files_from_git(root: Path, base_sha: str, head_sha: str) -> list[str] | None:
    """Return exact changed paths (both old and new names on renames) from fetched Git objects, or None on error."""
    proc = subprocess.run(
        [
            "git",
            "-c",
            "core.hooksPath=/dev/null",
            "-C",
            str(root),
            "diff",
            "--no-renames",
            "--name-only",
            "-z",
            f"{base_sha}...{head_sha}",
        ],
        capture_output=True,
        timeout=120,
    )
    if proc.returncode != 0:
        return None
    return [name for name in proc.stdout.decode("utf-8", "surrogateescape").split("\0") if name]


def check_core_admission_metadata(
    root: Path,
    *,
    base_sha: str,
    head_sha: str,
    pr: dict[str, Any],
) -> tuple[bool, str]:
    """Enforce mandatory `core-change` label and non-placeholder Q1-Q3 answers on tier-core changes.

    Reads the trusted base checkout's `schema/core-paths.txt` via `scripts/test/core_paths.py`
    and `scripts/hooks/core-change-check.py` (when present in the trusted repository) and lists
    changed paths via `git diff --no-renames --name-only -z <base>...<head>` so renames inspect
    both old and new names. Returns `(True, ...)` for repositories without `schema/core-paths.txt`.
    """
    core_paths_file = Path(root) / "schema" / "core-paths.txt"
    core_paths_mod_file = Path(root) / "scripts" / "test" / "core_paths.py"
    core_check_file = Path(root) / "scripts" / "hooks" / "core-change-check.py"
    if not (core_paths_file.is_file() and core_paths_mod_file.is_file() and core_check_file.is_file()):
        return True, "no core-paths governance in this repository"

    changed_files = list_changed_files_from_git(root, base_sha, head_sha)
    if changed_files is None:
        return False, "could not list changed paths from Git for core admission check"
    if not changed_files:
        return True, "no changed files"

    import importlib.util

    test_dir = str(Path(root) / "scripts" / "test")
    if test_dir not in sys.path:
        sys.path.insert(0, test_dir)
    spec_cp = importlib.util.spec_from_file_location("_trusted_core_paths", core_paths_mod_file)
    spec_cc = importlib.util.spec_from_file_location("_trusted_core_change_check", core_check_file)
    if spec_cp is None or spec_cp.loader is None or spec_cc is None or spec_cc.loader is None:
        return False, "could not load trusted core-change-check modules"
    cp_mod = importlib.util.module_from_spec(spec_cp)
    spec_cp.loader.exec_module(cp_mod)
    cc_mod = importlib.util.module_from_spec(spec_cc)
    spec_cc.loader.exec_module(cc_mod)

    touched_core = cp_mod.core_files(changed_files)
    if not touched_core:
        return True, "no tier-core files changed"

    labels = {str(lbl.get("name") or "") for lbl in pr.get("labels") or [] if isinstance(lbl, dict)}
    body = str(pr.get("body") or "")
    missing: list[str] = []
    if cc_mod.LABEL not in labels:
        missing.append(f"label '{cc_mod.LABEL}'")
    missing_qs = missing_core_q1_q3_answers(body, heading=cc_mod.HEADING, placeholder_re=cc_mod.PLACEHOLDER)
    if missing_qs:
        missing.append(f"substantive {'/'.join(missing_qs)} answer(s) under '{cc_mod.HEADING}'")
    if missing:
        return (
            False,
            f"PR touches {len(touched_core)} tier-core path(s) ({', '.join(touched_core[:5])}) "
            f"but is missing: {', '.join(missing)}",
        )
    return True, f"core admission metadata (label + Q1-Q3) present for {len(touched_core)} tier-core path(s)"


def check_merge_eligibility(
    pr: dict[str, Any],
    *,
    repo: str,
    expected_head_sha: str,
    skip_label: str = DEFAULT_SKIP_LABEL,
) -> tuple[bool, str]:
    """Validate static PR eligibility invariants before touching Git objects or merge APIs."""
    number = pr.get("number")
    if str(pr.get("state") or "").lower() != "open":
        return False, f"PR #{number} is not open (state={pr.get('state')!r})"
    if pr.get("draft"):
        return False, f"PR #{number} is a draft PR"
    labels = {str(lbl.get("name") or "") for lbl in pr.get("labels") or [] if isinstance(lbl, dict)}
    if skip_label and skip_label in labels:
        return False, f"PR #{number} has skip label '{skip_label}'"
    title = str(pr.get("title") or "").strip()
    if title.startswith("release:"):
        return False, f"PR #{number} is a release PR (owned by release workflow)"
    base = pr.get("base") if isinstance(pr.get("base"), dict) else {}
    base_ref = str(base.get("ref") or "")
    default_branch = str(((base.get("repo") or {}).get("default_branch")) or "")
    if default_branch and base_ref != default_branch:
        return False, f"PR #{number} targets '{base_ref}', not default branch '{default_branch}'"
    current_head = str(((pr.get("head") or {}).get("sha")) or "")
    if current_head != expected_head_sha:
        return False, (
            f"PR #{number} head moved from {expected_head_sha[:12]} to {current_head[:12]} (TOCTOU guard)"
        )
    if not is_bot_pr(pr):
        body = str(pr.get("body") or "")
        if not linked_issue_numbers(body, repo):
            return False, f"PR #{number} description does not link an issue in {repo}"
    return True, "eligible"


def touches_extensions_publish_paths(paths: list[str]) -> bool:
    for path in paths:
        if path in EXTENSIONS_PUBLISH_EXACT or any(path.startswith(prefix) for prefix in EXTENSIONS_PUBLISH_PREFIXES):
            return True
    return False


def verify_local_gate_attestation(
    gh: GitHubMergeClient,
    *,
    head_sha: str,
    base_sha: str,
) -> tuple[bool, str]:
    """Verify exact-head `persona/local-gate` commit status from a current repository writer.

    Mirrors docs/operations/pr-review-automation.md ("Dedicated local-runner merge evidence"):
    - Latest status for context `persona/local-gate` must have state `success`.
    - Description must be `EXIT_CODE=0` or `BASE=<current base SHA> NEW_FAILURES=0`.
    - Status creator must hold `write`, `maintain`, or `admin` permission on the repository.
    """
    statuses = gh.list_commit_statuses_detailed(head_sha)
    matching = [st for st in statuses if str(st.get("context") or "") == LOCAL_GATE_CONTEXT]
    if not matching:
        return False, f"missing required '{LOCAL_GATE_CONTEXT}' status on {head_sha[:12]}"
    latest = matching[0]  # GitHub /statuses returns newest first.
    state = str(latest.get("state") or "").lower()
    if state != "success":
        return False, f"latest '{LOCAL_GATE_CONTEXT}' status is {state!r} (must be 'success')"
    desc = str(latest.get("description") or "").strip()
    if desc != "EXIT_CODE=0":
        match = LOCAL_GATE_BASE_RE.match(desc)
        if not match:
            return False, f"'{LOCAL_GATE_CONTEXT}' has invalid description {desc!r}"
        if match.group(1).lower() != base_sha.lower():
            return (
                False,
                f"'{LOCAL_GATE_CONTEXT}' base exception {match.group(1)[:12]} does not match current base {base_sha[:12]}",
            )
    creator = latest.get("creator") if isinstance(latest.get("creator"), dict) else {}
    login = str(creator.get("login") or "").strip()
    if not login:
        return False, f"'{LOCAL_GATE_CONTEXT}' status missing creator login"
    try:
        perm = gh.get_collaborator_permission(login)
    except MergeGateError as err:
        return False, f"could not verify repository permission for '{login}': {err}"
    if perm not in LOCAL_GATE_WRITER_PERMISSIONS:
        return False, f"'{LOCAL_GATE_CONTEXT}' creator '{login}' lacks write permission (permission={perm!r})"
    return True, f"'{LOCAL_GATE_CONTEXT}' verified ({desc} by {login})"


def _wait_for_updated_head_sha(
    gh: GitHubMergeClient,
    *,
    pr_number: int,
    old_head_sha: str,
    timeout_seconds: float = 30.0,
    interval_seconds: float = 2.0,
) -> str | None:
    """Poll `pull.head.sha` after async HTTP 202 `update-branch` until the new head commit lands."""
    deadline = time.monotonic() + timeout_seconds
    while True:
        try:
            refreshed = gh.get_pull_request(pr_number)
            new_sha = str(((refreshed.get("head") or {}).get("sha")) or "")
            if SHA_RE.match(new_sha) and new_sha != old_head_sha:
                return new_sha
        except MergeGateError as err:
            log(f"Warning: polling PR #{pr_number} after update-branch failed: {err}")
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            return None
        time.sleep(min(interval_seconds, remaining))


def _dispatch_post_update_branch_workflows(
    gh: GitHubMergeClient,
    config: MergeConfig,
    *,
    pr: dict[str, Any],
    base_branch: str,
) -> tuple[list[str], str | None]:
    """Compensate for GITHUB_TOKEN event suppression after PUT /pulls/{n}/update-branch.

    `update-branch` can return HTTP 202 asynchronously. Wait until `pull.head.sha` advances
    before dispatching `ai-review.yml` and `ci.yml` so both workflows run against the new head
    instead of racing on the old commit.
    """
    new_head_sha = _wait_for_updated_head_sha(
        gh,
        pr_number=config.pr_number,
        old_head_sha=config.expected_head_sha,
    )
    if new_head_sha is None:
        log(
            f"Warning: PR #{config.pr_number} head did not advance from {config.expected_head_sha[:12]} "
            "within update-branch wait window; deferring workflow dispatch to scheduled maintenance sweep"
        )
        return [], None

    dispatched: list[str] = []
    if config.review_workflow:
        try:
            gh.dispatch_workflow(
                config.review_workflow,
                ref=base_branch,
                inputs={"pr_number": str(config.pr_number)},
            )
            dispatched.append(config.review_workflow)
        except MergeGateError as err:
            log(f"Warning: failed to dispatch {config.review_workflow} after update-branch: {err}")
    head_ref = str(((pr.get("head") or {}).get("ref")) or "")
    if config.ci_workflow and head_ref and is_same_repo_pr(pr):
        try:
            gh.dispatch_workflow(config.ci_workflow, ref=head_ref, inputs={})
            dispatched.append(config.ci_workflow)
        except MergeGateError as err:
            log(f"Warning: failed to dispatch {config.ci_workflow} on {head_ref} after update-branch: {err}")
    return dispatched, new_head_sha


def _dispatch_post_merge_workflows(
    gh: GitHubMergeClient,
    config: MergeConfig,
    *,
    base_branch: str,
    base_sha_before_merge: str,
    changed_paths: list[str],
) -> list[str]:
    """Compensate for GITHUB_TOKEN event suppression after a direct squash merge onto `main`.

    Dispatches hosted post-merge `ci.yml` on `main` (`full=false`, `lanes=auto`, `base=<pre-merge tip>`)
    and `extensions-publish.yml` when extension publication paths changed.
    """
    dispatched: list[str] = []
    if config.ci_workflow:
        try:
            ci_inputs: dict[str, Any] = {"full": "false", "lanes": "auto"}
            if SHA_RE.match(base_sha_before_merge):
                ci_inputs["base"] = base_sha_before_merge
            gh.dispatch_workflow(config.ci_workflow, ref=base_branch, inputs=ci_inputs)
            dispatched.append(config.ci_workflow)
        except MergeGateError as err:
            log(f"Warning: failed to dispatch post-merge {config.ci_workflow} on '{base_branch}': {err}")
    if config.extensions_publish_workflow and touches_extensions_publish_paths(changed_paths):
        last_err: MergeGateError | None = None
        for attempt in range(3):
            try:
                gh.dispatch_workflow(
                    config.extensions_publish_workflow,
                    ref=base_branch,
                    inputs={
                        "phase": "packages",
                        "mode": "versions",
                        "confirm_cutover": "true",
                        "publish_catalog": "true",
                    },
                )
                dispatched.append(config.extensions_publish_workflow)
                last_err = None
                break
            except MergeGateError as err:
                last_err = err
                if attempt < 2:
                    time.sleep(2.0 * (attempt + 1))
        if last_err is not None:
            # Fail visibly instead of exiting 0 silently when extension publication could not be dispatched.
            raise MergeGateError(
                f"PR #{config.pr_number} merged onto '{base_branch}' but failed to dispatch "
                f"{config.extensions_publish_workflow} after retries: {last_err}"
            )
    return dispatched


def is_same_repo_pr(pr: dict[str, Any]) -> bool:
    head_repo = ((pr.get("head") or {}).get("repo") or {}).get("full_name")
    base_repo = ((pr.get("base") or {}).get("repo") or {}).get("full_name")
    return bool(head_repo and base_repo and str(head_repo).lower() == str(base_repo).lower())


def run_exact_head_merge(
    config: MergeConfig,
    *,
    gh_factory: Callable[..., GitHubMergeClient] = GitHubMergeClient,
    object_fetcher: Callable[..., tuple[str, str]] = fetch_pr_objects_for_gates,
    gate_runner: Callable[..., tuple[bool, list[str]]] = run_trusted_public_gates,
    core_admission_checker: Callable[..., tuple[bool, str]] = check_core_admission_metadata,
) -> dict[str, Any]:
    """Evaluate exact-head merge gates and execute update-branch, direct squash merge, or native auto-merge."""
    if not config.enable_auto_merge:
        log(f"Auto-merge disabled via configuration for PR #{config.pr_number}")
        return {"action": "skipped", "reason": "auto-merge disabled"}

    if not SHA_RE.match(config.expected_head_sha):
        raise MergeGateError(f"Invalid expected_head_sha: {config.expected_head_sha!r}")

    gh = gh_factory(config.repo, config.token, api_base=config.api_base)
    pr = gh.get_pull_request(config.pr_number)

    def _revoke_unsafe_preexisting_auto_merge(pr_obj: dict[str, Any], *, reason: str) -> bool:
        """Disable any pre-existing native auto-merge request when a gate blocks or defers; raise on failure."""
        if pr_obj.get("auto_merge") is None or config.dry_run:
            return False
        pr_node_id = str(pr_obj.get("node_id") or pr.get("node_id") or "")
        if not pr_node_id:
            raise MergeGateError(
                f"PR #{config.pr_number} has unsafe pre-existing auto-merge ({reason}) but missing node_id to disable it"
            )
        gh.disable_pull_request_auto_merge(pr_node_id)
        log(f"Disabled unsafe pre-existing native auto-merge on PR #{config.pr_number}: {reason}")
        return True

    def _block(pr_obj: dict[str, Any], reason: str, **extra: Any) -> dict[str, Any]:
        disabled = _revoke_unsafe_preexisting_auto_merge(pr_obj, reason=reason)
        log(f"Not merging PR #{config.pr_number}: {reason}")
        payload: dict[str, Any] = {"action": "blocked", "reason": reason, **extra}
        if disabled:
            payload["disabled_preexisting_auto_merge"] = True
        return payload

    ok, reason = check_merge_eligibility(
        pr,
        repo=config.repo,
        expected_head_sha=config.expected_head_sha,
        skip_label=config.skip_label,
    )
    if not ok:
        return _block(pr, reason)

    # Confirm the latest MA Review check run on this exact head actually succeeded.
    check_runs = gh.list_check_runs(config.expected_head_sha)
    ma_ok, ma_reason = evaluate_ma_review_check(check_runs, config.expected_head_sha)
    if not ma_ok:
        return _block(pr, ma_reason)

    # Reject any unresolved CHANGES_REQUESTED review.
    reviews = gh.list_reviews(config.pr_number)
    if has_unresolved_changes_requested(reviews, config.expected_head_sha):
        return _block(pr, f"PR #{config.pr_number} has an unresolved CHANGES_REQUESTED review")

    # Inspect mergeability state before running heavier gates or attempting merge.
    mergeable = pr.get("mergeable")
    mergeable_state = str(pr.get("mergeable_state") or "").lower()
    same_repo = is_same_repo_pr(pr)
    # Only auto-update same-repo branches where we can explicitly dispatch ci.yml on the updated head;
    # updating a fork branch via GITHUB_TOKEN suppresses pull_request synchronize events and cannot
    # dispatch ci.yml against a cross-repo fork ref, which would strand CI required indefinitely.
    can_update_branch = same_repo

    if mergeable_state == "dirty" or mergeable is False:
        disabled = _revoke_unsafe_preexisting_auto_merge(
            pr, reason=f"PR #{config.pr_number} has merge conflicts (mergeable_state={mergeable_state!r})"
        )
        if not same_repo:
            comments = gh.list_issue_comments(config.pr_number)
            if not has_conflict_comment_for_head(comments, config.expected_head_sha):
                notice = (
                    f"{conflict_marker(config.expected_head_sha)}\n"
                    f"Automatic merge paused for `{config.expected_head_sha[:12]}`: this fork PR currently has "
                    "merge conflicts with the base branch. Please rebase or merge the latest base branch and push "
                    "an updated commit to trigger a fresh review."
                )
                if not config.dry_run:
                    gh.create_issue_comment(config.pr_number, notice)
                log(f"Posted idempotent conflict notice on fork PR #{config.pr_number}")
                return {
                    "action": "conflict_notified",
                    "head_sha": config.expected_head_sha,
                    "disabled_preexisting_auto_merge": disabled,
                }
            log(f"Conflict notice already posted for fork PR #{config.pr_number} ({config.expected_head_sha[:12]})")
            return {
                "action": "conflict_already_notified",
                "head_sha": config.expected_head_sha,
                "disabled_preexisting_auto_merge": disabled,
            }
        reason = f"PR #{config.pr_number} has merge conflicts (mergeable_state={mergeable_state!r})"
        log(f"Not merging PR #{config.pr_number}: {reason}")
        return {"action": "blocked", "reason": reason, "disabled_preexisting_auto_merge": disabled}

    if mergeable_state == "behind":
        if can_update_branch:
            disabled = _revoke_unsafe_preexisting_auto_merge(
                pr, reason=f"PR #{config.pr_number} is behind base and updating branch"
            )
            log(f"PR #{config.pr_number} is behind base; requesting update-branch on {config.expected_head_sha[:12]}")
            dispatched_after_update: list[str] = []
            new_head_sha: str | None = None
            if not config.dry_run:
                gh.update_branch(config.pr_number, config.expected_head_sha)
                base_branch = str(((pr.get("base") or {}).get("ref")) or "main")
                dispatched_after_update, new_head_sha = _dispatch_post_update_branch_workflows(
                    gh,
                    config,
                    pr=pr,
                    base_branch=base_branch,
                )
            return {
                "action": "updated_branch",
                "head_sha": config.expected_head_sha,
                "new_head_sha": new_head_sha,
                "dispatched_workflows": dispatched_after_update,
                "disabled_preexisting_auto_merge": disabled,
            }
        reason = (
            f"PR #{config.pr_number} is behind base on a cross-repository fork; deferring branch update "
            "because GITHUB_TOKEN updates do not trigger fork PR CI workflows"
        )
        disabled = _revoke_unsafe_preexisting_auto_merge(pr, reason=reason)
        log(f"Not merging PR #{config.pr_number}: {reason}")
        return {"action": "deferred", "reason": reason, "disabled_preexisting_auto_merge": disabled}

    if mergeable is None and mergeable_state in ("", "unknown"):
        reason = f"PR #{config.pr_number} mergeability is still computing (unknown); deferring"
        disabled = _revoke_unsafe_preexisting_auto_merge(pr, reason=reason)
        log(reason)
        return {"action": "deferred", "reason": reason, "disabled_preexisting_auto_merge": disabled}

    # Fetch immutable base & head objects and run trusted public repository gates.
    base_branch = str(((pr.get("base") or {}).get("ref")) or "main")
    commit_headline, commit_body, full_message = build_squash_message(pr)
    fetched_base_sha, fetched_head_sha = object_fetcher(
        config.root,
        repo=config.repo,
        pr_number=config.pr_number,
        base_branch=base_branch,
        expected_head_sha=config.expected_head_sha,
        token=config.token,
    )
    gates_ok, gate_failures = gate_runner(
        config.root,
        base_sha=fetched_base_sha,
        head_sha=fetched_head_sha,
        squash_message=full_message,
        repo=config.repo,
        pr_title=str(pr.get("title") or ""),
        pr_body=str(pr.get("body") or ""),
        is_bot=is_bot_pr(pr),
        repo_kind=config.repo_kind,
    )
    if not gates_ok:
        summary = "; ".join(gate_failures)
        return _block(pr, summary, gate_failures=gate_failures)

    # Re-read PR, base SHA, and reviews immediately before merging / enabling auto-merge (anti-TOCTOU).
    latest_pr = gh.get_pull_request(config.pr_number)
    ok_again, reason_again = check_merge_eligibility(
        latest_pr,
        repo=config.repo,
        expected_head_sha=config.expected_head_sha,
        skip_label=config.skip_label,
    )
    if not ok_again:
        return _block(latest_pr, reason_again)

    # Enforce Persona Core admission metadata (`core-change` label + non-placeholder Q1-Q3 section)
    # on the verified exact-head diff using the trusted default branch's `schema/core-paths.txt`.
    core_ok, core_reason = core_admission_checker(
        config.root,
        base_sha=fetched_base_sha,
        head_sha=fetched_head_sha,
        pr=latest_pr,
    )
    if not core_ok:
        return _block(latest_pr, core_reason)

    # Compare against the live target branch tip (`GET /git/ref/heads/<base_branch>`), not
    # `pr.base.sha`, which GitHub can leave at the PR's opening base after `main` advances.
    live_base_tip = gh.get_branch_tip_sha(base_branch)
    if live_base_tip != fetched_base_sha:
        reason = (
            f"target branch '{base_branch}' tip moved from {fetched_base_sha[:12]} to {live_base_tip[:12]} "
            "while gates ran; refusing merge without fresh gate verification"
        )
        return _block(latest_pr, reason)

    latest_reviews = gh.list_reviews(config.pr_number)
    if has_unresolved_changes_requested(latest_reviews, config.expected_head_sha):
        return _block(
            latest_pr,
            f"PR #{config.pr_number} received an unresolved CHANGES_REQUESTED review during gate evaluation",
        )

    latest_mergeable_state = str(latest_pr.get("mergeable_state") or mergeable_state).lower()
    if latest_mergeable_state == "dirty" or latest_pr.get("mergeable") is False:
        return _block(latest_pr, f"PR #{config.pr_number} became conflicted during gate evaluation")

    # Dedicated local-runner attestation gate (`persona/local-gate`).
    if config.require_local_gate:
        lg_ok, lg_reason = verify_local_gate_attestation(
            gh,
            head_sha=config.expected_head_sha,
            base_sha=fetched_base_sha,
        )
        if not lg_ok:
            return _block(latest_pr, lg_reason)

    # Check required CI status checks on exact head.
    latest_check_runs = gh.list_check_runs(config.expected_head_sha)
    commit_statuses = gh.list_commit_statuses(config.expected_head_sha)
    req_state, req_details = classify_required_checks(
        latest_check_runs,
        commit_statuses,
        config.required_checks,
    )
    if req_state == "failed":
        return _block(latest_pr, f"required checks failed: {json.dumps(req_details)}", required_checks=req_details)

    def _can_safely_enable_native_auto_merge() -> tuple[bool, str]:
        """Confirm branch ruleset enforces every required check (and local-gate when mandatory) before delegating."""
        required_contexts = list(config.required_checks)
        if config.require_local_gate and LOCAL_GATE_CONTEXT not in required_contexts:
            required_contexts.append(LOCAL_GATE_CONTEXT)
        if not required_contexts:
            return True, "no extra required checks configured"
        enforced = gh.get_branch_required_check_contexts(base_branch)
        if enforced is None:
            return False, f"unable to confirm branch ruleset required checks for '{base_branch}'"
        missing = [name for name in required_contexts if name not in enforced]
        if missing:
            return (
                False,
                f"branch '{base_branch}' ruleset does not enforce required check(s) {missing}; "
                "refusing native auto-merge while those checks are still pending",
            )
        return True, "all configured required checks enforced by branch ruleset"

    def _resolve_changed_paths_fail_closed() -> list[str] | None:
        """Determine PR changed paths from fetched Git objects first, then PR files API; None on failure."""
        git_paths = list_changed_files_from_git(config.root, fetched_base_sha, fetched_head_sha)
        if git_paths is not None:
            return git_paths
        try:
            return gh.list_pull_files(config.pr_number)
        except MergeGateError as err:
            log(f"Warning: could not determine changed paths for PR #{config.pr_number}: {err}")
            return None

    if req_state == "green" and latest_mergeable_state in ("clean", "has_hooks", "unstable"):
        log(f"All required checks green; executing exact-head squash merge for PR #{config.pr_number}")
        dispatched_post_merge: list[str] = []
        if not config.dry_run:
            changed_paths = _resolve_changed_paths_fail_closed()
            if changed_paths is None:
                reason = (
                    f"could not determine changed paths for PR #{config.pr_number}; deferring merge so "
                    "post-merge publication triggers are never silently skipped"
                )
                disabled = _revoke_unsafe_preexisting_auto_merge(latest_pr, reason=reason)
                log(reason)
                return {
                    "action": "deferred",
                    "reason": reason,
                    "required_checks": req_details,
                    "disabled_preexisting_auto_merge": disabled,
                }
            try:
                gh.squash_merge(
                    config.pr_number,
                    head_sha=config.expected_head_sha,
                    commit_title=commit_headline,
                    commit_message=commit_body,
                )
            except MergeGateError as err:
                # If GitHub rejects direct merge due to ruleset / pending checks (HTTP 405/409/422),
                # verify whether already merged; otherwise fall back to native auto-merge only when
                # branch ruleset actually enforces all required checks and no extension publish path changed.
                recheck = gh.get_pull_request(config.pr_number)
                if recheck.get("merged"):
                    log(f"PR #{config.pr_number} confirmed merged on recheck")
                else:
                    node_id = str(recheck.get("node_id") or latest_pr.get("node_id") or "")
                    if node_id and any(code in str(err) for code in ("HTTP 405", "HTTP 409", "HTTP 422")):
                        if config.extensions_publish_workflow and touches_extensions_publish_paths(changed_paths):
                            reason = (
                                f"PR #{config.pr_number} touches extension publication paths; deferring native "
                                "auto-merge so direct merge can dispatch extensions-publish.yml once checks pass"
                            )
                            disabled = _revoke_unsafe_preexisting_auto_merge(recheck, reason=reason)
                            log(reason)
                            return {
                                "action": "deferred",
                                "reason": reason,
                                "required_checks": req_details,
                                "disabled_preexisting_auto_merge": disabled,
                            }
                        safe_am, safe_reason = _can_safely_enable_native_auto_merge()
                        if not safe_am:
                            disabled = _revoke_unsafe_preexisting_auto_merge(recheck, reason=safe_reason)
                            log(f"Direct merge rejected and native auto-merge refused: {safe_reason}")
                            return {
                                "action": "deferred",
                                "reason": safe_reason,
                                "required_checks": req_details,
                                "disabled_preexisting_auto_merge": disabled,
                            }
                        log(
                            f"Direct merge deferred ({err}); enabling native GitHub auto-merge for PR #{config.pr_number}"
                        )
                        gh.enable_pull_request_auto_merge(
                            node_id,
                            expected_head_oid=config.expected_head_sha,
                            commit_headline=commit_headline,
                            commit_body=commit_body,
                        )
                        return {
                            "action": "auto_merge_enabled",
                            "head_sha": config.expected_head_sha,
                            "required_checks": req_details,
                        }
                    raise
            if config.merged_label:
                gh.ensure_label(
                    config.merged_label,
                    color="0e8a16",
                    description="Merged automatically after MA Review and repository gates passed",
                )
                try:
                    gh.add_labels(config.pr_number, [config.merged_label])
                except MergeGateError as err:
                    log(f"Warning: merged PR #{config.pr_number} but failed to apply '{config.merged_label}': {err}")
            dispatched_post_merge = _dispatch_post_merge_workflows(
                gh,
                config,
                base_branch=base_branch,
                base_sha_before_merge=fetched_base_sha,
                changed_paths=changed_paths,
            )
        return {
            "action": "merged",
            "head_sha": config.expected_head_sha,
            "required_checks": req_details,
            "dispatched_workflows": dispatched_post_merge,
        }

    # Required checks are pending (or mergeable_state == blocked waiting on ruleset checks):
    # only enable GitHub native Auto-Merge when the branch ruleset actually enforces every
    # configured required check (so native auto-merge cannot merge ahead of an unenforced check).
    safe_am, safe_reason = _can_safely_enable_native_auto_merge()
    if not safe_am:
        disabled = _revoke_unsafe_preexisting_auto_merge(latest_pr, reason=safe_reason)
        log(f"Deferring PR #{config.pr_number} until required checks complete: {safe_reason}")
        return {
            "action": "deferred",
            "reason": safe_reason,
            "head_sha": config.expected_head_sha,
            "required_checks": req_details,
            "disabled_preexisting_auto_merge": disabled,
        }

    # Native auto-merge enabled via GITHUB_TOKEN also suppresses downstream push events on `main`,
    # so defer native auto-merge when changed paths cannot be determined (fail closed) or touch
    # extension-publish paths, letting direct merge handle explicit extensions-publish.yml dispatch.
    pending_changed_paths = _resolve_changed_paths_fail_closed()
    if pending_changed_paths is None:
        reason = (
            f"could not determine changed paths for PR #{config.pr_number}; deferring native auto-merge "
            "so extension publication triggers are never silently skipped"
        )
        disabled = _revoke_unsafe_preexisting_auto_merge(latest_pr, reason=reason)
        log(reason)
        return {
            "action": "deferred",
            "reason": reason,
            "head_sha": config.expected_head_sha,
            "required_checks": req_details,
            "disabled_preexisting_auto_merge": disabled,
        }
    if config.extensions_publish_workflow and touches_extensions_publish_paths(pending_changed_paths):
        reason = (
            f"PR #{config.pr_number} touches extension publication paths; deferring native auto-merge "
            "so direct merge can dispatch extensions-publish.yml once required checks pass"
        )
        disabled_preexisting = _revoke_unsafe_preexisting_auto_merge(latest_pr, reason=reason)
        log(reason)
        return {
            "action": "deferred",
            "reason": reason,
            "head_sha": config.expected_head_sha,
            "required_checks": req_details,
            "disabled_preexisting_auto_merge": disabled_preexisting,
        }

    if latest_pr.get("auto_merge") is not None:
        log(f"Native auto-merge already enabled on PR #{config.pr_number} ({config.expected_head_sha[:12]})")
        return {
            "action": "auto_merge_already_enabled",
            "head_sha": config.expected_head_sha,
            "required_checks": req_details,
        }

    node_id = str(latest_pr.get("node_id") or "")
    if not node_id:
        raise MergeGateError(f"PR #{config.pr_number} missing GraphQL node_id required for enablePullRequestAutoMerge")

    log(
        f"Required checks pending ({json.dumps(req_details)}); enabling native GitHub auto-merge "
        f"for PR #{config.pr_number} on {config.expected_head_sha[:12]}"
    )
    if not config.dry_run:
        gh.enable_pull_request_auto_merge(
            node_id,
            expected_head_oid=config.expected_head_sha,
            commit_headline=commit_headline,
            commit_body=commit_body,
        )
    return {
        "action": "auto_merge_enabled",
        "head_sha": config.expected_head_sha,
        "required_checks": req_details,
    }


def _parse_required_checks(raw: str) -> tuple[str, ...]:
    items = [part.strip() for part in raw.split(",") if part.strip()]
    return tuple(items)


def resolve_require_local_gate(
    *,
    repo: str,
    repo_kind: str,
    root: Path,
    env_value: str | None,
) -> bool:
    """Resolve whether exact-head `persona/local-gate` writer attestation is mandatory.

    For Persona repositories (`repo_kind == 'persona'`, or `repo_kind == 'auto'` when
    `schema/core-paths.txt` exists in the trusted checkout or repo ends with `/persona`),
    `persona/local-gate` is ALWAYS mandatory (cannot be disabled via env variable) per
    `docs/operations/pr-review-automation.md` ("Dedicated local-runner merge evidence").
    For other repositories (`generic` / `persona-extensions`), `AI_REVIEW_REQUIRE_LOCAL_GATE`
    controls whether local-gate attestation is required (default False).
    """
    is_persona = (
        repo_kind == "persona"
        or (
            repo_kind == "auto"
            and ((Path(root) / "schema" / "core-paths.txt").is_file() or repo.lower().endswith("/persona"))
        )
    )
    if is_persona:
        return True
    raw = (env_value or "").strip().lower()
    return raw in ("true", "1", "yes")


def load_config_from_env(argv: list[str] | None = None) -> MergeConfig:
    parser = argparse.ArgumentParser(description="Run exact-head auto-merge gates after MA Review passes.")
    parser.add_argument("--repo", default=os.environ.get("GITHUB_REPOSITORY", ""), help="owner/repo")
    parser.add_argument("--pr", type=int, default=0, help="Pull request number")
    parser.add_argument("--head-sha", default=os.environ.get("REVIEWED_HEAD_SHA", ""), help="Exact 40-char head SHA")
    parser.add_argument("--root", default=str(Path(__file__).resolve().parents[2]), help="Trusted checkout root")
    parser.add_argument(
        "--required-checks",
        default=os.environ.get("AI_REVIEW_REQUIRED_CHECKS", REQUIRED_CHECK_DEFAULT),
        help="Comma-separated required check names (empty string disables check wait)",
    )
    parser.add_argument(
        "--repo-kind",
        choices=("auto", "persona", "generic"),
        default=os.environ.get("AI_REVIEW_REPO_KIND", "auto"),
    )
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args(argv)

    repo = args.repo.strip()
    pr_number = args.pr or int(os.environ.get("PR_NUMBER", "0") or "0")
    head_sha = args.head_sha.strip()
    if not repo or pr_number <= 0:
        raise MergeGateError("Both --repo (or GITHUB_REPOSITORY) and positive --pr (or PR_NUMBER) are required")
    if not SHA_RE.match(head_sha):
        raise MergeGateError("--head-sha (or REVIEWED_HEAD_SHA) must be a full 40-char commit SHA")

    token = os.environ.get("GITHUB_TOKEN", "").strip() or os.environ.get("GH_TOKEN", "").strip()
    if not token:
        raise MergeGateError("GITHUB_TOKEN is required for exact-head auto-merge")

    root_path = Path(args.root).resolve()
    enabled_raw = os.environ.get("AI_REVIEW_AUTO_MERGE_ENABLED", "true").strip().lower()
    enable_auto_merge = enabled_raw == "true"
    require_local_gate = resolve_require_local_gate(
        repo=repo,
        repo_kind=args.repo_kind,
        root=root_path,
        env_value=os.environ.get("AI_REVIEW_REQUIRE_LOCAL_GATE"),
    )

    return MergeConfig(
        repo=repo,
        pr_number=pr_number,
        expected_head_sha=head_sha,
        token=token,
        root=root_path,
        api_base=os.environ.get("GITHUB_API_URL", "https://api.github.com").strip(),
        skip_label=os.environ.get("MA_REVIEW_SKIP_LABEL", DEFAULT_SKIP_LABEL).strip(),
        required_checks=_parse_required_checks(args.required_checks),
        merged_label=os.environ.get("AI_REVIEW_MERGED_LABEL", MA_MERGED_LABEL).strip(),
        repo_kind=args.repo_kind,
        require_local_gate=require_local_gate,
        enable_auto_merge=enable_auto_merge,
        dry_run=args.dry_run,
    )


def main(argv: list[str] | None = None) -> int:
    try:
        config = load_config_from_env(argv)
        result = run_exact_head_merge(config)
        log(f"Outcome for PR #{config.pr_number}: {json.dumps(result)}")
        return 0
    except MergeGateError as err:
        print(f"[ai-review-merge] ERROR: {err}", file=sys.stderr, flush=True)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
