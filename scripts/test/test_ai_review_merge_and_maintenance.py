#!/usr/bin/env python3
"""Unit tests for scripts/ci/ai_review_merge.py and scripts/ci/pr_maintenance.py (#53194)."""

from __future__ import annotations

from datetime import datetime, timedelta, timezone
from pathlib import Path
import random
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import yaml

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts" / "ci"))
import ai_review_merge  # noqa: E402
import pr_maintenance  # noqa: E402

BASE_SHA = "a" * 40
HEAD_SHA = "b" * 40
OTHER_SHA = "c" * 40


def make_pr(
    *,
    number: int = 101,
    state: str = "open",
    draft: bool = False,
    title: str = "fix(ci): handle edge case",
    body: str = "Fixes #53194\n\nDetails.",
    labels: list[str] | None = None,
    head_sha: str = HEAD_SHA,
    base_ref: str = "main",
    default_branch: str = "main",
    same_repo: bool = True,
    maintainer_can_modify: bool = False,
    mergeable: bool | None = True,
    mergeable_state: str = "clean",
    user_login: str = "contributor",
    user_type: str = "User",
    node_id: str = "PR_kwDO_fake_101",
    auto_merge: dict | None = None,
    updated_at: str = "2027-01-01T00:00:00Z",
    merged: bool = False,
) -> dict:
    head_repo = "example/repo" if same_repo else "forker/repo"
    return {
        "number": number,
        "node_id": node_id,
        "state": state,
        "draft": draft,
        "merged": merged,
        "title": title,
        "body": body,
        "labels": [{"name": lbl} for lbl in (labels or [])],
        "user": {"login": user_login, "type": user_type},
        "head": {"ref": "feature/branch", "sha": head_sha, "repo": {"full_name": head_repo}},
        "base": {
            "ref": base_ref,
            "sha": BASE_SHA,
            "repo": {"full_name": "example/repo", "default_branch": default_branch},
        },
        "mergeable": mergeable,
        "mergeable_state": mergeable_state,
        "maintainer_can_modify": maintainer_can_modify,
        "auto_merge": auto_merge,
        "updated_at": updated_at,
    }


class FakeMergeGitHubClient:
    """In-memory double for GitHubMergeClient."""

    def __init__(
        self,
        *,
        pr: dict,
        latest_pr: dict | None = None,
        check_runs: list[dict] | None = None,
        commit_statuses: list[dict] | None = None,
        detailed_statuses: list[dict] | None = None,
        reviews: list[dict] | None = None,
        latest_reviews: list[dict] | None = None,
        comments: list[dict] | None = None,
        files: list[str] | None = None,
        branch_required_checks: set[str] | None = None,
        branch_tip_sha: str = BASE_SHA,
        collaborator_permissions: dict[str, str] | None = None,
        squash_merge_error: Exception | None = None,
    ):
        self.repo = "example/repo"
        self._pr = pr
        self._latest_pr = latest_pr
        self._get_pr_calls = 0
        self._list_reviews_calls = 0
        self.check_runs = list(check_runs or [])
        self.commit_statuses = list(commit_statuses or [])
        self.detailed_statuses = list(detailed_statuses or [])
        self.reviews = list(reviews or [])
        self.latest_reviews = latest_reviews
        self.comments = list(comments or [])
        self.files = list(files or [])
        self.branch_required_checks = (
            {"CI required", "MA Review"} if branch_required_checks is None else branch_required_checks
        )
        self.branch_tip_sha = branch_tip_sha
        self.collaborator_permissions = dict(collaborator_permissions or {})
        self.squash_merge_error = squash_merge_error

        self.updated_branches: list[tuple[int, str]] = []
        self.created_comments: list[tuple[int, str]] = []
        self.squash_merges: list[dict] = []
        self.auto_merges: list[dict] = []
        self.disabled_auto_merges: list[str] = []
        self.ensured_labels: list[str] = []
        self.added_labels: list[tuple[int, list[str]]] = []
        self.dispatched_workflows: list[tuple[str, str, dict]] = []

    def get_pull_request(self, pr_number: int) -> dict:
        self._get_pr_calls += 1
        if self._get_pr_calls >= 2 and self._latest_pr is not None:
            return self._latest_pr
        return self._pr

    def get_branch_tip_sha(self, branch: str) -> str:
        return self.branch_tip_sha

    def disable_pull_request_auto_merge(self, pull_request_node_id: str) -> dict:
        self.disabled_auto_merges.append(pull_request_node_id)
        return {"disablePullRequestAutoMerge": {"pullRequest": {"number": self._pr["number"]}}}

    def list_check_runs(self, head_sha: str) -> list[dict]:
        return list(self.check_runs)

    def list_commit_statuses(self, head_sha: str) -> list[dict]:
        return list(self.commit_statuses)

    def list_commit_statuses_detailed(self, head_sha: str) -> list[dict]:
        return list(self.detailed_statuses)

    def get_collaborator_permission(self, username: str) -> str:
        return self.collaborator_permissions.get(username, "none")

    def get_branch_required_check_contexts(self, branch: str) -> set[str] | None:
        return None if self.branch_required_checks is None else set(self.branch_required_checks)

    def list_pull_files(self, pr_number: int) -> list[str]:
        return list(self.files)

    def dispatch_workflow(self, workflow_file: str, *, ref: str, inputs: dict | None = None) -> None:
        self.dispatched_workflows.append((workflow_file, ref, dict(inputs or {})))

    def list_reviews(self, pr_number: int) -> list[dict]:
        self._list_reviews_calls += 1
        if self._list_reviews_calls >= 2 and self.latest_reviews is not None:
            return list(self.latest_reviews)
        return list(self.reviews)

    def list_issue_comments(self, pr_number: int) -> list[dict]:
        return list(self.comments)

    def create_issue_comment(self, pr_number: int, body: str) -> dict:
        self.created_comments.append((pr_number, body))
        comment = {"id": 100 + len(self.created_comments), "user": {"login": "github-actions[bot]"}, "body": body}
        self.comments.append(comment)
        return comment

    def update_branch(self, pr_number: int, expected_head_sha: str) -> dict:
        self.updated_branches.append((pr_number, expected_head_sha))
        return {"message": "Updating pull request branch."}

    def squash_merge(self, pr_number: int, *, head_sha: str, commit_title: str, commit_message: str) -> dict:
        self.squash_merges.append(
            {
                "pr_number": pr_number,
                "head_sha": head_sha,
                "commit_title": commit_title,
                "commit_message": commit_message,
            }
        )
        if self.squash_merge_error is not None:
            raise self.squash_merge_error
        return {"merged": True, "sha": "d" * 40}

    def enable_pull_request_auto_merge(
        self,
        pull_request_node_id: str,
        *,
        expected_head_oid: str,
        commit_headline: str,
        commit_body: str,
    ) -> dict:
        self.auto_merges.append(
            {
                "node_id": pull_request_node_id,
                "expected_head_oid": expected_head_oid,
                "commit_headline": commit_headline,
                "commit_body": commit_body,
            }
        )
        return {"enablePullRequestAutoMerge": {"pullRequest": {"number": self._pr["number"]}}}

    def ensure_label(self, name: str, *, color: str = "0e8a16", description: str = "") -> None:
        self.ensured_labels.append(name)

    def add_labels(self, pr_number: int, labels: list[str]) -> None:
        self.added_labels.append((pr_number, list(labels)))


