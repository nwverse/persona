"""An explicit release PR is the only new CI publication input."""
import base64
import json
import gzip
import hashlib
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import io

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_pr as release

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "release"))
import resume_github_release as resume

COMMIT = "a" * 40
OTHER = "b" * 40


class ReleasePRTests(unittest.TestCase):
    def pr(self, **changes):
        value = {"state": "OPEN", "isDraft": False, "baseRefName": "main", "headRefOid": COMMIT,
                 "headRepository": {"nameWithOwner": "nwverse/persona"}, "author": {"login": "chyroc"},
                 "title": "release: v0.9.2-beta.2"}
        value.update(changes)
        return value

    def test_only_an_admin_same_repository_release_pr_can_publish(self):
        self.assertEqual(release.verify_pr(self.pr(), "nwverse/persona", True), "0.9.2-beta.2")
        for change in ({"state": "MERGED"}, {"isDraft": True}, {"baseRefName": "other"},
                       {"headRepository": {"nameWithOwner": "fork/persona"}}, {"author": {"login": "other"}},
                       {"title": "feat: a release-looking title"}, {"title": "release: latest"}):
            with self.subTest(change=change), self.assertRaises(release.ReleaseError):
                release.verify_pr(self.pr(**change), "nwverse/persona", True)

    def test_stable_and_beta_titles_cannot_swap_channels(self):
        self.assertEqual(release.verify_pr(self.pr(title="release: v0.9.2"), "nwverse/persona", False), "0.9.2")
        for title, beta in (("release: v0.9.2", True), ("release: v0.9.2-beta.2", False),
                            ("release: v0.9.2-rc.1", False), ("release: v0.9.2-beta.2 extra", True)):
            with self.subTest(title=title), self.assertRaises(release.ReleaseError):
                release.verify_pr(self.pr(title=title), "nwverse/persona", beta)

    def test_version_allocation_never_reuses_an_immutable_tag(self):
        def remote(command, **kwargs):
            return ("a" * 40 + "\trefs/tags/v0.9.1\n" + "b" * 40 + "\trefs/tags/v0.9.1-beta.1\n"
                    + "c" * 40 + "\trefs/tags/v0.9.1-beta.2\n")
        with patch.object(release, "tags", return_value={"v0.9.1": "a" * 40, "v0.9.1-beta.1": "b" * 40, "v0.9.1-beta.2": "c" * 40}):
            self.assertEqual(release.next_version("nwverse/persona", True, stable_tag="v0.9.1"), "0.9.1-beta.3")
            self.assertEqual(release.next_version("nwverse/persona", False, "0.9.2"), "0.9.2")
        with patch.object(release, "tags", return_value={"v0.9.2": "a" * 40}):
            with self.assertRaises(release.ReleaseError):
                release.next_version("nwverse/persona", False, "0.9.2")

    def test_plan_binds_the_merge_result_not_just_a_pr_head(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "release.json"
            with patch.object(release.subprocess, "check_output", return_value="1794790000\n"):
                data = release.write_plan(path, "nwverse/persona", "beta", "0.9.1-beta.3", COMMIT, 12, OTHER, build=202611191200)
            self.assertEqual(data["tag"], "v0.9.1-beta.3")
            self.assertEqual(data["merge_commit"], OTHER)
            self.assertEqual(release.load_plan(path, "nwverse/persona", "beta", COMMIT)["pr"], 12)
            for commit in (OTHER, "not-a-sha"):
                with self.subTest(commit=commit), self.assertRaises(release.ReleaseError):
                    release.load_plan(path, "nwverse/persona", "beta", commit)
            with self.assertRaises(release.ReleaseError):
                release.load_plan(path, "nwverse/persona", "release", COMMIT)

    def test_artifact_receipt_hashes_the_exact_files_and_rejects_a_missing_platform(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            artifacts = root / "artifacts"
            artifacts.mkdir()
            (artifacts / "latest.json").write_text('{"version":"0.9.1-beta.3"}', encoding="utf-8")
            (artifacts / "Persona-test.apk").write_bytes(b"signed fixture")
            plan = root / "release.json"
            release.write_plan(plan, "nwverse/persona", "beta", "0.9.1-beta.3", COMMIT, 12, COMMIT, build=202611191200)
            data = release.verify_artifacts(plan, "nwverse/persona", "beta", COMMIT, (artifacts,))
            self.assertEqual(len(data["artifacts"]), 2)
            self.assertNotIn("release.json", {item["name"] for item in data["artifacts"]})
            with self.assertRaises((release.ReleaseError, OSError)):
                release.verify_artifacts(plan, "nwverse/persona", "beta", COMMIT, (root / "missing",))


    def test_merged_pr_and_actor_must_match_the_actual_merge_commit(self):
        pr = self.pr(state="MERGED", mergeCommit={"oid": COMMIT}, mergedBy={"login": "chyroc"}, title="release: v0.9.2-beta.2")
        self.assertEqual(release.verify_merged_pr(pr, "nwverse/persona", "beta", COMMIT, "chyroc"), "0.9.2-beta.2")
        for change in ({"state": "OPEN"}, {"mergeCommit": {"oid": OTHER}}, {"mergedBy": {"login": "other"}},
                       {"author": {"login": "other"}}, {"headRepository": {"nameWithOwner": "fork/persona"}}):
            with self.subTest(change=change), self.assertRaises(release.ReleaseError):
                release.verify_merged_pr(self.pr(**{**pr, **change}), "nwverse/persona", "beta", COMMIT, "chyroc")
        for merger in (None, "other", "github-actions[bot]", "github-actions"):
            with self.subTest(merger=merger), self.assertRaises(release.ReleaseError):
                release.verify_merged_pr({**pr, "mergedBy": None if merger is None else {"login": merger}},
                                         "nwverse/persona", "beta", COMMIT, "chyroc")
        with self.assertRaises(release.ReleaseError):
            release.verify_merged_pr(pr, "nwverse/persona", "beta", COMMIT, "other")

    def test_cli_web_receipt_binds_the_same_manifest_and_every_download(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            downloads = root / "downloads"
            downloads.mkdir()
            plan_path = root / "plan.json"
            release.write_plan(plan_path, "nwverse/persona", "beta", "0.9.1-beta.3", COMMIT, 12, COMMIT, build=202611191200)
            manifest = {"version": "0.9.1-beta.3", "commit": COMMIT, "build": release.load_plan(plan_path, "nwverse/persona", "beta", COMMIT)["build"],
                        "channel": "beta", "files": {}, "links": {}, "nodes": {}}
            sums = []
            for group, name in (("files", "personad-linux-amd64.gz"), ("links", "persona-link-windows-amd64.exe.gz"),
                                ("nodes", "persona-node-windows-amd64.exe.gz")):
                raw = name.encode()
                packed = gzip.compress(raw, mtime=0)
                sha = hashlib.sha256(packed).hexdigest()
                entry = {"name": name, "size": len(packed), "sha256": sha,
                         "binary_sha256": hashlib.sha256(raw).hexdigest()}
                if group == "files":
                    manifest[group]["linux-amd64"] = entry
                elif group == "links":
                    manifest[group]["windows-amd64"] = entry
                else:
                    manifest[group].setdefault("persona-node", {})["windows-amd64"] = entry
                (downloads / name).write_bytes(packed)
                sums.append(f"{sha}  {name}\n")
            dc_bytes = (f"{release.DEPLOYED_COMMITS_HEADER}\n# repo: nwverse/persona\n"
                        f"{COMMIT} feat: Publish release history (#28238)\n").encode("utf-8")
            dc_sha = hashlib.sha256(dc_bytes).hexdigest()
            (downloads / "deployed-commits.txt").write_bytes(dc_bytes)
            manifest["deployed_commits"] = {"name": "deployed-commits.txt", "size": len(dc_bytes), "sha256": dc_sha}
            sums.append(f"{dc_sha}  deployed-commits.txt\n")
            (downloads / "latest.json").write_text(json.dumps(manifest), encoding="utf-8")
            (downloads / "SHA256SUMS").write_text("".join(sorted(sums, key=lambda line: line.split("  ", 1)[1])), encoding="utf-8")
            for name in ("install.sh", "VERSION"):
                (downloads / name).write_text(name, encoding="utf-8")
            for name in ("install.sh", "VERSION", "SHA256SUMS", "latest.json", "deployed-commits.txt"):
                path = downloads / name
                content = path.read_bytes()
                for kind in ("missing", "empty", "symlink"):
                    path.unlink()
                    if kind == "empty":
                        path.write_bytes(b"")
                    elif kind == "symlink":
                        target = root / "bootstrap-target"
                        target.write_bytes(content)
                        path.symlink_to(target)
                    with self.subTest(name=name, kind=kind), self.assertRaisesRegex(release.ReleaseError, "bootstrap"):
                        release.bind_cli_web(plan_path, downloads)
                    if path.is_symlink() or path.exists():
                        path.unlink()
                    path.write_bytes(content)
            # Wrong head commit in deployed-commits.txt must fail closed.
            bad_dc = (f"{release.DEPLOYED_COMMITS_HEADER}\n# repo: nwverse/persona\n"
                      f"{OTHER} feat: Wrong commit (#1)\n").encode("utf-8")
            (downloads / "deployed-commits.txt").write_bytes(bad_dc)
            with self.assertRaisesRegex(release.ReleaseError, "head commit"):
                release.bind_cli_web(plan_path, downloads)
            (downloads / "deployed-commits.txt").write_bytes(dc_bytes)
            # Unexpected served field on full release deployed_commits must fail closed.
            bad_manifest = dict(manifest, deployed_commits=dict(manifest["deployed_commits"], served="core-deployed-commits.txt"))
            (downloads / "latest.json").write_text(json.dumps(bad_manifest), encoding="utf-8")
            with self.assertRaisesRegex(release.ReleaseError, "unexpected served"):
                release.bind_cli_web(plan_path, downloads)
            (downloads / "latest.json").write_text(json.dumps(manifest), encoding="utf-8")
            data = release.bind_cli_web(plan_path, downloads)
            self.assertEqual(len(data["artifacts"]), 8)
            release.verify_artifacts(plan_path, "nwverse/persona", "beta", COMMIT)
            android = root / "android"
            android.mkdir()
            (android / "Persona-test.apk").write_bytes(b"signed fixture")
            (android / "android.json").write_text('{"version":"0.9.1-beta.3"}', encoding="utf-8")
            data = release.verify_artifacts(plan_path, "nwverse/persona", "beta", COMMIT, (android,))
            self.assertEqual(len(data["artifacts"]), 10)
            self.assertIn("android.json", {item["name"] for item in data["artifacts"]})
            # A platform job sees the CLI/Web install.sh in its download directory as well as in the plan. Presenting
            # the same bytes again is idempotent, not an ownership conflict; changed bytes still fail closed.
            repeated = root / "repeated"
            repeated.mkdir()
            for item in data["artifacts"]:
                target = repeated / item["name"]
                target.write_bytes(Path(item["path"]).read_bytes())
            count = len(data["artifacts"])
            self.assertEqual(len(release.verify_artifacts(plan_path, "nwverse/persona", "beta", COMMIT, (repeated,))["artifacts"]), count)
            (repeated / "install.sh").write_text("different bytes", encoding="utf-8")
            with self.assertRaises(release.ReleaseError):
                release.verify_artifacts(plan_path, "nwverse/persona", "beta", COMMIT, (repeated,))
            (repeated / "install.sh").write_text("install.sh", encoding="utf-8")
            self.assertEqual(len(release.verify_artifacts(plan_path, "nwverse/persona", "beta", COMMIT, (repeated,))["artifacts"]), count)
            (downloads / "personad-linux-amd64.gz").write_bytes(b"changed")
            with self.assertRaises(release.ReleaseError):
                release.verify_artifacts(plan_path, "nwverse/persona", "beta", COMMIT)
            (downloads / "persona-node-windows-amd64.exe.gz").unlink()
            with self.assertRaises(release.ReleaseError):
                release.bind_cli_web(plan_path, downloads)


    def test_schedule_skips_the_same_source_and_selects_stable_version_by_change(self):
        with patch.object(release, "tags", return_value={"v0.9.1": "a" * 40, "v0.9.1-beta.1": "b" * 40}):
            self.assertEqual(release.schedule_version("nwverse/persona", "beta", "v0.9.1", COMMIT, COMMIT, []), None)
            self.assertEqual(release.schedule_version("nwverse/persona", "beta", "v0.9.1", COMMIT, OTHER, []), "0.9.1-beta.2")
            self.assertEqual(release.schedule_version("nwverse/persona", "release", "v0.9.1", COMMIT, COMMIT, []), None)
            self.assertEqual(release.schedule_version("nwverse/persona", "release", "v0.9.1", COMMIT, OTHER, ["fix: repair a bug"]), "0.9.2")
            self.assertEqual(release.schedule_version("nwverse/persona", "release", "v0.9.1", COMMIT, OTHER, ["feat(ui): a feature"]), "0.10.0")
            for subject in ("Add phone-approved encrypted secret storage from local files (#13059)",
                            "Android: add starred messages support and Starred sidebar page (#12925)",
                            "iOS: saved prompts in the / list and the assistant's Saved Prompts page (#9436) (#10581)",
                            "Watch: support a new complication",
                            "feature(iPhone): share a recording"):
                with self.subTest(minor_subject=subject):
                    self.assertTrue(release.feature_subject(subject))
                    self.assertEqual(release.stable_version("v0.9.1", ["fix: repair a bug", subject]), "0.10.0")
            for subject in ("fix(android): repair a retry", "test: add an Android fixture",
                            "docs: document the new iOS feature", "Android: fix an offline border",
                            "iOS: remove the unused page", "Web: refactor the settings view",
                            "refactor: add no behavior", "Co-authored-by: Example <me@example.com>"):
                with self.subTest(patch_subject=subject):
                    self.assertFalse(release.feature_subject(subject))
                    self.assertEqual(release.stable_version("v0.9.1", [subject]), "0.9.2")

    def test_schedule_version_accepts_a_non_ancestor_release_pin(self):
        # The scheduler supplies the peeled stable tag or beta-manifest commit.
        # Version selection compares source identity and subjects only; Git
        # reachability belongs to candidate selection and must not be assumed here.
        with patch.object(release, "tags", return_value={}):
            self.assertEqual(
                release.schedule_version(
                    "nwverse/persona", "release", "v0.9.1", COMMIT, OTHER,
                    ["feat: a main-only feature"],
                ),
                "0.10.0",
            )
            self.assertEqual(
                release.schedule_version(
                    "nwverse/persona", "beta", "v0.9.1", COMMIT, OTHER, [],
                ),
                "0.9.1-beta.1",
            )


    def test_scheduled_bridge_tracks_client_floors_and_each_database_minimum(self):
        policy = dict(release.BOOTSTRAP_POLICY, recommended_bridge="v0.9.1")
        self.assertEqual(release.scheduled_bridge(policy), "none")
        for floor in ("min_client_protocol", "min_app_build"):
            with self.subTest(floor=floor):
                self.assertEqual(release.scheduled_bridge({**policy, floor: 1}), "required")
        for name in ("hub", "manager"):
            for field, value, role in (("read", [1, 4], "none"), ("write", [1, 4], "none"),
                                       ("read", [2, 3], "required"), ("write", [2, 3], "required"),
                                       ("from", 1, "required")):
                with self.subTest(track=name, field=field, value=value):
                    track = {**policy[name], field: value}
                    self.assertEqual(release.scheduled_bridge({**policy, name: track}), role)

    def test_required_beta_moves_past_the_anchor_without_resetting_reserved_numbers(self):
        known = {"v0.9.1-beta.8": COMMIT}
        with patch.object(release, "tags", return_value=known):
            for stable, anchor, subject, expected in (
                ("v0.9.1", "v0.9.1", "fix: update", "0.9.2"),
                ("v0.9.1", "0.9.1", "feat: update", "0.10.0"),
                ("v0.9.1", "v0.9.2", "feat: update", "0.10.0"),
                ("v0.10.0", "v0.9.1", "feat: update", "0.10.0"),
            ):
                with self.subTest(stable=stable, anchor=anchor, subject=subject):
                    selected = release.schedule_version("nwverse/persona", "beta", stable, COMMIT, OTHER,
                                                        [subject], ["0.9.2-beta.9-r2"], bridge="required",
                                                        recommended_bridge=anchor)
                    self.assertEqual(selected, expected + "-beta.10")
            with self.assertRaises(release.ReleaseError):
                release.schedule_version("nwverse/persona", "beta", "v0.9.1", COMMIT, OTHER, [],
                                         bridge="required", recommended_bridge="v0.9.1-beta.2")

    def test_required_bridge_core_is_strictly_newer_than_the_anchor(self):
        # A candidate that already clears the anchor is kept; an equal or older
        # candidate is re-derived from the anchor, not from a stale Latest pointer.
        cases = (
            ("v0.21.0", "v0.20.0", ["fix: x"], "0.21.0"),
            ("v0.20.1", "v0.20.0", ["fix: x"], "0.20.1"),
            ("v0.20.0", "v0.20.0", ["feat: x"], "0.21.0"),
            ("v0.19.0", "v0.20.0", ["feat: x"], "0.21.0"),
            ("v0.19.0", "v0.20.0", ["fix: x"], "0.20.1"),
        )
        for candidate, anchor, subjects, expected in cases:
            with self.subTest(candidate=candidate, anchor=anchor):
                self.assertEqual(release.required_bridge_core(candidate, subjects, anchor), expected)
                self.assertGreater(release.stable_parts("v" + expected), release.stable_parts(anchor))
        with self.assertRaises(release.ReleaseError):
            release.required_bridge_core("v0.20.0", [], "v0.20.0-beta.1")

    def test_lagging_latest_stable_cannot_schedule_a_version_at_or_below_the_anchor(self):
        # Review scenario: Latest still points at v0.19.0 while the published
        # required-bridge anchor is v0.20.0. Both channels must select a core
        # strictly newer than the anchor or ValidateReleaseTransition rejects it.
        with patch.object(release, "tags", return_value={}):
            for channel, subject, expected in (
                ("beta", "feat: ship a feature", "0.21.0-beta.1"),
                ("beta", "fix: repair a bug", "0.20.1-beta.1"),
                ("release", "feat: ship a feature", "0.21.0"),
                ("release", "fix: repair a bug", "0.20.1"),
            ):
                with self.subTest(channel=channel, subject=subject):
                    selected = release.schedule_version(
                        "nwverse/persona", channel, "v0.19.0", COMMIT, OTHER,
                        [subject], bridge="required", recommended_bridge="v0.20.0")
                    self.assertEqual(selected, expected)
                    core = selected.split("-beta.", 1)[0]
                    self.assertGreater(release.stable_parts("v" + core),
                                       release.stable_parts("v0.20.0"))

    def test_orphaned_release_branches_reserve_their_versions(self):
        with patch.object(release, "tags", return_value={"v0.9.1": "a" * 40, "v0.9.1-beta.1": "b" * 40, "v0.9.1-beta.8": "c" * 40}):
            self.assertEqual(release.next_version("nwverse/persona", True, stable_tag="v0.9.1",
                reserved=("0.9.1-beta.9",)), "0.9.1-beta.10")
            self.assertEqual(release.next_version("nwverse/persona", True, stable_tag="v0.9.1",
                reserved=("0.9.1-beta.9", "0.9.1-beta.10")), "0.9.1-beta.11")
            self.assertEqual(release.schedule_version("nwverse/persona", "beta", "v0.9.1", COMMIT, OTHER, [],
                reserved=("0.9.1-beta.10",)), "0.9.1-beta.11")


    def test_manifest_digest_is_compatible_with_system_python_and_unchanged(self):
        self.assertEqual(release.sha256_stream(io.BytesIO(b"release bytes")),
                         "ff7a5e6429d2c8511521e4abf41cd54a3e525ef4a1f24f8d1c67ede9d17874dd")
        with patch.object(release.hashlib, "file_digest", create=True, side_effect=AssertionError("Python 3.11+ API used")):
            release.sha256_stream(io.BytesIO(b"release bytes"))

    def test_manifest_size_and_both_digests_must_match_the_download(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            raw = b"exact executable bytes"
            packed = gzip.compress(raw, mtime=0)
            (root / "personad-linux-amd64.gz").write_bytes(packed)
            good = {"name": "personad-linux-amd64.gz", "size": len(packed),
                    "sha256": hashlib.sha256(packed).hexdigest(), "binary_sha256": hashlib.sha256(raw).hexdigest()}
            release.check_manifest_bytes(root, good)
            for key, value in (("size", len(packed) + 1), ("sha256", "0" * 64), ("binary_sha256", "0" * 64)):
                with self.subTest(key=key), self.assertRaises(release.ReleaseError):
                    release.check_manifest_bytes(root, {**good, key: value})

    def test_build_numbers_are_unique_and_monotonic_not_commit_minutes(self):
        with patch.object(release.subprocess, "check_output", return_value="202611191201\n"):
            self.assertEqual(release.next_build(202611191200), 202611191201)
            self.assertEqual(release.next_build(202611191201), 202611191202)
        with self.assertRaises(release.ReleaseError):
            release.next_build(999999999999)

    def test_beta_allocation_skips_all_existing_versions_even_with_pending_stable(self):
        with patch.object(release, "tags", return_value={"v0.9.1": "a" * 40, "v0.9.2": "b" * 40, "v0.9.1-beta.2": "c" * 40}):
            self.assertEqual(release.next_version("nwverse/persona", True), "0.9.2-beta.3")
            self.assertEqual(release.next_version("nwverse/persona", True, stable_tag="v0.9.1"), "0.9.1-beta.3")

    def test_resolve_target_commit_accepts_pinned_ancestor_and_rejects_tampering(self):
        with tempfile.TemporaryDirectory() as directory:
            repo = Path(directory)
            env = {
                "GIT_AUTHOR_NAME": "Test",
                "GIT_AUTHOR_EMAIL": "test@example.com",
                "GIT_COMMITTER_NAME": "Test",
                "GIT_COMMITTER_EMAIL": "test@example.com",
            }
            subprocess.run(["git", "init", "-b", "main"], cwd=repo, check=True, capture_output=True)

            def commit(name):
                (repo / "f.txt").write_text(name + "\n", encoding="utf-8")
                subprocess.run(["git", "add", "f.txt"], cwd=repo, check=True)
                subprocess.run(["git", "commit", "-m", name], cwd=repo, env=env, check=True, capture_output=True)
                return subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=repo, text=True, encoding="utf-8").strip()

            green = commit("green")
            merge = commit("merge")
            plan_dir = repo / ".github/release-prs"
            plan_dir.mkdir(parents=True)

            # Absent descriptor falls back to merge_commit for backward compatibility.
            self.assertEqual(
                release.resolve_target_commit(plan_dir, "0.9.1-beta.3", "beta", merge, cwd=repo),
                merge,
            )

            descriptor = plan_dir / "0.9.1-beta.3.json"
            descriptor.write_text(json.dumps({
                "version": "0.9.1-beta.3",
                "commit": green,
                "ci_run_id": 123456,
                "channel": "beta",
            }), encoding="utf-8")
            self.assertEqual(
                release.resolve_target_commit(plan_dir, "0.9.1-beta.3", "beta", merge, cwd=repo),
                green,
            )

            # Non-ancestor target fails closed.
            descriptor.write_text(json.dumps({
                "version": "0.9.1-beta.3",
                "commit": merge,
                "ci_run_id": 123456,
                "channel": "beta",
            }), encoding="utf-8")
            with self.assertRaises(release.ReleaseError):
                release.resolve_target_commit(plan_dir, "0.9.1-beta.3", "beta", green, cwd=repo)

            # Channel, version, SHA, and ci_run_id mismatches all fail closed.
            for bad in (
                {"version": "0.9.1-beta.4", "commit": green, "channel": "beta"},
                {"version": "0.9.1-beta.3", "commit": green, "channel": "release"},
                {"version": "0.9.1-beta.3", "commit": "not-a-sha", "channel": "beta"},
                {"version": "0.9.1-beta.3", "commit": green, "channel": "beta", "ci_run_id": 0},
                {"version": "0.9.1-beta.3", "commit": green, "channel": "beta", "ci_run_id": "123"},
            ):
                descriptor.write_text(json.dumps(bad), encoding="utf-8")
                with self.subTest(bad=bad), self.assertRaises(release.ReleaseError):
                    release.resolve_target_commit(plan_dir, "0.9.1-beta.3", "beta", merge, cwd=repo)

    def test_legacy_plan_uses_the_resolved_target_and_still_requires_its_policy(self):
        workspace = tempfile.TemporaryDirectory()
        self.addCleanup(workspace.cleanup)
        self.addCleanup(os.chdir, os.getcwd())
        os.chdir(workspace.name)
        descriptor = Path(".github/release-prs/0.9.2-beta.1.json")
        descriptor.parent.mkdir(parents=True)
        output = Path("plan.json")
        args = ["--repository", "nwverse/persona", "--channel", "beta", "plan", "--pr", "7",
                "--version", "0.9.2-beta.1", "--merge-commit", OTHER, "--source-commit", "c"*40,
                "--build", "202612151000", "--out", str(output), "--commit"]
        for target, wrong in ((OTHER, COMMIT), (COMMIT, OTHER)):
            if target == COMMIT:
                descriptor.write_text(json.dumps(dict(version="0.9.2-beta.1", channel="beta", commit=target)), encoding="utf-8")
            with self.subTest(target=target), patch.object(release, "check_ledger_baseline") as ledger, \
                    patch.object(release, "snapshot", return_value=b"policy") as snapshot:
                with self.assertRaises(release.ReleaseError):
                    release.main(args + [wrong])
                snapshot.assert_not_called()
                release.main(args + [target])
                snapshot.assert_called_once_with("nwverse/persona", target, "gh")
                ledger.assert_called_once_with("nwverse/persona", target, "gh")
                plan = json.loads(output.read_bytes())
                self.assertEqual((plan["commit"], plan["merge_commit"], plan["bridge"]), (target, OTHER, "none"))
                snapshot.side_effect = subprocess.CalledProcessError(1, "gh")
                with self.assertRaises(subprocess.CalledProcessError):
                    release.main(args + [target])

    def test_unreadable_or_malformed_descriptor_is_never_treated_as_absent(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "0.9.2.json"
            args = (tmp, "0.9.2", "release", OTHER)
            path.symlink_to(Path(tmp) / "missing.json")
            with self.assertRaises(release.ReleaseError):
                release.resolve_target_commit(*args)
            path.unlink()
            invalid_roles = [json.dumps(dict(version="0.9.2", channel="release", commit=OTHER, bridge=value))
                             for value in ("", None, "auto", "unknown")]
            for raw in ("", "null", "[]", "{", *invalid_roles):
                path.write_text(raw, encoding="utf-8")
                with self.subTest(raw=raw), self.assertRaises(ValueError):
                    release.resolve_target_commit(*args)
            with patch.object(Path, "lstat", side_effect=PermissionError), self.assertRaises(PermissionError):
                release.resolve_target_commit(*args)

    def test_verify_artifacts_supports_distinct_pinned_target_and_merge_commit(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            artifacts = root / "artifacts"
            artifacts.mkdir()
            (artifacts / "latest.json").write_text('{"version":"0.9.1-beta.3"}', encoding="utf-8")
            plan = root / "plan.json"
            release.write_plan(plan, "nwverse/persona", "beta", "0.9.1-beta.3", COMMIT, 12, OTHER, build=202611191200)
            # Without merge_commit, mismatch fails closed (backward-compatible default).
            with self.assertRaises(release.ReleaseError):
                release.verify_artifacts(plan, "nwverse/persona", "beta", COMMIT, (artifacts,))
            # With matching merge_commit, verification succeeds; wrong merge_commit fails closed.
            data = release.verify_artifacts(plan, "nwverse/persona", "beta", COMMIT, (artifacts,), merge_commit=OTHER)
            self.assertEqual(data["commit"], COMMIT)
            self.assertEqual(data["merge_commit"], OTHER)
            with self.assertRaises(release.ReleaseError):
                release.verify_artifacts(plan, "nwverse/persona", "beta", COMMIT, (artifacts,), merge_commit="c" * 40)

    def test_find_release_pr_matches_direct_merge_or_pinned_target_and_rejects_untrusted(self):
        pulls = [
            {
                "number": 101,
                "merged_at": "2026-11-30T10:00:00Z",
                "draft": False,
                "base": {"ref": "main"},
                "head": {"repo": {"full_name": "fork/persona"}},
                "user": {"login": "chyroc"},
                "title": "release: v0.9.2",
                "merge_commit_sha": COMMIT,
            },
            {
                "number": 102,
                "merged_at": "2026-11-30T10:00:00Z",
                "draft": False,
                "base": {"ref": "main"},
                "head": {"repo": {"full_name": "nwverse/persona"}},
                "user": {"login": "other"},
                "title": "release: v0.9.2",
                "merge_commit_sha": COMMIT,
            },
            {
                "number": 103,
                "merged_at": "2026-11-30T10:00:00Z",
                "draft": False,
                "base": {"ref": "main"},
                "head": {"repo": {"full_name": "nwverse/persona"}},
                "user": {"login": "chyroc"},
                "title": "release: v0.9.2",
                "merge_commit_sha": COMMIT,
            },
            {
                "number": 104,
                "merged_at": "2026-11-30T10:00:00Z",
                "draft": False,
                "base": {"ref": "main"},
                "head": {"repo": {"full_name": "nwverse/persona"}},
                "user": {"login": "chyroc"},
                "title": "release: v0.9.2-beta.1",
                "merge_commit_sha": OTHER,
            },
        ]

        def runner(argv, **kwargs):
            endpoint = argv[-1]
            if endpoint.startswith("search/issues"):
                self.assertIn("--paginate", argv)
                pages = [{"total_count": len(pulls), "incomplete_results": False, "items": page}
                         for page in (pulls[:2], pulls[2:])]
                return subprocess.CompletedProcess(argv, 0, stdout=json.dumps(pages))
            if endpoint.startswith("repos/nwverse/persona/pulls/"):
                pr = next(p for p in pulls if p["number"] == int(endpoint.split("/")[-1]))
                return subprocess.CompletedProcess(argv, 0, stdout=json.dumps(dict(pr, merged_by={"login": "chyroc"})))
            if ".github/release-prs/0.9.2-beta.1.json" in endpoint:
                content = base64.b64encode(json.dumps({
                    "version": "0.9.2-beta.1",
                    "channel": "beta",
                    "commit": COMMIT,
                }).encode("utf-8")).decode("ascii")
                return subprocess.CompletedProcess(argv, 0, stdout=json.dumps({"content": content}), stderr="")
            return subprocess.CompletedProcess(argv, 1, stdout="", stderr="gh: Not Found (HTTP 404)")

        self.assertEqual(release.find_release_pr("nwverse/persona", "v0.9.2", COMMIT, runner=runner), 103)
        self.assertEqual(release.find_release_pr("nwverse/persona", "v0.9.2-beta.1", COMMIT, runner=runner), 104)
        self.assertIsNone(release.find_release_pr("nwverse/persona", "v0.9.9", COMMIT, runner=runner))
        self.assertIsNone(release.find_release_pr("nwverse/persona", "v0.9.2-rc.1", COMMIT, runner=runner))

        pulls.append(dict(pulls[2], number=105))
        with self.assertRaisesRegex(release.ReleaseError, "multiple"):
            release.find_release_pr("nwverse/persona", "v0.9.2", COMMIT, runner=runner)

    def test_dispatch_version_derives_channel_from_bare_semver(self):
        self.assertEqual(release.dispatch_version("1.2.3"), ("1.2.3", "release"))
        self.assertEqual(release.dispatch_version("0.10.1-beta.2"), ("0.10.1-beta.2", "beta"))
        for version in ("v1.2.3", "1.2", "1.2.3.4", "1.2.3-beta.0", "1.2.3-beta",
                        "1.2.3-rc.1", "01.2.3", "1.02.3", "1.2.03", "", None):
            with self.subTest(version=version), self.assertRaises(release.ReleaseError):
                release.dispatch_version(version)

    def test_dispatch_plan_without_descriptor_reuses_publication_plan(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            out = root / "plan.json"
            with patch.object(release, "publication_plan", wraps=release.publication_plan) as publish, \
                    patch.object(release, "snapshot", return_value=b"policy"), \
                    patch.object(release, "stable_baseline", return_value=("v1.1.0", OTHER, b"previous")):
                plan = release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001, root)
                # The dispatch has no PR and no separate merge result: publication_plan receives pr=0 and
                # commit as both merge and head, so the exact dispatch source is bound everywhere.
                publish.assert_called_once_with(
                    out, "example/project",
                    {"version": "1.2.3", "channel": "release", "commit": COMMIT, "bridge": "none"},
                    202612151001, 0, COMMIT, COMMIT, "gh")
                self.assertEqual(plan["channel"], "release")
                self.assertEqual(plan["tag"], "v1.2.3")
                self.assertEqual(plan["bridge"], "none")
                self.assertEqual(plan["commit"], COMMIT)
            with patch.object(release, "publication_plan", wraps=release.publication_plan) as publish, \
                    patch.object(release, "check_ledger_baseline"), \
                    patch.object(release, "snapshot", return_value=b"policy"):
                plan = release.dispatch_plan(out, "example/project", "1.2.3-beta.2", COMMIT, 202612151001,
                                             root, bridge="none")
                publish.assert_called_once()
                self.assertEqual(publish.call_args.args[2]["channel"], "beta")
                self.assertEqual(plan["channel"], "beta")

    def test_dispatch_plan_reads_descriptor_and_rejects_conflicts(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            descriptors = root / ".github" / "release-prs"
            descriptors.mkdir(parents=True)
            out = root / "plan.json"
            descriptor = {"version": "1.2.3", "channel": "release", "commit": COMMIT,
                          "bridge": "self", "notes": "User changelog"}
            (descriptors / "1.2.3.json").write_text(json.dumps(descriptor), encoding="utf-8")
            with patch.object(release, "snapshot", return_value=b"policy"), \
                    patch.object(release, "stable_baseline", return_value=("v1.1.0", OTHER, b"previous")):
                plan = release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001, root)
                self.assertEqual(plan["bridge"], "self")
                self.assertEqual(plan["changelog"], "User changelog")
                # An explicit matching role is accepted.
                release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001,
                                       root, bridge="self")
                for bridge in ("none", "required"):
                    with self.subTest(bridge=bridge), self.assertRaisesRegex(release.ReleaseError, "conflicts"):
                        release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001,
                                              root, bridge=bridge)
            # A descriptor pinning another commit or disagreeing on version/channel is refused.
            (descriptors / "1.2.3.json").write_text(json.dumps({**descriptor, "commit": OTHER}), encoding="utf-8")
            with self.assertRaisesRegex(release.ReleaseError, "commit"):
                release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001, root)
            (descriptors / "1.2.3.json").write_text(json.dumps({**descriptor, "version": "1.2.4"}), encoding="utf-8")
            with self.assertRaises(release.ReleaseError):
                release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001, root)
            (descriptors / "1.2.3.json").write_text(json.dumps({**descriptor, "channel": "beta"}), encoding="utf-8")
            with self.assertRaises(release.ReleaseError):
                release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001, root)
            # A malformed descriptor is never treated as absent.
            (descriptors / "1.2.3.json").write_text("{not json", encoding="utf-8")
            with self.assertRaises(ValueError):
                release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001, root)

    def test_dispatch_plan_auto_adopts_descriptor_or_falls_back_to_none(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            descriptors = root / ".github" / "release-prs"
            descriptors.mkdir(parents=True)
            out = root / "plan.json"
            # No descriptor: auto behaves like "not supplied" and falls back to none.
            with patch.object(release, "publication_plan", wraps=release.publication_plan) as publish, \
                    patch.object(release, "snapshot", return_value=b"policy"), \
                    patch.object(release, "stable_baseline", return_value=("v1.1.0", OTHER, b"previous")):
                plan = release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001,
                                             root, bridge="auto")
                self.assertEqual(plan["bridge"], "none")
                self.assertEqual(publish.call_args.args[2]["bridge"], "none")
            # A self/required descriptor is adopted by auto without a conflict, the default
            # workflow path must stay reachable for descriptor-backed dispatches (#32401 rework).
            for role in ("self", "required"):
                (descriptors / "1.2.3.json").write_text(json.dumps(
                    {"version": "1.2.3", "channel": "release", "commit": COMMIT, "bridge": role}), encoding="utf-8")
                with patch.object(release, "publication_plan", wraps=release.publication_plan), \
                        patch.object(release, "snapshot", return_value=b"policy"), \
                        patch.object(release, "stable_baseline", return_value=("v1.1.0", OTHER, b"previous")):
                    plan = release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001,
                                                 root, bridge="auto")
                    self.assertEqual(plan["bridge"], role)
                # An explicit role still conflicts fail-closed with the descriptor.
                with self.assertRaisesRegex(release.ReleaseError, "conflicts"):
                    release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001,
                                          root, bridge="none")

    def test_dispatch_plan_rejects_invalid_bridge_roles(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            out = root / "plan.json"
            for bridge in ("bogus", "REQUIRED", "manual"):
                with self.subTest(bridge=bridge), self.assertRaises(release.ReleaseError):
                    release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001,
                                          root, bridge=bridge)
            # An empty role and auto mean "not supplied"; both fall back to none without a descriptor.
            for bridge in ("", "auto"):
                with self.subTest(bridge=bridge), patch.object(
                        release, "publication_plan", wraps=release.publication_plan), \
                        patch.object(release, "snapshot", return_value=b"policy"), \
                        patch.object(release, "stable_baseline", return_value=("v1.1.0", OTHER, b"previous")):
                    plan = release.dispatch_plan(out, "example/project", "1.2.3", COMMIT, 202612151001,
                                                  root, bridge=bridge)
                    self.assertEqual(plan["bridge"], "none")
            # self is a stable-only role.
            with self.assertRaises(release.ReleaseError):
                release.dispatch_plan(out, "example/project", "1.2.3-beta.2", COMMIT, 202612151001,
                                       root, bridge="self")

    def test_dispatch_plan_cli_subcommand_derives_channel_without_global_flag(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            out = root / "plan.json"
            args = ["--repository", "example/project", "dispatch-plan", "--version", "1.2.3-beta.2",
                    "--commit", COMMIT, "--build", "202612151001", "--root", str(root),
                    "--out", str(out)]
            with patch.object(release, "publication_plan", return_value={"tag": "v1.2.3-beta.2"}) as plan:
                release.main(args)
                descriptor = plan.call_args.args[2]
                self.assertEqual((descriptor["version"], descriptor["channel"]),
                                 ("1.2.3-beta.2", "beta"))
            # Every other command still requires the global channel.
            with self.assertRaises(SystemExit):
                release.main(["--repository", "example/project", "next-version", "--version", "1.2.3"])

    def test_policy_is_pinned_to_the_actual_stable_release_and_the_target(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "plan.json"
            descriptor = {"version": "0.9.2", "channel": "release", "commit": COMMIT, "bridge": "self"}
            baseline = ("v0.9.1", OTHER, b"previous")
            with patch.object(release, "stable_baseline", return_value=baseline), \
                    patch.object(release, "snapshot", return_value=b"candidate"):
                plan = release.publication_plan(path, "example/project", descriptor, 202612151200, 7, OTHER, "c"*40)
                self.assertEqual(plan["bridge"], "self")
                self.assertEqual(plan["policy_sha256"], hashlib.sha256(b"candidate").hexdigest())
                self.assertEqual((path.parent / plan["previous_stable"]["policy"]).read_bytes(), b"previous")
                release.check_baseline(plan)
                for key in ("bridge", "commit"):
                    with self.assertRaises(release.ReleaseError):
                        release.publication_plan(path, "example/project", dict(descriptor, **{key: ""}),
                                                 202612151200, 7, OTHER, "c"*40)
            for drift in (("v0.9.0", OTHER, b"previous"), ("v0.9.1", COMMIT, b"previous"),
                          ("v0.9.1", OTHER, b"changed")):
                with self.subTest(drift=drift), patch.object(release, "stable_baseline", return_value=drift), \
                        self.assertRaises(release.ReleaseError):
                    release.check_baseline(plan)

    def plan_with_github(self, channel, version, recorded, latest):
        """Plan one release against a fake GitHub; return the plan and the repository files it read."""
        read = []

        def github(argv, **kwargs):
            if argv[1] == "release":
                return json.dumps({"version": latest[1:], "commit": OTHER, "channel": "release"})
            endpoint = argv[2]
            if endpoint == "repos/example/project/releases/latest":
                return json.dumps({"tag_name": latest, "prerelease": False, "draft": False})
            path, _, ref = endpoint.removeprefix("repos/example/project/contents/").partition("?ref=")
            read.append((path, ref))
            files = {release.POLICY_PATH: b"policy",
                     release.LEDGER_PATH: json.dumps({"verified": [{"tag": tag} for tag in recorded]}).encode()}
            return json.dumps({"content": base64.b64encode(files[path]).decode()})

        descriptor = {"version": version, "channel": channel, "commit": COMMIT, "bridge": "none"}
        with tempfile.TemporaryDirectory() as tmp, \
                patch.object(release, "tag_commit", return_value=OTHER), \
                patch.object(subprocess, "check_output", side_effect=github):
            plan = release.publication_plan(Path(tmp) / "plan.json", "example/project", descriptor,
                                            202612151200, 7, OTHER, "c" * 40)
        return plan, read

    def test_beta_is_refused_when_its_ledger_misses_the_latest_stable(self):
        with self.assertRaises(release.ReleaseError) as caught:
            self.plan_with_github("beta", "0.11.0-beta.1", ["v0.8.0", "v0.9.0"], "v0.10.0")
        for part in (COMMIT, "ends at v0.9.0", "latest stable release is v0.10.0", release.LEDGER_PATH,
                     "docs/operations/release.md"):
            self.assertIn(part, str(caught.exception))
        # The ledger is the one compiled into the beta, read at its source commit. Latest may also trail the ledger.
        for latest in ("v0.10.0", "v0.9.0"):
            with self.subTest(latest=latest):
                plan, read = self.plan_with_github("beta", "0.11.0-beta.1", ["v0.9.0", "v0.10.0"], latest)
                self.assertNotIn("previous_stable", plan)
                self.assertIn((release.LEDGER_PATH, COMMIT), read)

    def test_stable_baseline_never_depends_on_the_ledger(self):
        plan, read = self.plan_with_github("release", "0.11.0", ["v0.9.0"], "v0.10.0")
        self.assertEqual(plan["previous_stable"], release.baseline_record("v0.10.0", OTHER, b"policy"))
        self.assertEqual(read, [(release.POLICY_PATH, COMMIT), (release.POLICY_PATH, OTHER)])

    def test_publication_plan_preserves_supersedes(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "plan.json"
            descriptor = {
                "version": "0.9.2", "channel": "release", "commit": COMMIT, "bridge": "self",
                "supersedes": ["0.9.1=" + OTHER],
            }
            with patch.object(release, "stable_baseline", return_value=("v0.9.1", OTHER, b"previous")), \
                    patch.object(release, "snapshot", return_value=b"candidate"):
                plan = release.publication_plan(path, "example/project", descriptor,
                                                202612151200, 7, OTHER, "c" * 40)
            self.assertEqual(plan["supersedes"], ["0.9.1=" + OTHER])
            self.assertEqual(json.loads(path.read_text(encoding="utf-8"))["supersedes"], ["0.9.1=" + OTHER])
            # A leading v is accepted and preserved verbatim.
            descriptor["supersedes"] = ["v0.9.1=" + OTHER]
            with patch.object(release, "stable_baseline", return_value=("v0.9.1", OTHER, b"previous")), \
                    patch.object(release, "snapshot", return_value=b"candidate"):
                release.publication_plan(path, "example/project", descriptor,
                                         202612151200, 7, OTHER, "c" * 40)
            self.assertEqual(json.loads(path.read_text(encoding="utf-8"))["supersedes"], ["v0.9.1=" + OTHER])

    def test_publication_plan_rejects_invalid_supersedes(self):
        for value, channel, version in [
            (["0.9.2=" + OTHER], "release", "0.9.2"),  # not older
            (["0.9.1=short"], "release", "0.9.2"),    # bad commit
            ("0.9.1=" + OTHER, "release", "0.9.2"),  # not a list
            (["0.9.1=" + OTHER], "beta", "0.9.2-beta.1"),
        ]:
            with self.assertRaises(release.ReleaseError):
                release.validate_supersedes(value, channel, version)
        self.assertEqual(release.validate_supersedes([], "release", "0.9.2"), [])
        self.assertEqual(release.validate_supersedes(None, "release", "0.9.2"), [])

    def test_restore_signed_manifest_reuses_notes_and_rejects_swapped_policy_or_bytes(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            path, state = root / "plan.json", root / "resume.json"
            owner = root / ".github/release-prs/1.2.0.json"
            owner.parent.mkdir(parents=True)
            owner.write_text(json.dumps(dict(version="1.2.0", channel="release", bridge="self", notes="Changes")), encoding="utf-8")
            manifest = json.dumps(dict(commit=COMMIT, build=202612151000, version="1.2.0", channel="release",
                                       notes="Instructions\n\n升级说明\n\nChanges")).encode()  # i18n-ignore
            args = ("example/project", "v1.2.0")
            with patch.object(Path, "cwd", return_value=root), \
                    patch.object(release, "tag_commit", return_value=COMMIT), \
                    patch.object(release, "snapshot", return_value=b"candidate"), \
                    patch.object(release, "stable_baseline", return_value=("v1.1.0", OTHER, b"previous")), \
                    patch.object(resume, "release_assets", return_value=[{"name": "ci-latest.json"}]), \
                    patch.object(resume, "download", return_value=manifest) as download:
                self.assertEqual(resume.prepare(*args, COMMIT, state, "gh", path), (202612151000, True, False))
                resume.restore(*args, root, "gh", state, COMMIT, path)
                self.assertEqual((root / "bin/ci-latest.json").read_bytes(), manifest)
                download.return_value = manifest + b" "
                with self.assertRaisesRegex(resume.ResumeError, "changed"):
                    resume.restore(*args, root, "gh", state, COMMIT, path)
                (root / "previous-policy.json").write_bytes(b"changed")
                with self.assertRaisesRegex(release.ReleaseError, "policy"):
                    resume.restore(*args, root, "gh", state, COMMIT, path)

    def test_only_the_audited_tag_and_commit_can_bootstrap_without_a_snapshot(self):
        tag, commit = release.BOOTSTRAP
        for source in (commit, OTHER):
            manifest = json.dumps(dict(version=tag[1:], channel="release", commit=source))
            with patch.object(release, "latest_tag", return_value=tag), \
                    patch.object(release, "tag_commit", return_value=source), \
                    patch.object(subprocess, "check_output", return_value=manifest), \
                    patch.object(release, "snapshot", side_effect=release.ReleaseError("missing snapshot")):
                if source == commit:
                    previous = release.stable_baseline("nwverse/persona")[2]
                    self.assertEqual(hashlib.sha256(previous).hexdigest(),
                                     "5d994bc5120c8e6efc7e4c9451b263887cb91eb3955c7066c4b34c3574df7115")
                else:
                    with self.assertRaisesRegex(release.ReleaseError, "missing snapshot"):
                        release.stable_baseline("nwverse/persona")

    def test_rebind_signed_darwin_updates_only_darwin_archives_and_indexes(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            downloads = root / "downloads"
            downloads.mkdir()
            plan_path = root / "plan.json"
            build = 202611301200
            release.write_plan(plan_path, "nwverse/persona", "release", "0.9.2", COMMIT, 103, OTHER, build=build)

            dc_bytes = (f"{release.DEPLOYED_COMMITS_HEADER}\n# repo: nwverse/persona\n"
                        f"{COMMIT} feat: Publish release history (#28238)\n").encode("utf-8")
            dc_sha = hashlib.sha256(dc_bytes).hexdigest()

            def build_manifest(raw_map):
                m = {
                    "version": "0.9.2",
                    "notes": "Instructions\n\n升级说明\n\nChanges",  # i18n-ignore
                    "commit": COMMIT,
                    "build": build,
                    "channel": "release",
                    "files": {},
                    "links": {},
                    "nodes": {},
                    "programs": {},
                    "deployed_commits": {"name": "deployed-commits.txt", "size": len(dc_bytes), "sha256": dc_sha},
                }
                (downloads / "deployed-commits.txt").write_bytes(dc_bytes)
                sums = []
                for name, raw in sorted(raw_map.items()):
                    packed = gzip.compress(raw, mtime=0)
                    (downloads / name).write_bytes(packed)
                    sha = hashlib.sha256(packed).hexdigest()
                    sums.append(f"{sha}  {name}\n")
                    entry = {"name": name, "size": len(packed), "sha256": sha,
                             "binary_sha256": hashlib.sha256(raw).hexdigest()}
                    base = name.removesuffix(".gz")
                    if base.endswith(".exe"):
                        prog, rest = base.split("-", 1)
                        plat = rest.removesuffix(".exe")
                    else:
                        prog, plat = base.rsplit("-", 2)[0], "-".join(base.rsplit("-", 2)[1:])
                    if prog == "personad":
                        m["files"][plat] = entry
                    elif prog == "persona-link":
                        m["links"][plat] = entry
                    elif prog == "persona-node":
                        m["nodes"].setdefault(prog, {})[plat] = entry
                    else:
                        m["programs"].setdefault(prog, {})[plat] = entry
                sums.append(f"{dc_sha}  deployed-commits.txt\n")
                (downloads / "SHA256SUMS").write_text("".join(sorted(sums, key=lambda line: line.split("  ", 1)[1])), encoding="utf-8")
                (downloads / "latest.json").write_text(json.dumps(m), encoding="utf-8")

            raw_files = {}
            for prog in ("personad", "persona-node", "persona-link", "persona-hub", "persona-manager"):
                for arch in ("amd64", "arm64"):
                    raw_files[f"{prog}-darwin-{arch}.gz"] = f"unsigned-{prog}-{arch}".encode()
                    raw_files[f"{prog}-linux-{arch}.gz"] = f"linux-{prog}-{arch}".encode()
            for prog in ("personad", "persona-node", "persona-link"):
                raw_files[f"{prog}-windows-amd64.exe.gz"] = f"win-{prog}".encode()
            build_manifest(raw_files)
            for name in ("install.sh", "VERSION"):
                (downloads / name).write_text(name, encoding="utf-8")
            release.bind_cli_web(plan_path, downloads)
            extra = root / "extra"
            extra.mkdir()
            (extra / "Persona-0.9.2-android.apk").write_bytes(b"apk-bytes")
            (extra / "android.json").write_text('{"version":"0.9.2"}', encoding="utf-8")
            release.verify_artifacts(plan_path, "nwverse/persona", "release", COMMIT, (extra,), merge_commit=OTHER)
            # Materialize extra files into downloads as verify job does.
            for name in ("Persona-0.9.2-android.apk", "android.json"):
                (downloads / name).write_bytes((extra / name).read_bytes())
            # Refresh plan paths to downloads/.
            plan_data = json.loads(plan_path.read_text(encoding="utf-8"))
            for item in plan_data["artifacts"]:
                item["path"] = str(downloads / item["name"])
            plan_path.write_text(json.dumps(plan_data, indent=2) + "\n", encoding="utf-8")

            # Unchanged Darwin archives must fail closed.
            with self.assertRaisesRegex(release.ReleaseError, "was not updated"):
                release.rebind_signed_darwin(plan_path, downloads, "nwverse/persona", "release", COMMIT, OTHER)

            # Update all 10 Darwin archives with signed bytes and rebuild SHA256SUMS + latest.json.
            pre_rebind_plan = plan_path.read_text(encoding="utf-8")
            signed_raw = dict(raw_files)
            for name in release.DARWIN_CLI_ARCHIVES:
                signed_raw[name] = b"signed-" + raw_files[name]
            build_manifest(signed_raw)
            manifest_path = downloads / "latest.json"
            signed = manifest_path.read_bytes()
            manifest_path.write_text(json.dumps(dict(json.loads(signed), notes="Changes")), encoding="utf-8")
            with self.assertRaisesRegex(release.ReleaseError, "changed the verified release notes"):
                release.rebind_signed_darwin(plan_path, downloads, "nwverse/persona", "release", COMMIT, OTHER)
            manifest_path.write_bytes(signed)

            rebound = release.rebind_signed_darwin(plan_path, downloads, "nwverse/persona", "release", COMMIT, OTHER)
            self.assertTrue(rebound["darwin_cli_signed"])
            rebound_by_name = {item["name"]: item["sha256"] for item in rebound["artifacts"]}
            self.assertEqual(
                rebound_by_name["personad-darwin-arm64.gz"],
                hashlib.sha256((downloads / "personad-darwin-arm64.gz").read_bytes()).hexdigest(),
            )
            self.assertEqual(
                rebound_by_name["personad-linux-amd64.gz"],
                hashlib.sha256((downloads / "personad-linux-amd64.gz").read_bytes()).hexdigest(),
            )
            # verify_artifacts passes on the rebound plan.
            release.verify_artifacts(plan_path, "nwverse/persona", "release", COMMIT, (), merge_commit=OTHER)

            # Negative checks against the pre-rebind verified plan.
            plan_path.write_text(pre_rebind_plan, encoding="utf-8")

            # Tampering with a non-Darwin artifact fails closed.
            orig_linux = (downloads / "personad-linux-amd64.gz").read_bytes()
            (downloads / "personad-linux-amd64.gz").write_bytes(b"tampered")
            with self.assertRaisesRegex(release.ReleaseError, "non-darwin artifact changed"):
                release.rebind_signed_darwin(plan_path, downloads, "nwverse/persona", "release", COMMIT, OTHER)
            (downloads / "personad-linux-amd64.gz").write_bytes(orig_linux)

            # Adding an unexpected file fails closed.
            (downloads / "rogue.txt").write_text("bad", encoding="utf-8")
            with self.assertRaisesRegex(release.ReleaseError, "differ from the verified plan"):
                release.rebind_signed_darwin(plan_path, downloads, "nwverse/persona", "release", COMMIT, OTHER)
            (downloads / "rogue.txt").unlink()

            # Tampering with deployed-commits.txt during Darwin signing fails closed.
            (downloads / "deployed-commits.txt").write_bytes(dc_bytes + b"# tampered\n")
            with self.assertRaisesRegex(release.ReleaseError, "non-darwin artifact changed"):
                release.rebind_signed_darwin(plan_path, downloads, "nwverse/persona", "release", COMMIT, OTHER)
            (downloads / "deployed-commits.txt").write_bytes(dc_bytes)

            # Tampering with latest.json channel fails closed.
            bad_manifest = json.loads((downloads / "latest.json").read_text(encoding="utf-8"))
            bad_manifest["channel"] = "beta"
            (downloads / "latest.json").write_text(json.dumps(bad_manifest), encoding="utf-8")
            with self.assertRaisesRegex(release.ReleaseError, "exact version, source, build and channel"):
                release.rebind_signed_darwin(plan_path, downloads, "nwverse/persona", "release", COMMIT, OTHER)

    def test_schedule_version_honors_reserved_stable_and_retry_branches(self):
        with patch.object(release, "tags", return_value={"v0.9.1": "a" * 40, "v0.9.1-beta.8": "b" * 40}):
            for reserved in (("0.9.2",), ("v0.9.2",), ("0.9.2-r1",)):
                with self.subTest(reserved=reserved), self.assertRaises(release.ReleaseError):
                    release.schedule_version(
                        "nwverse/persona", "release", "v0.9.1", COMMIT, OTHER,
                        ["fix: repair a bug"], reserved=reserved,
                    )
                with self.subTest(next_reserved=reserved), self.assertRaises(release.ReleaseError):
                    release.next_version("nwverse/persona", False, "0.9.2", reserved=reserved)
            self.assertEqual(
                release.schedule_version(
                    "nwverse/persona", "beta", "v0.9.1", COMMIT, OTHER, [],
                    reserved=("0.9.1-beta.9-r2",),
                ),
                "0.9.1-beta.10",
            )

    def test_release_title_rejects_uppercase_beta_zero_beta_and_leading_zero_versions(self):
        for title in (
            "release: v0.9.2-BETA.1",
            "release: v0.9.2-Beta.2",
            "release: v0.9.2-beta.0",
            "release: v01.9.2",
            "release: v0.09.2",
            "release: v0.9.02",
        ):
            for beta in (False, True):
                with self.subTest(title=title, beta=beta), self.assertRaises(release.ReleaseError):
                    release.release_title(title, beta)

    def test_breaking_feat_subjects_trigger_minor_bump(self):
        for subject in (
            "feat!: replace legacy wire endpoint",
            "feat(hub)!: drop unversioned RPC",
            "Feat(web): add keyboard shortcut",
        ):
            with self.subTest(subject=subject):
                self.assertTrue(release.feature_subject(subject))
                self.assertEqual(release.stable_version("v0.9.1", [subject]), "0.10.0")

    def test_verify_pr_rejects_null_author_and_missing_or_invalid_head_oid(self):
        for change in ({"author": None}, {"headRefOid": None}, {"headRefOid": "not-a-sha"}):
            with self.subTest(change=change), self.assertRaises(release.ReleaseError):
                release.verify_pr(self.pr(**change), "nwverse/persona", True)

    def test_check_manifest_bytes_rejects_traversal_symlinks_and_bool_size(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            downloads = root / "downloads"
            downloads.mkdir()
            raw = b"exact executable bytes"
            packed = gzip.compress(raw, mtime=0)
            outside = root / "outside.gz"
            outside.write_bytes(packed)
            good_outside = {
                "name": "../outside.gz",
                "size": len(packed),
                "sha256": hashlib.sha256(packed).hexdigest(),
                "binary_sha256": hashlib.sha256(raw).hexdigest(),
            }
            with self.assertRaises(release.ReleaseError):
                release.check_manifest_bytes(downloads, good_outside)

            link = downloads / "personad-linux-amd64.gz"
            link.symlink_to(outside)
            with self.assertRaises(release.ReleaseError):
                release.check_manifest_bytes(downloads, {**good_outside, "name": "personad-linux-amd64.gz"})
            link.unlink()

            one_byte = downloads / "one.gz"
            one_byte.write_bytes(b"x")
            with self.assertRaises(release.ReleaseError):
                release.check_manifest_bytes(downloads, {
                    "name": "one.gz",
                    "size": True,
                    "sha256": hashlib.sha256(b"x").hexdigest(),
                    "binary_sha256": "0" * 64,
                })

    def test_find_release_pr_enforces_exact_release_title_case(self):
        pulls = [{
            "number": 205,
            "merged_at": "2026-11-30T10:00:00Z",
            "draft": False,
            "base": {"ref": "main"},
            "head": {"repo": {"full_name": "nwverse/persona"}},
            "user": {"login": "chyroc"},
            "title": "RELEASE: v0.9.2",
            "merge_commit_sha": COMMIT,
        }]

        def runner(argv, **kwargs):
            data = ([{"items": pulls, "total_count": 1, "incomplete_results": False}]
                    if "search/issues" in argv[-1] else dict(pulls[0], merged_by={"login": "chyroc"}))
            return subprocess.CompletedProcess(argv, 0, stdout=json.dumps(data), stderr="")

        self.assertIsNone(release.find_release_pr("nwverse/persona", "v0.9.2", COMMIT, runner=runner))

    def _run_stable_baseline_delta(
        self,
        *,
        tag="v0.32.0",
        tag_commit=COMMIT,
        manifest=None,
        compare=None,
        compare_raw=None,
        compare_error=None,
        policies=None,
        snapshot_error=None,
        repository="nwverse/persona",
        gh="gh",
    ):
        if manifest is None:
            manifest = {"version": tag[1:], "commit": OTHER, "channel": "release"}
        if compare is None and compare_raw is None and compare_error is None:
            compare = {
                "status": "ahead",
                "behind_by": 0,
                "ahead_by": 1,
                "files": [
                    {
                        "filename": "apple/PersonaWatch/PersonaWatchApp.swift",
                        "status": "modified",
                    }
                ],
            }
        policy_bytes = b'{"schema":1,"protocol":1}\n'
        policy_map = (
            {tag_commit: policy_bytes, OTHER: policy_bytes}
            if policies is None
            else dict(policies)
        )
        calls = []

        def fake_check_output(argv, **kwargs):
            calls.append(list(argv))
            if argv[1] == "release":
                return json.dumps(manifest)
            endpoint = argv[2]
            if f"repos/{repository}/compare/" in endpoint:
                if compare_error is not None:
                    raise compare_error
                if compare_raw is not None:
                    return compare_raw
                return json.dumps(compare)
            if f"repos/{repository}/contents/{release.POLICY_PATH}?ref=" in endpoint:
                ref = endpoint.split("?ref=", 1)[1]
                if snapshot_error is not None and ref in snapshot_error:
                    raise snapshot_error[ref]
                return json.dumps({"content": base64.b64encode(policy_map[ref]).decode()})
            raise AssertionError(f"unexpected subprocess command: {argv}")

        with patch.object(release, "latest_tag", return_value=tag), \
                patch.object(release, "tag_commit", return_value=tag_commit), \
                patch.object(subprocess, "check_output", side_effect=fake_check_output):
            result = release.stable_baseline(repository, gh=gh)
        return result, calls

    def test_stable_baseline_allows_apple_only_tag_delta(self):
        tag_commit = "5878364020058a2def616b861ad5d14331f3f0ad"
        manifest_commit = "fc5d58e0132e4a5f73afb16c1807dd47aa649d82"
        policy = b'{"schema":1,"protocol":3}\n'
        result, calls = self._run_stable_baseline_delta(
            tag="v0.32.0",
            tag_commit=tag_commit,
            manifest={"version": "0.32.0", "commit": manifest_commit, "channel": "release"},
            policies={tag_commit: policy, manifest_commit: policy},
            gh="/custom/gh",
        )
        self.assertEqual(result, ("v0.32.0", tag_commit, policy))
        self.assertEqual(calls[0][0], "/custom/gh")
        self.assertEqual(
            calls[1],
            ["/custom/gh", "api", f"repos/nwverse/persona/compare/{manifest_commit}...{tag_commit}"],
        )
        self.assertEqual(
            calls[2],
            ["/custom/gh", "api", f"repos/nwverse/persona/contents/{release.POLICY_PATH}?ref={tag_commit}"],
        )
        self.assertEqual(
            calls[3],
            ["/custom/gh", "api", f"repos/nwverse/persona/contents/{release.POLICY_PATH}?ref={manifest_commit}"],
        )

        # Multi-file delta including rename/copy within apple/, explicit None previous_filename,
        # and upper-bound commit/file counts (ahead_by == 250, len(files) == 299).
        many_files = [
            {"filename": "apple/PersonaWatch/PersonaWatchApp.swift", "status": "modified", "previous_filename": None},
            {"filename": "apple/Persona/New.swift", "status": "renamed", "previous_filename": "apple/Persona/Old.swift"},
            {"filename": "apple/Persona/Copy.swift", "status": "copied", "previous_filename": "apple/Persona/Base.swift"},
            *[
                {"filename": f"apple/Persona/File{idx}.swift", "status": "modified"}
                for idx in range(296)
            ],
        ]
        self.assertEqual(len(many_files), 299)
        result, _ = self._run_stable_baseline_delta(
            compare={"status": "ahead", "behind_by": 0, "ahead_by": 250, "files": many_files},
        )
        self.assertEqual(result[:2], ("v0.32.0", COMMIT))

        # Exact match never calls the compare endpoint.
        result, calls = self._run_stable_baseline_delta(
            manifest={"version": "0.32.0", "commit": COMMIT, "channel": "release"},
        )
        self.assertEqual(result[:2], ("v0.32.0", COMMIT))
        self.assertFalse(any("/compare/" in arg for argv in calls for arg in argv))

    def test_stable_baseline_apple_only_delta_works_with_publication_plan_and_check_baseline(self):
        policy = b'{"schema":1,"protocol":3}\n'
        candidate_commit = "c" * 40
        descriptor = {"version": "0.33.0", "channel": "release", "commit": candidate_commit, "bridge": "none"}

        def fake_check_output(argv, **kwargs):
            if argv[1] == "release":
                return json.dumps({"version": "0.32.0", "commit": OTHER, "channel": "release"})
            endpoint = argv[2]
            if endpoint == "repos/nwverse/persona/releases/latest":
                return json.dumps({"tag_name": "v0.32.0", "prerelease": False, "draft": False})
            if endpoint == f"repos/nwverse/persona/compare/{OTHER}...{COMMIT}":
                return json.dumps({
                    "status": "ahead",
                    "behind_by": 0,
                    "ahead_by": 1,
                    "files": [{"filename": "apple/PersonaWatch/PersonaWatchApp.swift", "status": "modified"}],
                })
            if endpoint.startswith(f"repos/nwverse/persona/contents/{release.POLICY_PATH}?ref="):
                return json.dumps({"content": base64.b64encode(policy).decode()})
            raise AssertionError(f"unexpected subprocess command: {argv}")

        with tempfile.TemporaryDirectory() as tmp, \
                patch.object(release, "tag_commit", return_value=COMMIT), \
                patch.object(subprocess, "check_output", side_effect=fake_check_output):
            plan = release.publication_plan(
                Path(tmp) / "plan.json",
                "nwverse/persona",
                descriptor,
                202612151200,
                7,
                candidate_commit,
                candidate_commit,
            )
            self.assertEqual(plan["previous_stable"], release.baseline_record("v0.32.0", COMMIT, policy))
            self.assertEqual((Path(tmp) / "previous-policy.json").read_bytes(), policy)
            release.check_baseline(plan)

    def test_stable_baseline_rejects_mismatched_version_channel_and_invalid_manifest_commit(self):
        disagree = re.escape(release.BASELINE_DISAGREEMENT)
        bad_manifests = [
            [],
            "not-a-dict",
            {"version": "0.31.0", "commit": OTHER, "channel": "release"},
            {"version": "0.32.0", "commit": OTHER, "channel": "beta"},
            {"version": "0.32.0", "commit": COMMIT, "channel": "beta"},
            {"version": "0.32.0", "channel": "release"},
            {"version": "0.32.0", "commit": None, "channel": "release"},
            {"version": "0.32.0", "commit": 123, "channel": "release"},
            {"version": "0.32.0", "commit": True, "channel": "release"},
            {"version": "0.32.0", "commit": "", "channel": "release"},
            {"version": "0.32.0", "commit": "B" * 40, "channel": "release"},
            {"version": "0.32.0", "commit": "b" * 39, "channel": "release"},
            {"version": "0.32.0", "commit": "b" * 41, "channel": "release"},
            {"version": "0.32.0", "commit": "g" * 40, "channel": "release"},
            {"version": "0.32.0", "commit": "b" * 40 + "\n", "channel": "release"},
        ]
        for manifest in bad_manifests:
            with self.subTest(manifest=manifest):
                calls = []

                def fake_check_output(argv, **kwargs):
                    calls.append(list(argv))
                    if argv[1] == "release":
                        return json.dumps(manifest)
                    raise AssertionError(f"compare or snapshot must not run for invalid manifest: {argv}")

                with patch.object(release, "latest_tag", return_value="v0.32.0"), \
                        patch.object(release, "tag_commit", return_value=COMMIT), \
                        patch.object(subprocess, "check_output", side_effect=fake_check_output):
                    with self.assertRaisesRegex(release.ReleaseError, disagree):
                        release.stable_baseline("nwverse/persona")
                self.assertEqual(len(calls), 1)

    def test_stable_baseline_rejects_compare_errors_and_invalid_compare_metadata(self):
        disagree = re.escape(release.BASELINE_DISAGREEMENT)
        for label, kwargs in (
            ("called-process-error", {"compare_error": subprocess.CalledProcessError(1, ["gh", "api"])}),
            ("timeout-expired", {"compare_error": subprocess.TimeoutExpired(["gh", "api"], 60)}),
            ("invalid-json", {"compare_raw": "{not-json"}),
            ("json-list", {"compare_raw": "[]"}),
            ("json-null", {"compare_raw": "null"}),
            ("json-string", {"compare_raw": '"ahead"'}),
            ("json-int", {"compare_raw": "1"}),
        ):
            with self.subTest(case=label):
                with self.assertRaisesRegex(release.ReleaseError, disagree):
                    self._run_stable_baseline_delta(**kwargs)

        valid_files = [{"filename": "apple/PersonaWatch/PersonaWatchApp.swift", "status": "modified"}]
        bad_compares = [
            {"behind_by": 0, "ahead_by": 1, "files": valid_files},
            {"status": "identical", "behind_by": 0, "ahead_by": 1, "files": valid_files},
            {"status": "behind", "behind_by": 0, "ahead_by": 1, "files": valid_files},
            {"status": "diverged", "behind_by": 0, "ahead_by": 1, "files": valid_files},
            {"status": None, "behind_by": 0, "ahead_by": 1, "files": valid_files},
            {"status": "ahead", "ahead_by": 1, "files": valid_files},
            {"status": "ahead", "behind_by": 1, "ahead_by": 1, "files": valid_files},
            {"status": "ahead", "behind_by": -1, "ahead_by": 1, "files": valid_files},
            {"status": "ahead", "behind_by": False, "ahead_by": 1, "files": valid_files},
            {"status": "ahead", "behind_by": True, "ahead_by": 1, "files": valid_files},
            {"status": "ahead", "behind_by": "0", "ahead_by": 1, "files": valid_files},
            {"status": "ahead", "behind_by": 0.0, "ahead_by": 1, "files": valid_files},
            {"status": "ahead", "behind_by": 0, "files": valid_files},
            {"status": "ahead", "behind_by": 0, "ahead_by": 0, "files": valid_files},
            {"status": "ahead", "behind_by": 0, "ahead_by": -1, "files": valid_files},
            {"status": "ahead", "behind_by": 0, "ahead_by": 251, "files": valid_files},
            {"status": "ahead", "behind_by": 0, "ahead_by": True, "files": valid_files},
            {"status": "ahead", "behind_by": 0, "ahead_by": False, "files": valid_files},
            {"status": "ahead", "behind_by": 0, "ahead_by": "1", "files": valid_files},
            {"status": "ahead", "behind_by": 0, "ahead_by": 1.0, "files": valid_files},
            {"status": "ahead", "behind_by": 0, "ahead_by": 1},
            {"status": "ahead", "behind_by": 0, "ahead_by": 1, "files": None},
            {"status": "ahead", "behind_by": 0, "ahead_by": 1, "files": {}},
            {"status": "ahead", "behind_by": 0, "ahead_by": 1, "files": "apple/App.swift"},
            {"status": "ahead", "behind_by": 0, "ahead_by": 1, "files": []},
            {
                "status": "ahead",
                "behind_by": 0,
                "ahead_by": 1,
                "files": [{"filename": f"apple/F{idx}.swift"} for idx in range(300)],
            },
            {
                "status": "ahead",
                "behind_by": 0,
                "ahead_by": 1,
                "files": [{"filename": f"apple/F{idx}.swift"} for idx in range(301)],
            },
        ]
        for compare in bad_compares:
            with self.subTest(compare=compare):
                with self.assertRaisesRegex(release.ReleaseError, disagree):
                    self._run_stable_baseline_delta(compare=compare)

    def test_stable_baseline_rejects_non_allowlisted_or_malformed_delta_files(self):
        disagree = re.escape(release.BASELINE_DISAGREEMENT)
        bad_file_lists = [
            [None],
            ["apple/App.swift"],
            [123],
            [[]],
            [{}],
            [{"filename": None}],
            [{"filename": 123}],
            [{"filename": ""}],
            [{"filename": "apple"}],
            [{"filename": "apple/"}],
            [{"filename": "/apple/App.swift"}],
            [{"filename": "apple\\App.swift"}],
            [{"filename": "apple/sub\\App.swift"}],
            [{"filename": "apple//App.swift"}],
            [{"filename": "apple/./App.swift"}],
            [{"filename": "apple/../server/main.go"}],
            [{"filename": "apple/sub/../App.swift"}],
            [{"filename": "apple/App.swift\x00"}],
            [{"filename": "apple/App.swift\n"}],
            [{"filename": "apple/App.swift\r"}],
            [{"filename": "apple/App.swift\t"}],
            [{"filename": "apple/App.swift\x7f"}],
            [{"filename": "apple/App.swift\x85"}],
            [{"filename": "apple2/App.swift"}],
            [{"filename": "APPLE/App.swift"}],
            [{"filename": "server/internal/hub/server.go"}],
            [{"filename": "apple/App.swift"}, {"filename": "server/main.go"}],
            [{"filename": "apple/New.swift", "status": "renamed", "previous_filename": "server/old.go"}],
            [{"filename": "apple/New.swift", "status": "copied", "previous_filename": "server/old.go"}],
            [{"filename": "apple/New.swift", "previous_filename": ""}],
            [{"filename": "apple/New.swift", "previous_filename": 123}],
            [{"filename": "apple/New.swift", "previous_filename": "apple/../server/old.go"}],
            [{"filename": "apple/New.swift", "previous_filename": "/apple/old.swift"}],
            [{"filename": "apple/New.swift", "previous_filename": "apple\\old.swift"}],
            [{"filename": "apple/New.swift", "status": "renamed"}],
            [{"filename": "apple/New.swift", "status": "renamed", "previous_filename": None}],
            [{"filename": "apple/New.swift", "status": "copied"}],
            [{"filename": "apple/New.swift", "status": "copied", "previous_filename": None}],
        ]
        for files in bad_file_lists:
            with self.subTest(files=files):
                with self.assertRaisesRegex(release.ReleaseError, disagree):
                    self._run_stable_baseline_delta(
                        compare={"status": "ahead", "behind_by": 0, "ahead_by": 1, "files": files},
                    )

    def test_stable_baseline_rejects_policy_mismatch_or_snapshot_errors_in_delta(self):
        disagree = re.escape(release.BASELINE_DISAGREEMENT)
        with self.assertRaisesRegex(release.ReleaseError, disagree):
            self._run_stable_baseline_delta(
                policies={
                    COMMIT: b'{"schema":1,"protocol":2}\n',
                    OTHER: b'{"schema":1,"protocol":1}\n',
                },
            )
        with self.assertRaisesRegex(release.ReleaseError, disagree):
            self._run_stable_baseline_delta(
                policies={
                    COMMIT: b'{"schema":1,"protocol":1}\n',
                    OTHER: b'{"schema":1,"protocol":1} \n',
                },
            )
        for failing_ref in (COMMIT, OTHER):
            with self.subTest(failing_ref=failing_ref):
                with self.assertRaisesRegex(release.ReleaseError, disagree):
                    self._run_stable_baseline_delta(
                        snapshot_error={failing_ref: subprocess.CalledProcessError(1, ["gh", "api"])},
                    )
        # BOOTSTRAP shortcut only applies to exact commit match, never to a tag delta.
        tag, bootstrap_commit = release.BOOTSTRAP
        with self.assertRaisesRegex(release.ReleaseError, disagree):
            self._run_stable_baseline_delta(
                tag=tag,
                tag_commit=bootstrap_commit,
                manifest={"version": tag[1:], "commit": OTHER, "channel": "release"},
                snapshot_error={bootstrap_commit: subprocess.CalledProcessError(1, ["gh", "api"])},
            )


if __name__ == "__main__":
    unittest.main()
