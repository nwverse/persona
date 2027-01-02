"""Automated discovery, cross-generation inheritance, and enforcement of stable supersedes pins."""
from __future__ import annotations

import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_pr as release


GIT_ENV = {
    "GIT_AUTHOR_NAME": "Test",
    "GIT_AUTHOR_EMAIL": "test@example.com",
    "GIT_COMMITTER_NAME": "Test",
    "GIT_COMMITTER_EMAIL": "test@example.com",
}


class TempGitRepo:
    """Minimal real Git repository for testing off-main stable release topologies."""

    def __init__(self, root: Path):
        self.root = root
        self.git("init", "-b", "main")

    def git(self, *args, check=True):
        res = subprocess.run(
            ["git", *args],
            cwd=self.root,
            env=GIT_ENV,
            capture_output=True,
            text=True,
            check=check,
        )
        return res.stdout.strip()

    def write(self, rel: str, content: str):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content, encoding="utf-8")

    def commit(self, message: str, files: dict[str, str] | None = None) -> str:
        for rel, content in (files or {}).items():
            self.write(rel, content)
        self.git("add", "-A")
        self.git("commit", "-m", message)
        return self.git("rev-parse", "HEAD")

    def checkout(self, ref: str, new_branch: str | None = None):
        if new_branch:
            self.git("checkout", "-b", new_branch, ref)
        else:
            self.git("checkout", ref)

    def tag(self, name: str, ref: str = "HEAD"):
        self.git("tag", "-a", name, ref, "-m", f"Persona {name}")
        return self.git("rev-parse", f"{name}^{{commit}}")


class StableSupersedesTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="persona-supersedes-test-")
        self.addCleanup(tmp.cleanup)
        self.repo = TempGitRepo(Path(tmp.name))

    def test_on_main_history_requires_no_supersedes(self):
        c1 = self.repo.commit("init", {"app.txt": "v1\n"})
        self.repo.tag("v0.30.0", c1)
        c2 = self.repo.commit("feat: next", {"app.txt": "v2\n"})
        self.repo.tag("v0.31.0", c2)
        c3 = self.repo.commit("fix: patch", {"app.txt": "v3\n"})

        required = release.discover_required_supersedes(
            "nwverse/persona", "0.31.1", c3,
            releases=[("v0.31.0", c2), ("v0.30.0", c1)],
            cwd=self.repo.root,
        )
        self.assertEqual(required, [])

    def test_off_main_cherry_pick_release_auto_detected_and_inherited_across_generations(self):
        base = self.repo.commit("base", {"a.txt": "a0\n", "b.txt": "b0\n", "c.txt": "c0\n"})

        # Main advances with unrelated work before the three fixes merge.
        self.repo.commit("feat: unrelated mainline commit", {"main_only.txt": "m0\n"})
        m1 = self.repo.commit("fix(desktop): fix compat (#50022)", {"a.txt": "a1\n"})
        m2 = self.repo.commit("fix(ios): rename callback (#50051)", {"b.txt": "b1\n"})
        m3 = self.repo.commit("perf(web): split overlays (#50061)", {"c.txt": "c1\n"})

        # Cut v0.30.0 on an off-main branch cherry-picking those 3 commits onto base.
        self.repo.checkout(base, new_branch="release/v0.30.0-pin")
        self.repo.git("cherry-pick", m1, m2, m3)
        v30 = self.repo.git("rev-parse", "HEAD")
        self.repo.tag("v0.30.0", v30)
        self.assertNotEqual(v30, m3)

        # v0.31.0 lands on main (e.g., forgot supersedes!).
        self.repo.checkout("main")
        v31 = self.repo.commit("feat: release 0.31", {"d.txt": "d1\n"})
        self.repo.tag("v0.31.0", v31)

        # Direct next stable (v0.30.0 -> v0.31.0) detects v0.30.0.
        req_31 = release.discover_required_supersedes(
            "nwverse/persona", "0.31.0", v31,
            releases=[("v0.30.0", v30)],
            cwd=self.repo.root,
        )
        self.assertEqual(req_31, [f"0.30.0={v30}"])

        # Cross-generation (v0.30.0 -> v0.31.0 [missed supersedes] -> v0.31.1 / v0.32.0):
        # even though v0.31.0 is on-main and carried no supersedes, v0.31.1 and v0.32.0
        # still detect stranded off-main v0.30.0 so v0.30.0 hubs can auto-upgrade past v0.31.0.
        v32 = self.repo.commit("fix: next stable", {"e.txt": "e1\n"})
        for next_ver in ("0.31.1", "0.32.0"):
            with self.subTest(next_ver=next_ver):
                req_next = release.discover_required_supersedes(
                    "nwverse/persona", next_ver, v32,
                    releases=[("v0.31.0", v31), ("v0.30.0", v30)],
                    cwd=self.repo.root,
                )
                self.assertEqual(req_next, [f"0.30.0={v30}"])

    def test_cherry_pick_x_trailer_with_shifted_context_and_reverse_apply_proof(self):
        base = self.repo.commit("base", {
            "netaddr.go": "line1\nline2\nold_literal\nline4\nline5\n",
            "island.test.ts": (
                "const a = 1;\nconst b = 2;\nconst c = 3;\n"
                "const expected = true;\nconst timers = 0;\n"
                "const tail1 = 1;\nconst tail2 = 2;\nconst tail3 = 3;\n"
            ),
        })

        # Main evolves netaddr.go nearby AND lands the real cherry-pick source commit,
        # plus a larger PR that includes the island.test.ts type annotations.
        self.repo.commit("refactor: nearby context change", {
            "netaddr.go": "line1\nline2_changed\nold_literal\nline4\nline5\n",
        })
        main_fix = self.repo.commit("fix(netaddr): canonical metadata IPv4", {
            "netaddr.go": "line1\nline2_changed\nnew_octets\nline4\nline5\n",
        })
        self.repo.commit("fix(desktop): large PR with test annotations", {
            "island.test.ts": (
                "const a = 1;\nconst b = 2;\nconst c = 3;\n"
                "const expected: boolean = true;\nconst timers: number = 0;\n"
                "const tail1 = 1;\nconst tail2 = 2;\nconst tail3 = 3;\nconst extra = 4;\n"
            ),
            "other.ts": "export const ok = true;\n",
        })
        target = self.repo.commit("feat: next release", {"release.txt": "ok\n"})

        # Off-main v0.31.0 has:
        # 1) manual partial backport of island.test.ts (no trailer, different patch-id vs larger PR -> reverse-apply proof)
        # 2) cherry-pick -x of main_fix with shifted context (different patch-id -> trailer provenance proof)
        self.repo.checkout(base, new_branch="release/v0.31.0-pin")
        self.repo.commit("ci(release): apply test-only annotations onto v0.31.0 pin", {
            "island.test.ts": (
                "const a = 1;\nconst b = 2;\nconst c = 3;\n"
                "const expected: boolean = true;\nconst timers: number = 0;\n"
                "const tail1 = 1;\nconst tail2 = 2;\nconst tail3 = 3;\n"
            ),
        })
        v31 = self.repo.commit(
            f"fix(netaddr): canonical metadata IPv4\n\n(cherry picked from commit {main_fix})",
            {"netaddr.go": "line1\nline2\nnew_octets\nline4\nline5\n"},
        )
        self.repo.tag("v0.31.0", v31)

        self.repo.checkout("main")
        required = release.discover_required_supersedes(
            "nwverse/persona", "0.32.0", target,
            releases=[("v0.31.0", v31)],
            cwd=self.repo.root,
        )
        self.assertEqual(required, [f"0.31.0={v31}"])

    def test_inherited_supersedes_survives_beyond_lookback_window(self):
        base = self.repo.commit("base", {"x.txt": "0\n"})
        self.repo.commit("feat: unrelated", {"u.txt": "0\n"})
        m1 = self.repo.commit("fix: x", {"x.txt": "1\n"})
        self.repo.checkout(base, new_branch="release/v0.29.0-pin")
        self.repo.git("cherry-pick", m1)
        v29 = self.repo.git("rev-parse", "HEAD")
        self.repo.tag("v0.29.0", v29)

        self.repo.checkout("main")
        v30 = self.repo.commit("v30", {"y.txt": "30\n"})
        self.repo.tag("v0.30.0", v30)
        v31 = self.repo.commit("v31", {"y.txt": "31\n"})
        self.repo.tag("v0.31.0", v31)
        v32 = self.repo.commit("v32", {"y.txt": "32\n"})

        # lookback=1 only sees v0.31.0 directly, but inherited_supersedes carries v0.29.0 forward.
        required = release.discover_required_supersedes(
            "nwverse/persona", "0.32.0", v32,
            releases=[("v0.31.0", v31), ("v0.30.0", v30), ("v0.29.0", v29)],
            inherited_supersedes=[f"0.29.0={v29}"],
            lookback=1,
            cwd=self.repo.root,
        )
        self.assertEqual(required, [f"0.29.0={v29}"])

    def test_pre_continuity_pins_are_skipped_while_continuity_pins_are_required(self):
        # Simulate pre-continuity v0.26.0 (no continuity.go, diverged pin commit)
        # followed by v0.28.0 adding continuity.go and off-main v0.30.0 with continuity.go.
        base26 = self.repo.commit("base26", {"app.txt": "26\n"})
        self.repo.checkout(base26, new_branch="release/v0.26.0-pin")
        v26 = self.repo.commit("pin-only budget tweak", {"budget.txt": "492500\n"})
        self.repo.tag("v0.26.0", v26)

        self.repo.checkout("main")
        self.repo.commit("budget changed differently on main", {"budget.txt": "500000\n"})
        v28 = self.repo.commit("add continuity", {release.CONTINUITY_SOURCE_PATH: "package update\n"})
        self.repo.tag("v0.28.0", v28)
        self.repo.commit("feat: unrelated", {"u.txt": "1\n"})
        m30 = self.repo.commit("fix: merged fix", {"app.txt": "30\n"})

        self.repo.checkout(v28, new_branch="release/v0.30.0-pin")
        self.repo.git("cherry-pick", m30)
        v30 = self.repo.git("rev-parse", "HEAD")
        self.repo.tag("v0.30.0", v30)

        self.repo.checkout("main")
        v31 = self.repo.commit("next", {"app.txt": "31\n"})

        required = release.discover_required_supersedes(
            "nwverse/persona", "0.31.0", v31,
            releases=[("v0.30.0", v30), ("v0.28.0", v28), ("v0.26.0", v26)],
            cwd=self.repo.root,
        )
        self.assertEqual(required, [f"0.30.0={v30}"])

    def test_unmerged_off_main_commit_fails_closed_unless_explicitly_attested(self):
        base = self.repo.commit("base", {"app.txt": "base\n"})
        self.repo.checkout(base, new_branch="release/v0.30.0-pin")
        v30 = self.repo.commit("hotfix: never merged to main", {"hotfix.go": "security fix\n"})
        self.repo.tag("v0.30.0", v30)

        self.repo.checkout("main")
        v31 = self.repo.commit("feat: main without hotfix", {"other.txt": "ok\n"})

        with self.assertRaisesRegex(release.ReleaseError, r"v0\.30\.0.*not verified"):
            release.discover_required_supersedes(
                "nwverse/persona", "0.31.0", v31,
                releases=[("v0.30.0", v30)],
                cwd=self.repo.root,
            )

        # Explicit reviewed attestation is accepted.
        attested = release.discover_required_supersedes(
            "nwverse/persona", "0.31.0", v31,
            releases=[("v0.30.0", v30)],
            explicit_supersedes=[f"0.30.0={v30}"],
            cwd=self.repo.root,
        )
        self.assertEqual(attested, [f"0.30.0={v30}"])

    def test_gates_block_missing_supersedes_and_accept_complete_pins(self):
        base = self.repo.commit("base", {"f.txt": "0\n"})
        self.repo.commit("feat: unrelated", {"u.txt": "0\n"})
        m1 = self.repo.commit("fix: f", {"f.txt": "1\n"})
        self.repo.checkout(base, new_branch="release/v0.30.0-pin")
        self.repo.git("cherry-pick", m1)
        v30 = self.repo.git("rev-parse", "HEAD")
        self.repo.tag("v0.30.0", v30)

        self.repo.checkout("main")
        v31 = self.repo.commit("feat: v31", {"g.txt": "1\n"})
        expected_pin = f"0.30.0={v30}"

        self.addCleanup(os_chdir := __import__("os").chdir, __import__("os").getcwd())
        os_chdir(self.repo.root)

        desc_dir = self.repo.root / ".github" / "release-prs"
        desc_dir.mkdir(parents=True)
        desc_path = desc_dir / "0.31.0.json"
        plan_out = self.repo.root / "out" / "plan.json"

        with patch.object(release, "published_stable_releases", return_value=[("v0.30.0", v30)]), \
                patch.object(release, "previous_manifest_supersedes", return_value=[]), \
                patch.object(release, "stable_baseline", return_value=("v0.30.0", v30, b"policy")), \
                patch.object(release, "snapshot", return_value=b"policy"):
            # 1) release_pr.py resolve-supersedes writes the auto-detected pin.
            resolved_out = self.repo.root / "resolved.json"
            release.main([
                "--repository", "nwverse/persona", "--channel", "release",
                "resolve-supersedes", "--version", "0.31.0", "--commit", v31,
                "--out", str(resolved_out),
            ])
            self.assertEqual(json.loads(resolved_out.read_text(encoding="utf-8")), [expected_pin])

            # 2) release_pr.py plan REJECTS a descriptor missing supersedes.
            desc_path.write_text(json.dumps({
                "version": "0.31.0", "channel": "release", "commit": v31, "bridge": "none",
            }), encoding="utf-8")
            with self.assertRaisesRegex(release.ReleaseError, f"missing required supersedes.*0\\.30\\.0={v30}"):
                release.main([
                    "--repository", "nwverse/persona", "--channel", "release", "plan",
                    "--version", "0.31.0", "--commit", v31, "--pr", "10",
                    "--merge-commit", v31, "--build", "202701011200",
                    "--source-commit", v31, "--out", str(plan_out),
                ])

            # 3) dispatch-plan WITH descriptor missing supersedes REJECTS it.
            with self.assertRaisesRegex(release.ReleaseError, "missing required supersedes"):
                release.main([
                    "--repository", "nwverse/persona", "dispatch-plan",
                    "--version", "0.31.0", "--commit", v31, "--build", "202701011200",
                    "--root", str(self.repo.root), "--out", str(plan_out),
                ])

            # 4) Once descriptor includes supersedes (even with leading 'v'), plan + check-supersedes pass.
            desc_path.write_text(json.dumps({
                "version": "0.31.0", "channel": "release", "commit": v31, "bridge": "none",
                "supersedes": [f"v0.30.0={v30}"],
            }), encoding="utf-8")
            release.main([
                "--repository", "nwverse/persona", "--channel", "release", "plan",
                "--version", "0.31.0", "--commit", v31, "--pr", "10",
                "--merge-commit", v31, "--build", "202701011200",
                "--source-commit", v31, "--out", str(plan_out),
            ])
            plan_data = json.loads(plan_out.read_text(encoding="utf-8"))
            self.assertEqual(plan_data["supersedes"], [f"v0.30.0={v30}"])

            # 5) check-supersedes with --manifest rejects a manifest that dropped supersedes, and accepts one with it.
            manifest_path = self.repo.root / "latest.json"
            manifest_path.write_text(json.dumps({
                "version": "0.31.0", "commit": v31, "channel": "release", "build": 202701011200,
            }), encoding="utf-8")
            with self.assertRaisesRegex(release.ReleaseError, "missing required supersedes"):
                release.main([
                    "--repository", "nwverse/persona", "--channel", "release", "check-supersedes",
                    "--plan", str(plan_out), "--manifest", str(manifest_path),
                ])

            manifest_path.write_text(json.dumps({
                "version": "0.31.0", "commit": v31, "channel": "release", "build": 202701011200,
                "supersedes": [{"version": "0.30.0", "commit": v30}],
            }), encoding="utf-8")
            release.main([
                "--repository", "nwverse/persona", "--channel", "release", "check-supersedes",
                "--plan", str(plan_out), "--manifest", str(manifest_path),
            ])

            # 6) dispatch-plan WITHOUT descriptor auto-populates supersedes into plan.json!
            desc_path.unlink()
            dispatch_out = self.repo.root / "out" / "dispatch-plan.json"
            release.main([
                "--repository", "nwverse/persona", "dispatch-plan",
                "--version", "0.31.0", "--commit", v31, "--build", "202701011200",
                "--root", str(self.repo.root), "--out", str(dispatch_out),
            ])
            dispatch_data = json.loads(dispatch_out.read_text(encoding="utf-8"))
            self.assertEqual(dispatch_data["supersedes"], [expected_pin])

            # 7) standalone_plan with enforce_supersedes=True rejects missing pins and accepts present pins.
            standalone_out = self.repo.root / "out" / "standalone-plan.json"
            desc_path.write_text(json.dumps({
                "version": "0.31.0", "channel": "release", "commit": v31, "bridge": "none",
            }), encoding="utf-8")
            with patch.object(release, "tag_commit", return_value=v31):
                with self.assertRaisesRegex(release.ReleaseError, "missing required supersedes"):
                    release.standalone_plan(
                        standalone_out, "nwverse/persona", "v0.31.0", v31,
                        202701011200, self.repo.root, enforce_supersedes=True,
                    )
                desc_path.write_text(json.dumps({
                    "version": "0.31.0", "channel": "release", "commit": v31, "bridge": "none",
                    "supersedes": [expected_pin],
                }), encoding="utf-8")
                splan = release.standalone_plan(
                    standalone_out, "nwverse/persona", "v0.31.0", v31,
                    202701011200, self.repo.root, enforce_supersedes=True,
                )
                self.assertEqual(splan["supersedes"], [expected_pin])

    def test_validate_supersedes_rejects_self_commit_and_manifest_mismatch(self):
        c1 = "1" * 40
        c2 = "2" * 40
        with self.assertRaisesRegex(release.ReleaseError, "release commit itself"):
            release.validate_supersedes([f"0.30.0={c1}"], "release", "0.31.0", commit=c1)
        manifest = {"version": "0.31.0", "commit": c2, "channel": "release",
                    "supersedes": [{"version": "0.30.0", "commit": c1}]}
        self.assertEqual(release.verify_manifest_supersedes(manifest, [f"v0.30.0={c1}"]), [f"0.30.0={c1}"])
        with self.assertRaisesRegex(release.ReleaseError, "missing required supersedes"):
            release.verify_manifest_supersedes(
                {"version": "0.31.0", "commit": c2, "channel": "release"},
                [f"0.30.0={c1}"],
            )

    def test_bind_cli_web_rejects_manifest_missing_plan_supersedes(self):
        import gzip
        import hashlib
        c1 = "1" * 40
        c2 = "2" * 40
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            downloads = root / "downloads"
            downloads.mkdir()
            plan_path = root / "plan.json"
            release.write_plan(
                plan_path, "nwverse/persona", "release", "0.31.0", c2, 12, c2,
                build=202701011200, supersedes=[f"0.30.0={c1}"],
            )
            raw = b"binary"
            packed = gzip.compress(raw, mtime=0)
            (downloads / "personad-linux-amd64.gz").write_bytes(packed)
            entry = {
                "name": "personad-linux-amd64.gz", "size": len(packed),
                "sha256": hashlib.sha256(packed).hexdigest(),
                "binary_sha256": hashlib.sha256(raw).hexdigest(),
            }
            for name in ("install.sh", "VERSION"):
                (downloads / name).write_text(name, encoding="utf-8")
            history = f"{release.DEPLOYED_COMMITS_HEADER}\n# repo: nwverse/persona\n{c2} build\n".encode("utf-8")
            history_sha = hashlib.sha256(history).hexdigest()
            (downloads / release.DEPLOYED_COMMITS_NAME).write_bytes(history)
            (downloads / "SHA256SUMS").write_text(
                f"{history_sha}  {release.DEPLOYED_COMMITS_NAME}\n{entry['sha256']}  {entry['name']}\n", encoding="utf-8")
            manifest = {
                "version": "0.31.0", "commit": c2, "build": 202701011200,
                "channel": "release", "files": {"linux-amd64": entry}, "links": {}, "nodes": {},
                "deployed_commits": {"name": release.DEPLOYED_COMMITS_NAME, "size": len(history), "sha256": history_sha},
            }
            (downloads / "latest.json").write_text(json.dumps(manifest), encoding="utf-8")
            with self.assertRaisesRegex(release.ReleaseError, "missing required supersedes"):
                release.bind_cli_web(plan_path, downloads)
            manifest["supersedes"] = [{"version": "0.30.0", "commit": c1}]
            (downloads / "latest.json").write_text(json.dumps(manifest), encoding="utf-8")
            bound = release.bind_cli_web(plan_path, downloads)
            self.assertEqual(bound["supersedes"], [f"0.30.0={c1}"])

    def test_reverted_cherry_pick_hotfix_fails_closed(self):
        base = self.repo.commit("base", {
            "netaddr.go": "line1\nline2\nold_literal\nline4\nline5\n",
        })
        self.repo.commit("feat: unrelated", {"other.txt": "x\n"})
        main_fix = self.repo.commit("fix(netaddr): canonical metadata IPv4", {
            "netaddr.go": "line1\nline2\nnew_octets\nline4\nline5\n",
        })

        # Cut v0.30.0 off-main with cherry-pick -x of main_fix.
        self.repo.checkout(base, new_branch="release/v0.30.0-pin")
        self.repo.git("cherry-pick", "-x", main_fix)
        v30 = self.repo.git("rev-parse", "HEAD")
        self.repo.tag("v0.30.0", v30)

        # Now main reverts main_fix! Both git-cherry and cherry-pick trailer MUST fail closed.
        self.repo.checkout("main")
        self.repo.git("revert", "--no-edit", main_fix)
        v31_reverted = self.repo.git("rev-parse", "HEAD")

        with self.assertRaisesRegex(release.ReleaseError, r"v0\.30\.0.*not verified"):
            release.discover_required_supersedes(
                "nwverse/persona", "0.31.0", v31_reverted,
                releases=[("v0.30.0", v30)],
                cwd=self.repo.root,
            )

        # Even if a later commit rewrites the file after the revert, the reverted hotfix still fails closed.
        self.repo.checkout("main")
        v31_rewritten = self.repo.commit("refactor: rewrite netaddr differently", {
            "netaddr.go": "line1\nline2\ncompletely_different_code\nline4\nline5\n",
        })
        with self.assertRaisesRegex(release.ReleaseError, r"v0\.30\.0.*not verified"):
            release.discover_required_supersedes(
                "nwverse/persona", "0.31.0", v31_rewritten,
                releases=[("v0.30.0", v30)],
                cwd=self.repo.root,
            )

        # A shifted-context cherry-pick trailer whose fix was later rewritten away on main also fails closed.
        self.repo.checkout(base, new_branch="release/v0.30.1-pin")
        v30_1 = self.repo.commit(
            f"fix(netaddr): canonical metadata IPv4\n\n(cherry picked from commit {main_fix})",
            {"netaddr.go": "line1\nline2_pin\nnew_octets\nline4\nline5\n"},
        )
        self.repo.tag("v0.30.1", v30_1)
        self.repo.checkout("main")
        with self.assertRaisesRegex(release.ReleaseError, r"v0\.30\.1.*not verified"):
            release.discover_required_supersedes(
                "nwverse/persona", "0.31.0", v31_rewritten,
                releases=[("v0.30.1", v30_1)],
                cwd=self.repo.root,
            )

    def test_previous_manifest_supersedes_fails_closed_on_download_errors(self):
        # Confirmed absent latest.json asset returns [].
        absent = subprocess.CalledProcessError(
            1, ["gh"], output="", stderr="no assets match the pattern \"latest.json\"",
        )
        self.assertEqual(
            release.previous_manifest_supersedes(
                "nwverse/persona", "v0.31.0", runner=lambda *a, **kw: (_ for _ in ()).throw(absent),
            ),
            [],
        )
        # Transient/auth/rate-limit/server errors must fail closed instead of dropping inherited pins.
        for err_msg in (
            "HTTP 403: API rate limit exceeded",
            "HTTP 502: Bad Gateway",
            "authentication required",
            "connection reset by peer",
        ):
            exc = subprocess.CalledProcessError(1, ["gh"], output="", stderr=err_msg)
            with self.subTest(err_msg=err_msg), self.assertRaisesRegex(release.ReleaseError, "could not read latest.json"):
                release.previous_manifest_supersedes(
                    "nwverse/persona", "v0.31.0", runner=lambda *a, **kw: (_ for _ in ()).throw(exc),
                )


if __name__ == "__main__":
    unittest.main()