class FakeMaintenanceGitHubClient:
    """In-memory double for GitHubMaintenanceClient."""

    def __init__(
        self,
        *,
        open_prs: list[dict],
        live_prs: dict[int, dict] | None = None,
        check_runs_by_sha: dict[str, list[dict]] | None = None,
        comments_by_pr: dict[int, list[dict]] | None = None,
        review_comments_by_pr: dict[int, list[dict]] | None = None,
        reviews_by_pr: dict[int, list[dict]] | None = None,
        timeline_by_pr: dict[int, list[dict]] | None = None,
        commits_by_sha: dict[str, dict] | None = None,
        branch_tip_sha: str = BASE_SHA,
    ):
        self.repo = "example/repo"
        self.open_prs = list(open_prs)
        self.live_prs = dict(live_prs or {})
        self.check_runs_by_sha = dict(check_runs_by_sha or {})
        self.comments_by_pr = dict(comments_by_pr or {})
        self.review_comments_by_pr = dict(review_comments_by_pr or {})
        self.reviews_by_pr = dict(reviews_by_pr or {})
        self.timeline_by_pr = dict(timeline_by_pr or {})
        self.commits_by_sha = dict(commits_by_sha or {})
        self.branch_tip_sha = branch_tip_sha
        self.check_runs_by_sha.setdefault(
            branch_tip_sha,
            [{"id": 999, "name": "CI required", "head_sha": branch_tip_sha, "status": "completed", "conclusion": "success"}],
        )

        self.ensured_labels: list[str] = []
        self.added_labels: list[tuple[int, list[str]]] = []
        self.created_comments: list[tuple[int, str]] = []
        self.closed_prs: list[int] = []
        self.dispatched: list[tuple[str, str, dict]] = []
        self.get_pr_calls: list[int] = []

    def list_open_pulls(self) -> list[dict]:
        return list(self.open_prs)

    def get_branch_tip_sha(self, branch: str) -> str:
        return self.branch_tip_sha

    def get_commit(self, sha: str) -> dict:
        if sha in self.commits_by_sha:
            return self.commits_by_sha[sha]
        return {"sha": sha, "parents": [{"sha": "9" * 40}], "commit": {"committer": {"date": ""}}}

    def get_pull_request(self, pr_number: int) -> dict:
        self.get_pr_calls.append(pr_number)
        if pr_number in self.live_prs:
            return self.live_prs[pr_number]
        for pr in self.open_prs:
            if pr.get("number") == pr_number:
                return pr
        raise AssertionError(f"unknown PR {pr_number}")

    def list_check_runs(self, head_sha: str) -> list[dict]:
        return list(self.check_runs_by_sha.get(head_sha, []))

    def list_issue_comments(self, pr_number: int) -> list[dict]:
        return list(self.comments_by_pr.get(pr_number, []))

    def list_review_comments(self, pr_number: int) -> list[dict]:
        return list(self.review_comments_by_pr.get(pr_number, []))

    def list_reviews(self, pr_number: int) -> list[dict]:
        return list(self.reviews_by_pr.get(pr_number, []))

    def list_issue_timeline_events(self, pr_number: int) -> list[dict]:
        return list(self.timeline_by_pr.get(pr_number, []))

    def commit_contains(self, container_head_sha: str, target_head_sha: str) -> bool:
        return container_head_sha == target_head_sha

    def ensure_label(self, name: str, *, color: str = "cfd3d7", description: str = "") -> None:
        self.ensured_labels.append(name)

    def add_labels(self, pr_number: int, labels: list[str]) -> None:
        self.added_labels.append((pr_number, list(labels)))

    def create_issue_comment(self, pr_number: int, body: str) -> dict:
        self.created_comments.append((pr_number, body))
        comment = {"id": 1, "user": {"login": "github-actions[bot]"}, "body": body}
        self.comments_by_pr.setdefault(pr_number, []).append(comment)
        return comment

    def close_pull_request(self, pr_number: int) -> dict:
        self.closed_prs.append(pr_number)
        return {"number": pr_number, "state": "closed"}

    def dispatch_workflow(self, workflow_file: str, *, ref: str, inputs: dict[str, str]) -> None:
        self.dispatched.append((workflow_file, ref, dict(inputs)))


def _pass_core_admission(*_args, **_kwargs) -> tuple[bool, str]:
    return True, "core admission ok"


def make_merge_config(**overrides) -> ai_review_merge.MergeConfig:
    defaults = dict(
        repo="example/repo",
        pr_number=101,
        expected_head_sha=HEAD_SHA,
        token="ghs_fake_token_secret_123456",
        root=ROOT,
        enable_auto_merge=True,
        dry_run=False,
    )
    defaults.update(overrides)
    return ai_review_merge.MergeConfig(**defaults)


class ExactHeadMergeGateTests(unittest.TestCase):
    def test_linked_issue_ignores_code_blocks_and_comments(self):
        body = (
            "<!-- Fixes #111 -->\n"
            "```markdown\nFixes #222\n```\n"
            "Inline `Closes #333` does not count.\n"
            "Refs example/repo#444 and https://github.com/example/repo/issues/555\n"
        )
        self.assertEqual(ai_review_merge.linked_issue_numbers(body, "example/repo"), [444, 555])
        self.assertEqual(ai_review_merge.linked_issue_numbers("Fixes other/repo#99", "example/repo"), [])

    def test_eligibility_rejects_head_mismatch_draft_skip_release_non_default_and_missing_issue(self):
        # TOCTOU head mismatch
        ok, reason = ai_review_merge.check_merge_eligibility(
            make_pr(head_sha=OTHER_SHA), repo="example/repo", expected_head_sha=HEAD_SHA
        )
        self.assertFalse(ok)
        self.assertIn("TOCTOU", reason)

        # Draft PR
        ok, _ = ai_review_merge.check_merge_eligibility(
            make_pr(draft=True), repo="example/repo", expected_head_sha=HEAD_SHA
        )
        self.assertFalse(ok)

        # ma-skip label
        ok, _ = ai_review_merge.check_merge_eligibility(
            make_pr(labels=["ma-skip"]), repo="example/repo", expected_head_sha=HEAD_SHA
        )
        self.assertFalse(ok)

        # release: PR
        ok, _ = ai_review_merge.check_merge_eligibility(
            make_pr(title="release: v1.2.3"), repo="example/repo", expected_head_sha=HEAD_SHA
        )
        self.assertFalse(ok)

        # non-default base branch
        ok, _ = ai_review_merge.check_merge_eligibility(
            make_pr(base_ref="dev", default_branch="main"), repo="example/repo", expected_head_sha=HEAD_SHA
        )
        self.assertFalse(ok)

        # Missing linked issue for human PR -> blocked; bot PR -> exempt
        ok, _ = ai_review_merge.check_merge_eligibility(
            make_pr(body="No issue linked"), repo="example/repo", expected_head_sha=HEAD_SHA
        )
        self.assertFalse(ok)
        ok, _ = ai_review_merge.check_merge_eligibility(
            make_pr(body="Automated bump", user_login="dependabot[bot]", user_type="Bot"),
            repo="example/repo",
            expected_head_sha=HEAD_SHA,
        )
        self.assertTrue(ok)

    def test_direct_squash_merge_when_required_checks_green_and_applies_ma_merged(self):
        gh = FakeMergeGitHubClient(
            pr=make_pr(),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
        )
        result = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(result["action"], "merged")
        self.assertEqual(len(gh.squash_merges), 1)
        self.assertEqual(gh.squash_merges[0]["head_sha"], HEAD_SHA)
        self.assertEqual(gh.squash_merges[0]["commit_title"], "fix(ci): handle edge case (#101)")
        self.assertEqual(gh.added_labels, [(101, ["ma-merged"])])
        self.assertEqual(gh.auto_merges, [])

    def test_enables_native_auto_merge_when_ci_required_is_pending(self):
        gh = FakeMergeGitHubClient(
            pr=make_pr(mergeable_state="blocked"),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "in_progress", "conclusion": None},
            ],
        )
        result = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(result["action"], "auto_merge_enabled")
        self.assertEqual(gh.squash_merges, [])
        self.assertEqual(len(gh.auto_merges), 1)
        self.assertEqual(gh.auto_merges[0]["expected_head_oid"], HEAD_SHA)
        self.assertEqual(gh.auto_merges[0]["node_id"], "PR_kwDO_fake_101")

    def test_blocks_when_changes_requested_or_public_gates_fail_or_ci_failed(self):
        # 1) Unresolved CHANGES_REQUESTED
        gh_cr = FakeMergeGitHubClient(
            pr=make_pr(),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
            reviews=[{"user": {"login": "reviewer"}, "state": "CHANGES_REQUESTED", "commit_id": HEAD_SHA}],
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh_cr,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(res["action"], "blocked")
        self.assertIn("CHANGES_REQUESTED", res["reason"])
        self.assertEqual(gh_cr.squash_merges, [])

        # 2) Public gate failure also revokes pre-existing native auto-merge.
        gh_gate = FakeMergeGitHubClient(
            pr=make_pr(auto_merge={"enabled_by": {"login": "maintainer"}}),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh_gate,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (False, ["privacy_check failed (exit 1)"]),
        )
        self.assertEqual(res["action"], "blocked")
        self.assertIn("privacy_check", res["reason"])
        self.assertTrue(res.get("disabled_preexisting_auto_merge"))
        self.assertEqual(gh_gate.disabled_auto_merges, ["PR_kwDO_fake_101"])
        self.assertEqual(gh_gate.squash_merges, [])

        # 3) CI required failed -> neither merge nor enable auto-merge
        gh_fail = FakeMergeGitHubClient(
            pr=make_pr(),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "failure"},
            ],
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh_fail,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(res["action"], "blocked")
        self.assertEqual(gh_fail.squash_merges, [])
        self.assertEqual(gh_fail.auto_merges, [])

    def test_behind_branch_waits_for_new_head_before_dispatching_downstream_workflows(self):
        # Async HTTP 202 update-branch: poll until head advances before dispatching ai-review + ci.
        gh = FakeMergeGitHubClient(
            pr=make_pr(mergeable_state="behind", same_repo=True),
            latest_pr=make_pr(head_sha=OTHER_SHA, mergeable_state="clean", same_repo=True),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
        )
        with mock.patch.object(ai_review_merge.time, "sleep"):
            res = ai_review_merge.run_exact_head_merge(
                make_merge_config(),
                gh_factory=lambda *a, **kw: gh,
                object_fetcher=lambda *a, **kw: (_ for _ in ()).throw(AssertionError("should not fetch when behind")),
            )
        self.assertEqual(res["action"], "updated_branch")
        self.assertEqual(res["new_head_sha"], OTHER_SHA)
        self.assertEqual(gh.updated_branches, [(101, HEAD_SHA)])
        self.assertEqual(
            gh.dispatched_workflows,
            [
                ("ai-review.yml", "main", {"pr_number": "101"}),
                ("ci.yml", "feature/branch", {}),
            ],
        )

        # If head never advances within timeout, do NOT dispatch workflows on the stale head.
        gh_stale = FakeMergeGitHubClient(
            pr=make_pr(mergeable_state="behind", same_repo=True),
            latest_pr=make_pr(head_sha=HEAD_SHA, mergeable_state="behind", same_repo=True),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
        )
        ticks = iter([0.0, 40.0, 40.0])
        with mock.patch.object(ai_review_merge.time, "monotonic", side_effect=lambda: next(ticks, 40.0)), mock.patch.object(
            ai_review_merge.time, "sleep"
        ):
            res_stale = ai_review_merge.run_exact_head_merge(
                make_merge_config(),
                gh_factory=lambda *a, **kw: gh_stale,
                object_fetcher=lambda *a, **kw: (_ for _ in ()).throw(AssertionError("should not fetch when behind")),
            )
        self.assertEqual(res_stale["action"], "updated_branch")
        self.assertIsNone(res_stale["new_head_sha"])
        self.assertEqual(gh_stale.dispatched_workflows, [])

    def test_direct_merge_dispatches_extensions_publish_when_extension_files_change(self):
        gh = FakeMergeGitHubClient(
            pr=make_pr(),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
            files=["extensions/health/manifest.json"],
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(res["action"], "merged")
        self.assertEqual(
            gh.dispatched_workflows,
            [
                ("ci.yml", "main", {"full": "false", "lanes": "auto", "base": BASE_SHA}),
                (
                    "extensions-publish.yml",
                    "main",
                    {
                        "phase": "packages",
                        "mode": "versions",
                        "confirm_cutover": "true",
                        "publish_catalog": "true",
                    },
                ),
            ],
        )

    def test_newer_in_progress_check_run_supersedes_older_completed_success(self):
        # An older completed success must NOT mask a newer in-progress rerun whose completed_at is None.
        runs = [
            {
                "id": 100,
                "name": "MA Review",
                "head_sha": HEAD_SHA,
                "status": "completed",
                "conclusion": "success",
                "started_at": "2027-01-02T01:00:00Z",
                "completed_at": "2027-01-02T01:05:00Z",
            },
            {
                "id": 200,
                "name": "MA Review",
                "head_sha": HEAD_SHA,
                "status": "in_progress",
                "conclusion": None,
                "started_at": "2027-01-02T02:00:00Z",
                "completed_at": None,
            },
            {
                "id": 101,
                "name": "CI required",
                "head_sha": HEAD_SHA,
                "status": "completed",
                "conclusion": "success",
                "started_at": "2027-01-02T01:00:00Z",
                "completed_at": "2027-01-02T01:06:00Z",
            },
            {
                "id": 201,
                "name": "CI required",
                "head_sha": HEAD_SHA,
                "status": "queued",
                "conclusion": None,
                "started_at": "2027-01-02T02:00:00Z",
                "completed_at": None,
            },
        ]
        ma_ok, _ = ai_review_merge.evaluate_ma_review_check(runs, HEAD_SHA)
        self.assertFalse(ma_ok)
        req_state, _ = ai_review_merge.classify_required_checks(runs, [], ("CI required",))
        self.assertEqual(req_state, "pending")
        action, _ = pr_maintenance.classify_missed_review_pr(
            make_pr(),
            runs,
            now=datetime(2027, 1, 2, 3, 0, 0, tzinfo=timezone.utc),
        )
        self.assertEqual(action, "skip")

    def test_toctou_revalidation_compares_live_branch_tip_and_rechecks_reviews(self):
        # 1) Live branch tip moves while public gates run -> blocked.
        gh_base = FakeMergeGitHubClient(
            pr=make_pr(),
            branch_tip_sha="f" * 40,
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh_base,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(res["action"], "blocked")
        self.assertIn("tip moved", res["reason"])
        self.assertEqual(gh_base.squash_merges, [])

        # 1b) Stale pr.base.sha when live tip still equals fetched_base_sha -> merges cleanly (no false block).
        stale_opening_base_pr = make_pr()
        stale_opening_base_pr["base"]["sha"] = "0" * 40
        gh_stale_meta = FakeMergeGitHubClient(
            pr=stale_opening_base_pr,
            branch_tip_sha=BASE_SHA,
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
        )
        res_ok = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh_stale_meta,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(res_ok["action"], "merged")

        # 2) Reviewer files CHANGES_REQUESTED while public gates run.
        gh_rev = FakeMergeGitHubClient(
            pr=make_pr(),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
            reviews=[],
            latest_reviews=[{"user": {"login": "reviewer"}, "state": "CHANGES_REQUESTED", "commit_id": HEAD_SHA}],
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh_rev,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(res["action"], "blocked")
        self.assertIn("CHANGES_REQUESTED", res["reason"])
        self.assertEqual(gh_rev.squash_merges, [])

    def test_refuses_native_auto_merge_when_branch_ruleset_does_not_enforce_required_check(self):
        gh = FakeMergeGitHubClient(
            pr=make_pr(mergeable_state="blocked"),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "in_progress", "conclusion": None},
            ],
            branch_required_checks={"MA Review"},  # missing "CI required"
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(res["action"], "deferred")
        self.assertIn("does not enforce required check", res["reason"])
        self.assertEqual(gh.auto_merges, [])

        # Also refuse native auto-merge when require_local_gate=True and branch ruleset lacks persona/local-gate,
        # AND revoke any pre-existing unsafe native auto-merge request.
        gh_lg = FakeMergeGitHubClient(
            pr=make_pr(mergeable_state="blocked", auto_merge={"enabled_by": {"login": "maintainer"}}),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "in_progress", "conclusion": None},
            ],
            detailed_statuses=[
                {
                    "context": "persona/local-gate",
                    "state": "success",
                    "description": "EXIT_CODE=0",
                    "creator": {"login": "maintainer"},
                }
            ],
            collaborator_permissions={"maintainer": "admin"},
            branch_required_checks={"CI required", "MA Review"},  # missing persona/local-gate
        )
        res_lg = ai_review_merge.run_exact_head_merge(
            make_merge_config(require_local_gate=True),
            gh_factory=lambda *a, **kw: gh_lg,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(res_lg["action"], "deferred")
        self.assertTrue(res_lg["disabled_preexisting_auto_merge"])
        self.assertEqual(gh_lg.disabled_auto_merges, ["PR_kwDO_fake_101"])
        self.assertIn("persona/local-gate", res_lg["reason"])
        self.assertEqual(gh_lg.auto_merges, [])

    def test_local_gate_attestation_blocks_missing_or_non_writer_and_allows_verified_writer(self):
        # Missing status -> blocked
        gh_missing = FakeMergeGitHubClient(
            pr=make_pr(),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
            detailed_statuses=[],
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(require_local_gate=True),
            gh_factory=lambda *a, **kw: gh_missing,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(res["action"], "blocked")
        self.assertIn("persona/local-gate", res["reason"])

        # Non-writer creator -> blocked
        gh_non_writer = FakeMergeGitHubClient(
            pr=make_pr(),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
            detailed_statuses=[
                {
                    "context": "persona/local-gate",
                    "state": "success",
                    "description": "EXIT_CODE=0",
                    "creator": {"login": "external-user"},
                }
            ],
            collaborator_permissions={"external-user": "read"},
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(require_local_gate=True),
            gh_factory=lambda *a, **kw: gh_non_writer,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(res["action"], "blocked")
        self.assertIn("lacks write permission", res["reason"])

        # Verified writer with EXIT_CODE=0 -> merges
        gh_ok = FakeMergeGitHubClient(
            pr=make_pr(),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
            detailed_statuses=[
                {
                    "context": "persona/local-gate",
                    "state": "success",
                    "description": "EXIT_CODE=0",
                    "creator": {"login": "maintainer"},
                }
            ],
            collaborator_permissions={"maintainer": "admin"},
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(require_local_gate=True),
            gh_factory=lambda *a, **kw: gh_ok,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(res["action"], "merged")

    def test_fork_conflict_posts_idempotent_comment_once_per_head(self):
        gh = FakeMergeGitHubClient(
            pr=make_pr(mergeable=False, mergeable_state="dirty", same_repo=False),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
        )
        first = ai_review_merge.run_exact_head_merge(make_merge_config(), gh_factory=lambda *a, **kw: gh)
        self.assertEqual(first["action"], "conflict_notified")
        self.assertEqual(len(gh.created_comments), 1)
        self.assertIn(ai_review_merge.conflict_marker(HEAD_SHA), gh.created_comments[0][1])

        # Second invocation on the same head must be idempotent and post nothing.
        second = ai_review_merge.run_exact_head_merge(make_merge_config(), gh_factory=lambda *a, **kw: gh)
        self.assertEqual(second["action"], "conflict_already_notified")
        self.assertEqual(len(gh.created_comments), 1)

    def test_trusted_public_gates_adapt_when_optional_scripts_absent_and_fail_closed_on_wire_types(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo_root = Path(tmp)
            (repo_root / "scripts").mkdir(parents=True)
            (repo_root / "scripts" / "privacy_check.py").write_text("# stub\n", encoding="utf-8")
            seen_cmds: list[list[str]] = []

            def fake_run(cmd, *args, **kwargs):
                seen_cmds.append(list(cmd))
                return subprocess.CompletedProcess(cmd, 0, stdout="ok", stderr="")

            ok, failures = ai_review_merge.run_trusted_public_gates(
                repo_root,
                base_sha=BASE_SHA,
                head_sha=HEAD_SHA,
                squash_message="feat: test (#1)\n\nFixes #2",
                repo_kind="auto",
                run_cmd=fake_run,
                which_fn=lambda _: None,
            )
            self.assertTrue(ok, failures)
            self.assertEqual(len(seen_cmds), 1)
            self.assertTrue(seen_cmds[0][3].endswith("scripts/privacy_check.py"))

            # When merge_wire_types.py exists, invoke it even if `go` is absent so it fails closed on Go changes.
            (repo_root / "scripts" / "ci").mkdir(parents=True)
            (repo_root / "scripts" / "ci" / "merge_wire_types.py").write_text("# stub\n", encoding="utf-8")
            seen_cmds.clear()

            def fake_run_wire_fail(cmd, *args, **kwargs):
                seen_cmds.append(list(cmd))
                if any(str(part).endswith("merge_wire_types.py") for part in cmd):
                    return subprocess.CompletedProcess(cmd, 1, stdout="", stderr="go is not on PATH")
                return subprocess.CompletedProcess(cmd, 0, stdout="ok", stderr="")

            ok, failures = ai_review_merge.run_trusted_public_gates(
                repo_root,
                base_sha=BASE_SHA,
                head_sha=HEAD_SHA,
                squash_message="feat: test (#1)\n\nFixes #2",
                repo_kind="auto",
                run_cmd=fake_run_wire_fail,
                which_fn=lambda _: None,
            )
            self.assertFalse(ok)
            self.assertTrue(any("merge_wire_types failed" in msg for msg in failures))

    def test_behind_maintainer_editable_fork_is_deferred_not_updated_silently(self):
        gh = FakeMergeGitHubClient(
            pr=make_pr(mergeable_state="behind", same_repo=False, maintainer_can_modify=True),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh,
            object_fetcher=lambda *a, **kw: (_ for _ in ()).throw(AssertionError("should not fetch when deferred")),
        )
        self.assertEqual(res["action"], "deferred")
        self.assertIn("cross-repository fork", res["reason"])
        self.assertEqual(gh.updated_branches, [])

    def test_core_admission_metadata_blocks_missing_label_or_incomplete_q1_q3(self):
        # Mock git diff returning a real tier-core file from schema/core-paths.txt.
        fake_diff = subprocess.CompletedProcess(
            ["git"], 0, stdout=b"server/internal/proto/proto.go\x00", stderr=b""
        )
        with mock.patch.object(ai_review_merge.subprocess, "run", return_value=fake_diff):
            ok, reason = ai_review_merge.check_core_admission_metadata(
                ROOT,
                base_sha=BASE_SHA,
                head_sha=HEAD_SHA,
                pr=make_pr(labels=[], body="Fixes #1\n\nNo core section."),
            )
            self.assertFalse(ok)
            self.assertIn("core-change", reason)
            self.assertIn("Q1/Q2/Q3", reason)

            # Only Q1 answered (Q2 and Q3 missing or placeholder) must fail closed.
            ok_partial, reason_partial = ai_review_merge.check_core_admission_metadata(
                ROOT,
                base_sha=BASE_SHA,
                head_sha=HEAD_SHA,
                pr=make_pr(
                    labels=["core-change"],
                    body=(
                        "Fixes #1\n\n## Why this must change the core\n\n"
                        "- Q1: Shared wire protocol field.\n"
                        "- Q2: n/a\n"
                    ),
                ),
            )
            self.assertFalse(ok_partial)
            self.assertIn("Q2/Q3", reason_partial)

            # Uncommented PR-template question prompts without real answers must fail closed.
            ok_prompts, reason_prompts = ai_review_merge.check_core_admission_metadata(
                ROOT,
                base_sha=BASE_SHA,
                head_sha=HEAD_SHA,
                pr=make_pr(
                    labels=["core-change"],
                    body=(
                        "Fixes #1\n\n## Why this must change the core\n\n"
                        "Q1. Why can this neither extend an existing extensions/<id>/ nor ship as a new standalone "
                        "extensions/<id>/ using the existing extension points and scopes? Name the missing capability "
                        "or hard requirement.\n"
                        "Q2. Why can it not be split into a minimal generic Core seam (an experimental single-domain "
                        "seam is allowed) plus the business logic in an existing or new extensions/<id>/?\n"
                        "Q3. Confirm the change does not hardcode one channel, one vendor or one vertical workflow "
                        "into Core; name the domain-neutral capability it adds (domain-noun strip test).\n"
                    ),
                ),
            )
            self.assertFalse(ok_prompts)
            self.assertIn("Q1/Q2/Q3", reason_prompts)

            # Wrapped PR-template question prompts across multiple lines must also fail closed.
            ok_wrapped, reason_wrapped = ai_review_merge.check_core_admission_metadata(
                ROOT,
                base_sha=BASE_SHA,
                head_sha=HEAD_SHA,
                pr=make_pr(
                    labels=["core-change"],
                    body=(
                        "Fixes #1\n\n## Why this must change the core\n\n"
                        "Q1. Why can this neither extend an existing extensions/<id>/ nor ship as a new standalone\n"
                        "extensions/<id>/ using the existing extension points and scopes?\n"
                        "Name the missing capability or hard requirement.\n"
                        "Q2. Why can it not be split into a minimal generic Core seam\n"
                        "(an experimental single-domain seam is allowed) plus the business logic in an existing or new extensions/<id>/?\n"
                        "Q3. Confirm the change does not hardcode one channel, one vendor or one vertical workflow\n"
                        "into Core; name the domain-neutral capability it adds (domain-noun strip test).\n"
                    ),
                ),
            )
            self.assertFalse(ok_wrapped)
            self.assertIn("Q1/Q2/Q3", reason_wrapped)

            # Complete Q1, Q2, Q3 answers pass.
            ok_good, _ = ai_review_merge.check_core_admission_metadata(
                ROOT,
                base_sha=BASE_SHA,
                head_sha=HEAD_SHA,
                pr=make_pr(
                    labels=["core-change"],
                    body=(
                        "Fixes #1\n\n## Why this must change the core\n\n"
                        "- **Q1**: Existing extension points cannot expose the hub wire envelope.\n"
                        "- **Q2**: Splitting still requires the shared protocol struct in proto.go.\n"
                        "- **Q3**: Domain-neutral transport field with no vendor or vertical hardcoding.\n"
                    ),
                ),
            )
            self.assertTrue(ok_good)

    def test_pr_text_check_blocks_non_english_title_or_body(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo_root = Path(tmp)
            hooks_dir = repo_root / "scripts" / "hooks"
            hooks_dir.mkdir(parents=True)
            (hooks_dir / "pr_text_check.py").write_text(
                (ROOT / "scripts" / "hooks" / "pr_text_check.py").read_text(encoding="utf-8"),
                encoding="utf-8",
            )
            ok_bad, failures_bad = ai_review_merge.run_trusted_public_gates(
                repo_root,
                base_sha=BASE_SHA,
                head_sha=HEAD_SHA,
                squash_message="修复边界问题 (#1)\n\nFixes #2",
                repo="example/repo",
                pr_title="修复边界问题",
                pr_body="Fixes #2",
                is_bot=False,
                repo_kind="auto",
            )
            self.assertFalse(ok_bad)
            self.assertTrue(any("pr_text_check failed" in f for f in failures_bad))

            ok_good, failures_good = ai_review_merge.run_trusted_public_gates(
                repo_root,
                base_sha=BASE_SHA,
                head_sha=HEAD_SHA,
                squash_message="fix: handle edge case (#1)\n\nFixes #2",
                repo="example/repo",
                pr_title="fix: handle edge case",
                pr_body="Fixes #2",
                is_bot=False,
                repo_kind="auto",
            )
            self.assertTrue(ok_good, failures_good)

    def test_resolve_require_local_gate_stays_mandatory_for_persona_and_configurable_for_generic(self):
        # Persona repo (with schema/core-paths.txt) ALWAYS requires local-gate, even if env says false.
        self.assertTrue(
            ai_review_merge.resolve_require_local_gate(
                repo="nwverse/persona", repo_kind="auto", root=ROOT, env_value=None
            )
        )
        self.assertTrue(
            ai_review_merge.resolve_require_local_gate(
                repo="nwverse/persona", repo_kind="auto", root=ROOT, env_value="false"
            )
        )
        # Generic repository without schema/core-paths.txt defaults to False and respects opt-in true.
        with tempfile.TemporaryDirectory() as tmp:
            self.assertFalse(
                ai_review_merge.resolve_require_local_gate(
                    repo="nwverse/persona-extensions", repo_kind="auto", root=Path(tmp), env_value=None
                )
            )
            self.assertTrue(
                ai_review_merge.resolve_require_local_gate(
                    repo="nwverse/persona-extensions", repo_kind="auto", root=Path(tmp), env_value="true"
                )
            )

    def test_extensions_pr_disables_preexisting_auto_merge_and_defers_fail_closed(self):
        gh = FakeMergeGitHubClient(
            pr=make_pr(mergeable_state="blocked", auto_merge={"enabled_by": {"login": "maintainer"}}),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "in_progress", "conclusion": None},
            ],
            files=["extensions/health/manifest.json"],
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh,
            object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
            gate_runner=lambda *a, **kw: (True, []),
            core_admission_checker=_pass_core_admission,
        )
        self.assertEqual(res["action"], "deferred")
        self.assertTrue(res["disabled_preexisting_auto_merge"])
        self.assertEqual(gh.disabled_auto_merges, ["PR_kwDO_fake_101"])
        self.assertIn("extension publication paths", res["reason"])
        self.assertEqual(gh.auto_merges, [])

    def test_list_reviews_fails_closed_when_pagination_truncated(self):
        def fake_req(method, url, **kwargs):
            if "per_page=1&page=201" in url:
                return 200, [{"id": 999}]
            return 200, [{"id": i, "state": "COMMENTED"} for i in range(100)]

        client = ai_review_merge.GitHubMergeClient("example/repo", "tok", request_fn=fake_req)
        with self.assertRaisesRegex(ai_review_merge.MergeGateError, "exceed pagination limit"):
            client.list_reviews(101, max_pages=2)

        # If both git diff and PR files API fail, direct merge and native auto-merge must defer fail-closed.
        class FailingFilesGH(FakeMergeGitHubClient):
            def list_pull_files(self, pr_number: int) -> list[str]:
                raise ai_review_merge.MergeGateError("HTTP 503 files API unavailable")

        gh_fail_direct = FailingFilesGH(
            pr=make_pr(mergeable_state="clean"),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
        )
        with mock.patch.object(ai_review_merge, "list_changed_files_from_git", return_value=None):
            res_direct = ai_review_merge.run_exact_head_merge(
                make_merge_config(),
                gh_factory=lambda *a, **kw: gh_fail_direct,
                object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
                gate_runner=lambda *a, **kw: (True, []),
                core_admission_checker=_pass_core_admission,
            )
        self.assertEqual(res_direct["action"], "deferred")
        self.assertIn("could not determine changed paths", res_direct["reason"])
        self.assertEqual(gh_fail_direct.squash_merges, [])

        gh_fail_am = FailingFilesGH(
            pr=make_pr(mergeable_state="blocked"),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
                {"id": 2, "name": "CI required", "head_sha": HEAD_SHA, "status": "in_progress", "conclusion": None},
            ],
        )
        with mock.patch.object(ai_review_merge, "list_changed_files_from_git", return_value=None):
            res_am = ai_review_merge.run_exact_head_merge(
                make_merge_config(),
                gh_factory=lambda *a, **kw: gh_fail_am,
                object_fetcher=lambda *a, **kw: (BASE_SHA, HEAD_SHA),
                gate_runner=lambda *a, **kw: (True, []),
                core_admission_checker=_pass_core_admission,
            )
        self.assertEqual(res_am["action"], "deferred")
        self.assertIn("could not determine changed paths", res_am["reason"])
        self.assertEqual(gh_fail_am.auto_merges, [])


    def test_sanitize_gate_env_strips_tokens_and_secrets_from_subprocesses(self):
        dirty = {
            "PATH": "/usr/bin",
            "HOME": "/tmp/home",
            "GITHUB_TOKEN": "ghs_secret_write_token",
            "GH_TOKEN": "ghp_secret",
            "ACTIONS_RUNTIME_TOKEN": "rt_secret",
            "PERSONASIDE_BOT_PRIVATE_KEY": "pem",
            "MA_REVIEW_ARK_API_KEY": "ark_key",
            "CUSTOM_SECRET_VALUE": "nope",
        }
        cleaned = ai_review_merge._sanitize_gate_env(ROOT, base_env=dirty)
        self.assertEqual(cleaned["PATH"], "/usr/bin")
        self.assertEqual(cleaned["PYTHONUTF8"], "1")
        for forbidden in (
            "GITHUB_TOKEN",
            "GH_TOKEN",
            "ACTIONS_RUNTIME_TOKEN",
            "PERSONASIDE_BOT_PRIVATE_KEY",
            "MA_REVIEW_ARK_API_KEY",
            "CUSTOM_SECRET_VALUE",
        ):
            self.assertNotIn(forbidden, cleaned)


class PRMaintenanceTests(unittest.TestCase):
    def test_stale_cleanup_double_reads_live_pr_exempts_drafts_ma_skip_and_continuations(self):
        now = datetime(2027, 1, 20, 12, 0, 0, tzinfo=timezone.utc)
        old_ts = (now - timedelta(days=9)).strftime("%Y-%m-%dT%H:%M:%SZ")
        fresh_ts = (now - timedelta(days=2)).strftime("%Y-%m-%dT%H:%M:%SZ")

        open_prs = [
            make_pr(number=10, draft=False, updated_at=old_ts),  # stale non-draft -> close
            make_pr(number=11, labels=["ma-skip"], updated_at=old_ts),  # exempt via ma-skip
            make_pr(number=12, updated_at=old_ts),  # revived during scan -> live re-read saves it
            make_pr(number=13, updated_at=fresh_ts),  # fresh -> untouched
            make_pr(number=14, draft=True, updated_at=old_ts),  # draft -> exempt
            make_pr(number=15, draft=False, updated_at=old_ts),  # has open continuation #16 -> exempt
            make_pr(number=16, title="fix: continue #15 verification repair", updated_at=fresh_ts),
        ]
        live_prs = {
            10: make_pr(number=10, draft=False, updated_at=old_ts),
            12: make_pr(number=12, updated_at=fresh_ts),  # revived!
        }
        gh = FakeMaintenanceGitHubClient(open_prs=open_prs, live_prs=live_prs)
        cfg = pr_maintenance.MaintenanceConfig(
            repo="example/repo",
            token="ghs_tok",
            root=ROOT,
            stale_days=7,
            max_dispatches=0,
            dry_run=False,
        )
        summary = pr_maintenance.run_maintenance(cfg, now=now, gh_factory=lambda *a, **kw: gh)
        self.assertEqual(summary["stale"]["candidates"], [10, 12])
        self.assertEqual(summary["stale"]["closed"], [10])
        self.assertEqual(summary["stale"]["rechecked_active"], [12])
        # PR #10 is re-read before writing AND immediately before closing (so 10 appears twice).
        self.assertEqual(gh.get_pr_calls, [10, 10, 12])
        self.assertEqual(gh.ensured_labels, ["stale"])
        self.assertEqual(gh.added_labels, [(10, ["stale"])])
        self.assertEqual(gh.closed_prs, [10])
        self.assertEqual(len(gh.created_comments), 1)
        self.assertIn(pr_maintenance.STALE_CLOSE_MARKER, gh.created_comments[0][1])

    def test_stale_cleanup_aborts_close_when_activity_arrives_after_notice_and_handles_continuation_titles(self):
        now = datetime(2027, 1, 20, 12, 0, 0, tzinfo=timezone.utc)
        old_ts = (now - timedelta(days=9)).strftime("%Y-%m-%dT%H:%M:%SZ")
        fresh_ts = (now - timedelta(minutes=1)).strftime("%Y-%m-%dT%H:%M:%SZ")

        # PR #40 has a continuation referenced only in title ("Continuation of #40") -> exempt.
        # PR #41 receives a new contributor comment during notice write -> final re-read aborts close.
        open_prs = [
            make_pr(number=40, updated_at=old_ts),
            make_pr(number=41, updated_at=old_ts),
            make_pr(number=42, title="Continuation of #40", body="", updated_at=fresh_ts),
        ]

        class RaceGH(FakeMaintenanceGitHubClient):
            def create_issue_comment(self, pr_number: int, body: str) -> dict:
                res = super().create_issue_comment(pr_number, body)
                if pr_number == 41:
                    # Simulate a contributor comment landing right after the stale notice.
                    self.comments_by_pr.setdefault(41, []).append(
                        {"id": 99, "body": "Working on this now!", "created_at": fresh_ts, "updated_at": fresh_ts}
                    )
                return res

        gh = RaceGH(open_prs=open_prs)
        cfg = pr_maintenance.MaintenanceConfig(
            repo="example/repo",
            token="ghs_tok",
            root=ROOT,
            stale_days=7,
            max_dispatches=0,
            dry_run=False,
        )
        summary = pr_maintenance.run_maintenance(cfg, now=now, gh_factory=lambda *a, **kw: gh)
        self.assertEqual(summary["stale"]["candidates"], [41])
        self.assertEqual(summary["stale"]["closed"], [])
        self.assertEqual(summary["stale"]["rechecked_active"], [41])
        self.assertEqual(gh.closed_prs, [])

        # Inline review-thread reply counts as substantive activity; editing an old comment's updated_at does not.
        pr_inline_reply = make_pr(number=43, updated_at=old_ts)
        pr_inline_reply["created_at"] = old_ts
        pr_edited_old_comment = make_pr(number=44, updated_at=fresh_ts)
        pr_edited_old_comment["created_at"] = old_ts
        gh2 = FakeMaintenanceGitHubClient(
            open_prs=[pr_inline_reply, pr_edited_old_comment],
            review_comments_by_pr={43: [{"id": 7, "body": "Addressed in next push", "created_at": fresh_ts}]},
            comments_by_pr={
                44: [{"id": 8, "body": "old note", "created_at": old_ts, "updated_at": fresh_ts}],
            },
        )
        summary2 = pr_maintenance.run_maintenance(cfg, now=now, gh_factory=lambda *a, **kw: gh2)
        self.assertEqual(summary2["stale"]["closed"], [44])
        self.assertEqual(summary2["stale"]["rechecked_active"], [43])
        self.assertEqual(gh2.closed_prs, [44])

        # Force-push/reset that changes head SHA to an older commit still counts as live progress.
        pr_rebased = make_pr(number=45, head_sha=HEAD_SHA, updated_at=old_ts)
        pr_rebased["created_at"] = old_ts
        pr_rebased_live = make_pr(number=45, head_sha=OTHER_SHA, updated_at=old_ts)
        pr_rebased_live["created_at"] = old_ts
        gh3 = FakeMaintenanceGitHubClient(
            open_prs=[pr_rebased],
            live_prs={45: pr_rebased_live},
            commits_by_sha={OTHER_SHA: {"sha": OTHER_SHA, "commit": {"committer": {"date": old_ts}}}},
        )
        summary3 = pr_maintenance.run_maintenance(cfg, now=now, gh_factory=lambda *a, **kw: gh3)
        self.assertEqual(summary3["stale"]["closed"], [])
        self.assertEqual(summary3["stale"]["rechecked_active"], [45])
        self.assertEqual(gh3.closed_prs, [])

        # Spoofed marker from an untrusted user must NOT suppress our stale/conflict notice.
        self.assertFalse(
            ai_review_merge.has_conflict_comment_for_head(
                [{"user": {"login": "random-user"}, "body": ai_review_merge.conflict_marker(HEAD_SHA)}],
                HEAD_SHA,
            )
        )
        self.assertFalse(
            pr_maintenance.has_stale_close_comment(
                [{"user": {"login": "random-user"}, "body": pr_maintenance.STALE_CLOSE_MARKER}]
            )
        )

        # Force-push timeline event with an old-date commit still counts as fresh progress across runs.
        pr_force_pushed = make_pr(number=46, head_sha=HEAD_SHA, updated_at=old_ts)
        pr_force_pushed["created_at"] = old_ts
        gh4 = FakeMaintenanceGitHubClient(
            open_prs=[pr_force_pushed],
            commits_by_sha={HEAD_SHA: {"sha": HEAD_SHA, "commit": {"committer": {"date": old_ts}}}},
            timeline_by_pr={46: [{"event": "head_ref_force_pushed", "created_at": fresh_ts}]},
        )
        summary4 = pr_maintenance.run_maintenance(cfg, now=now, gh_factory=lambda *a, **kw: gh4)
        self.assertEqual(summary4["stale"]["closed"], [])
        self.assertEqual(summary4["stale"]["rechecked_active"], [46])
        self.assertEqual(gh4.closed_prs, [])

    def test_main_ci_backfill_supplies_first_parent_base_and_comment_pagination_fails_closed(self):
        tip = "e" * 40
        parent = "d" * 40
        gh = FakeMaintenanceGitHubClient(
            open_prs=[],
            branch_tip_sha=tip,
            check_runs_by_sha={tip: []},
            commits_by_sha={tip: {"sha": tip, "parents": [{"sha": parent}]}},
        )
        cfg = pr_maintenance.MaintenanceConfig(
            repo="example/repo",
            token="ghs_tok",
            root=ROOT,
            dry_run=False,
        )
        summary = pr_maintenance.run_maintenance(cfg, gh_factory=lambda *a, **kw: gh)
        self.assertTrue(summary["main_ci"]["dispatched"])
        self.assertEqual(
            gh.dispatched,
            [("ci.yml", "main", {"full": "false", "lanes": "auto", "base": parent})],
        )

        # list_issue_comments fails closed on truncation beyond max_pages*100.
        def fake_req(method, url, **kwargs):
            if "per_page=1&page=201" in url:
                return 200, [{"id": 999}]
            return 200, [{"id": i, "body": "hi"} for i in range(100)]

        client = ai_review_merge.GitHubMergeClient("example/repo", "tok", request_fn=fake_req)
        with self.assertRaisesRegex(ai_review_merge.MergeGateError, "exceed pagination limit"):
            client.list_issue_comments(101, max_pages=2)

    def test_stale_cleanup_dry_run_makes_zero_writes(self):
        now = datetime(2027, 1, 20, 12, 0, 0, tzinfo=timezone.utc)
        old_ts = (now - timedelta(days=20)).strftime("%Y-%m-%dT%H:%M:%SZ")
        gh = FakeMaintenanceGitHubClient(open_prs=[make_pr(number=20, updated_at=old_ts)])
        cfg = pr_maintenance.MaintenanceConfig(
            repo="example/repo",
            token="ghs_tok",
            root=ROOT,
            stale_days=14,
            max_dispatches=5,
            dry_run=True,
        )
        summary = pr_maintenance.run_maintenance(cfg, now=now, gh_factory=lambda *a, **kw: gh)
        self.assertEqual(summary["stale"]["closed"], [20])
        self.assertEqual(gh.ensured_labels, [])
        self.assertEqual(gh.added_labels, [])
        self.assertEqual(gh.created_comments, [])
        self.assertEqual(gh.closed_prs, [])
        self.assertEqual(gh.dispatched, [])

    def test_missed_review_sweep_respects_batch_cap_cooldown_and_auto_merge_backfill(self):
        now = datetime(2027, 1, 20, 12, 0, 0, tzinfo=timezone.utc)
        fresh_ts = (now - timedelta(hours=2)).strftime("%Y-%m-%dT%H:%M:%SZ")
        old_fail_ts = (now - timedelta(minutes=90)).strftime("%Y-%m-%dT%H:%M:%SZ")
        recent_fail_ts = (now - timedelta(minutes=15)).strftime("%Y-%m-%dT%H:%M:%SZ")

        sha_missing_1 = "1" * 40
        sha_retry_ok = "2" * 40
        sha_cooldown = "3" * 40
        sha_over_cap = "4" * 40
        sha_passed = "5" * 40

        open_prs = [
            make_pr(number=31, head_sha=sha_missing_1, updated_at=fresh_ts),
            make_pr(number=32, head_sha=sha_retry_ok, updated_at=fresh_ts),
            make_pr(number=33, head_sha=sha_cooldown, updated_at=fresh_ts),
            make_pr(number=34, head_sha=sha_over_cap, updated_at=fresh_ts),
            make_pr(number=35, head_sha=sha_passed, updated_at=fresh_ts, auto_merge=None),
        ]
        checks = {
            sha_missing_1: [],
            sha_retry_ok: [
                {
                    "id": 1,
                    "name": "MA Review",
                    "head_sha": sha_retry_ok,
                    "status": "completed",
                    "conclusion": "failure",
                    "completed_at": old_fail_ts,
                }
            ],
            sha_cooldown: [
                {
                    "id": 2,
                    "name": "MA Review",
                    "head_sha": sha_cooldown,
                    "status": "completed",
                    "conclusion": "failure",
                    "completed_at": recent_fail_ts,
                }
            ],
            sha_over_cap: [],
            sha_passed: [
                {
                    "id": 3,
                    "name": "MA Review",
                    "head_sha": sha_passed,
                    "status": "completed",
                    "conclusion": "success",
                    "completed_at": fresh_ts,
                }
            ],
        }
        gh = FakeMaintenanceGitHubClient(open_prs=open_prs, check_runs_by_sha=checks)
        backfilled: list[int] = []

        def fake_merge(merge_cfg):
            backfilled.append(merge_cfg.pr_number)
            return {"action": "auto_merge_enabled"}

        cfg = pr_maintenance.MaintenanceConfig(
            repo="example/repo",
            token="ghs_tok",
            root=ROOT,
            max_dispatches=2,
            retry_cooldown_minutes=60,
            auto_merge_enabled=True,
            dry_run=False,
        )
        summary = pr_maintenance.run_maintenance(
            cfg,
            now=now,
            gh_factory=lambda *a, **kw: gh,
            merge_runner=fake_merge,
        )
        self.assertEqual(summary["sweep"]["dispatched"], [31, 32])
        self.assertEqual(summary["sweep"]["dispatched_ci"], [31, 32])
        self.assertEqual(summary["sweep"]["skipped_over_budget"], [34])
        self.assertEqual(backfilled, [35])
        self.assertEqual(
            gh.dispatched,
            [
                ("ci.yml", "feature/branch", {}),
                ("ai-review.yml", "main", {"pr_number": "31"}),
                ("ci.yml", "feature/branch", {}),
                ("ai-review.yml", "main", {"pr_number": "32"}),
            ],
        )

    def test_pr_maintenance_workflow_enforces_security_boundaries(self):
        wf_path = ROOT / ".github" / "workflows" / "pr-maintenance.yml"
        wf = yaml.load(wf_path.read_text(encoding="utf-8"), Loader=yaml.BaseLoader)
        triggers = wf["on"]
        self.assertEqual(set(triggers), {"schedule", "workflow_dispatch"})
        self.assertNotIn("pull_request_target", triggers)
        self.assertIn("dry_run", triggers["workflow_dispatch"]["inputs"])
        self.assertEqual(wf["permissions"], {})
        job = wf["jobs"]["maintain"]
        self.assertEqual(job["runs-on"], "persona-linux-fast")
        self.assertIn("github.event.repository.default_branch", job["if"])
        self.assertEqual(
            job["permissions"],
            {
                "actions": "write",
                "checks": "read",
                "contents": "write",
                "issues": "write",
                "pull-requests": "write",
                "statuses": "read",
            },
        )
        checkouts = [s for s in job["steps"] if str(s.get("uses", "")).startswith("actions/checkout@")]
        self.assertEqual(len(checkouts), 1)
        self.assertEqual(checkouts[0]["with"]["ref"], "${{ github.event.repository.default_branch }}")
        self.assertEqual(checkouts[0]["with"]["persist-credentials"], "false")

    def test_unknown_mergeability_revokes_preexisting_auto_merge_and_draft_continuation_does_not_exempt(self):
        # 1) mergeable=None / unknown with pre-existing auto_merge must revoke auto_merge before deferring.
        gh_unk = FakeMergeGitHubClient(
            pr=make_pr(mergeable=None, mergeable_state="unknown", auto_merge={"enabled_by": {"login": "maintainer"}}),
            check_runs=[
                {"id": 1, "name": "MA Review", "head_sha": HEAD_SHA, "status": "completed", "conclusion": "success"},
            ],
        )
        res = ai_review_merge.run_exact_head_merge(
            make_merge_config(),
            gh_factory=lambda *a, **kw: gh_unk,
        )
        self.assertEqual(res["action"], "deferred")
        self.assertTrue(res["disabled_preexisting_auto_merge"])
        self.assertEqual(gh_unk.disabled_auto_merges, ["PR_kwDO_fake_101"])

        # 2) Draft continuation PR or non-containing head must NOT exempt a stale target PR.
        now = datetime(2027, 1, 20, 12, 0, 0, tzinfo=timezone.utc)
        old_ts = (now - timedelta(days=9)).strftime("%Y-%m-%dT%H:%M:%SZ")
        fresh_ts = (now - timedelta(days=1)).strftime("%Y-%m-%dT%H:%M:%SZ")
        pr_target_draft_cont = make_pr(number=60, head_sha="6" * 40, updated_at=old_ts)
        pr_target_draft_cont["created_at"] = old_ts
        pr_draft_cont = make_pr(
            number=61,
            draft=True,
            title="fix: continue #60 verification repair",
            head_sha="6" * 40,
            updated_at=fresh_ts,
        )
        pr_target_unrelated_head = make_pr(number=62, head_sha="7" * 40, updated_at=old_ts)
        pr_target_unrelated_head["created_at"] = old_ts
        pr_non_containing_cont = make_pr(
            number=63,
            draft=False,
            title="Continuation of #62",
            head_sha="8" * 40,  # does not contain 7*40
            updated_at=fresh_ts,
        )
        gh_cont = FakeMaintenanceGitHubClient(
            open_prs=[pr_target_draft_cont, pr_draft_cont, pr_target_unrelated_head, pr_non_containing_cont]
        )
        cfg = pr_maintenance.MaintenanceConfig(
            repo="example/repo",
            token="ghs_tok",
            root=ROOT,
            stale_days=7,
            max_dispatches=0,
            dry_run=False,
        )
        summary = pr_maintenance.run_maintenance(cfg, now=now, gh_factory=lambda *a, **kw: gh_cont)
        self.assertEqual(summary["stale"]["closed"], [60, 62])


class MergeProtocolModelBasedTests(unittest.TestCase):
    """Bounded seeded model-based concurrency verification for exact-head merge + maintenance (REVIEW.md:59-64).

    Models interleaved state transitions across concurrent writers:
    - PR head advances (contributor push / async update-branch)
    - Target branch (`main`) tip advances mid-gate (TOCTOU)
    - Late `CHANGES_REQUESTED` review arrives mid-gate
    - `persona/local-gate` flips between missing / failed / writer-verified
    - `CI required` transitions between pending / failed / green
    - Pre-existing native `auto_merge` enabled externally
    - Extension publication paths present vs. absent
    - Overlapping `run_exact_head_merge` and `pr_maintenance` invocations

    Asserts four safety invariants across every explored interleaving:
    I1 (Exact-head & live-base): A squash merge NEVER lands on a moved head or moved live base tip.
    I2 (Mandatory gates): A squash merge NEVER lands without green MA Review, green CI required,
       zero unresolved CHANGES_REQUESTED, passing public/Core gates, and verified persona/local-gate.
    I3 (No armed unsafe auto-merge): Whenever any gate blocks or defers, no pre-existing native
       `auto_merge` request remains armed afterwards.
    I4 (Post-merge publication): Any merged extension-path PR ALWAYS dispatches `extensions-publish.yml`,
       and native auto-merge is NEVER enabled on an extension-path PR.
    """

    def test_seeded_concurrency_interleavings_preserve_exact_head_and_gate_invariants(self):
        rng = random.Random(20270102)
        for seed_idx in range(120):
            reviewed_head = f"{seed_idx + 1:040x}"
            base_tip_initial = f"{1000 + seed_idx:040x}"
            head_moves_mid_gate = rng.choice([False, False, True])
            base_moves_mid_gate = rng.choice([False, False, True])
            late_changes_requested = rng.choice([False, False, True])
            public_gates_pass = rng.choice([True, True, False])
            core_admission_pass = rng.choice([True, True, False])
            local_gate_state = rng.choice(["verified", "missing", "failed", "non_writer"])
            ci_state = rng.choice(["success", "in_progress", "failure"])
            ruleset_enforces_local_gate = rng.choice([True, False])
            ruleset_enforces_ci = rng.choice([True, True, False])
            touches_ext = rng.choice([True, False])
            preexisting_auto_merge = rng.choice([True, False])
            mergeability = rng.choice(["clean", "behind", "dirty", "unknown"])

            live_head_after = f"{5000 + seed_idx:040x}" if head_moves_mid_gate else reviewed_head
            live_base_after = f"{9000 + seed_idx:040x}" if base_moves_mid_gate else base_tip_initial

            initial_pr = make_pr(
                number=200 + seed_idx,
                head_sha=reviewed_head,
                mergeable=None if mergeability == "unknown" else (mergeability != "dirty"),
                mergeable_state=mergeability,
                auto_merge={"enabled_by": {"login": "ext"}} if preexisting_auto_merge else None,
            )
            latest_pr = make_pr(
                number=200 + seed_idx,
                head_sha=live_head_after,
                mergeable=None if mergeability == "unknown" else (mergeability != "dirty"),
                mergeable_state=mergeability,
                auto_merge={"enabled_by": {"login": "ext"}} if preexisting_auto_merge else None,
            )
            detailed_statuses = []
            perms = {}
            if local_gate_state == "verified":
                detailed_statuses.append(
                    {
                        "context": "persona/local-gate",
                        "state": "success",
                        "description": "EXIT_CODE=0",
                        "creator": {"login": "maintainer"},
                    }
                )
                perms["maintainer"] = "admin"
            elif local_gate_state == "failed":
                detailed_statuses.append(
                    {
                        "context": "persona/local-gate",
                        "state": "failure",
                        "description": "EXIT_CODE=1",
                        "creator": {"login": "maintainer"},
                    }
                )
                perms["maintainer"] = "admin"
            elif local_gate_state == "non_writer":
                detailed_statuses.append(
                    {
                        "context": "persona/local-gate",
                        "state": "success",
                        "description": "EXIT_CODE=0",
                        "creator": {"login": "outsider"},
                    }
                )
                perms["outsider"] = "read"

            enforced = {"MA Review"}
            if ruleset_enforces_ci:
                enforced.add("CI required")
            if ruleset_enforces_local_gate:
                enforced.add("persona/local-gate")

            check_runs = [
                {"id": 1, "name": "MA Review", "head_sha": reviewed_head, "status": "completed", "conclusion": "success"},
                {
                    "id": 2,
                    "name": "CI required",
                    "head_sha": reviewed_head,
                    "status": "completed" if ci_state != "in_progress" else "in_progress",
                    "conclusion": None if ci_state == "in_progress" else ci_state,
                },
            ]
            gh = FakeMergeGitHubClient(
                pr=initial_pr,
                latest_pr=latest_pr,
                check_runs=check_runs,
                detailed_statuses=detailed_statuses,
                collaborator_permissions=perms,
                reviews=[],
                latest_reviews=(
                    [{"user": {"login": "rev"}, "state": "CHANGES_REQUESTED", "commit_id": reviewed_head}]
                    if late_changes_requested
                    else []
                ),
                files=["extensions/health/manifest.json"] if touches_ext else ["scripts/ci/ai_review.py"],
                branch_required_checks=enforced,
                branch_tip_sha=live_base_after,
            )

            cfg = make_merge_config(
                pr_number=200 + seed_idx,
                expected_head_sha=reviewed_head,
                require_local_gate=True,
            )
            with mock.patch.object(ai_review_merge.time, "sleep"), mock.patch.object(
                ai_review_merge,
                "_wait_for_updated_head_sha",
                return_value=live_head_after if live_head_after != reviewed_head else None,
            ), mock.patch.object(
                ai_review_merge,
                "list_changed_files_from_git",
                return_value=list(gh.files),
            ):
                res = ai_review_merge.run_exact_head_merge(
                    cfg,
                    gh_factory=lambda *a, **kw: gh,
                    object_fetcher=lambda *a, **kw: (base_tip_initial, reviewed_head),
                    gate_runner=lambda *a, **kw: (public_gates_pass, [] if public_gates_pass else ["gate failed"]),
                    core_admission_checker=lambda *a, **kw: (
                        core_admission_pass,
                        "ok" if core_admission_pass else "missing Q1-Q3",
                    ),
                )

            action = res["action"]
            # I1 + I2: Squash merge only when every invariant holds simultaneously.
            if gh.squash_merges:
                self.assertEqual(action, "merged")
                self.assertEqual(mergeability, "clean")
                self.assertFalse(head_moves_mid_gate)
                self.assertFalse(base_moves_mid_gate)
                self.assertFalse(late_changes_requested)
                self.assertTrue(public_gates_pass)
                self.assertTrue(core_admission_pass)
                self.assertEqual(local_gate_state, "verified")
                self.assertEqual(ci_state, "success")
                self.assertEqual(gh.squash_merges[0]["head_sha"], reviewed_head)
                # I4: Extension merge always dispatches extensions-publish.yml + post-merge ci.yml.
                dispatched_names = [wf for wf, _ref, _inp in gh.dispatched_workflows]
                self.assertIn("ci.yml", dispatched_names)
                if touches_ext:
                    self.assertIn("extensions-publish.yml", dispatched_names)

            # I4: Native auto-merge never armed on extension PRs or when ruleset omits required contexts.
            if gh.auto_merges:
                self.assertFalse(touches_ext)
                self.assertTrue(ruleset_enforces_ci)
                self.assertTrue(ruleset_enforces_local_gate)
                self.assertEqual(local_gate_state, "verified")
                self.assertFalse(head_moves_mid_gate)
                self.assertFalse(base_moves_mid_gate)
                self.assertFalse(late_changes_requested)

            # I3: Whenever blocked or deferred, any pre-existing native auto-merge MUST have been revoked.
            if action in ("blocked", "deferred", "updated_branch") and preexisting_auto_merge:
                self.assertEqual(gh.disabled_auto_merges, [initial_pr["node_id"]])


if __name__ == "__main__":
    unittest.main()
