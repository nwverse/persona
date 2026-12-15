"""Tests for scripts/ci/merge_verify.py: build/test verification of a PR merged onto the latest base."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/ci"))
import merge_verify as mv  # noqa: E402
sys.path.insert(0, str(ROOT / "scripts/test"))
import fake_exe  # noqa: E402


class SelectionRuleTests(unittest.TestCase):
    """Reverse-importer selection and capping rules."""

    def test_test_only_edit_does_not_pull_in_reverse_importers(self):
        dir_to_import = {"./pkg/a": "example.com/m/pkg/a", "./pkg/b": "example.com/m/pkg/b"}
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        reverse = {"example.com/m/pkg/a": {"example.com/m/pkg/b"}}
        selected, notes = mv.select_packages_to_test(
            {"./pkg/a"}, set(), set(), dir_to_import, import_to_rel, reverse, frozenset(), 15, 25
        )
        self.assertEqual(selected, ["./pkg/a"])
        self.assertEqual(notes, [])

    def test_api_edit_adds_direct_importers_and_skips_heavy_packages(self):
        dir_to_import = {
            "./internal/a": "example.com/s/internal/a",
            "./internal/b": "example.com/s/internal/b",
            "./internal/assistant": "example.com/s/internal/assistant",
        }
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        reverse = {
            "example.com/s/internal/a": {
                "example.com/s/internal/b",
                "example.com/s/internal/assistant",
            }
        }
        selected, notes = mv.select_packages_to_test(
            {"./internal/a"},
            {"./internal/a"},
            set(),
            dir_to_import,
            import_to_rel,
            reverse,
            mv.DEFAULT_HEAVY_PACKAGES,
            15,
            25,
        )
        self.assertEqual(selected, ["./internal/a", "./internal/b"])
        self.assertTrue(any("heavy reverse importer ./internal/assistant" in n for n in notes), notes)

    def test_direct_change_to_heavy_package_is_still_tested(self):
        dir_to_import = {"./internal/assistant": "example.com/s/internal/assistant"}
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        selected, _ = mv.select_packages_to_test(
            {"./internal/assistant"},
            {"./internal/assistant"},
            set(),
            dir_to_import,
            import_to_rel,
            {},
            mv.DEFAULT_HEAVY_PACKAGES,
            15,
            25,
        )
        self.assertEqual(selected, ["./internal/assistant"])

    def test_fan_out_cap_skips_reverse_importers_when_too_wide(self):
        dir_to_import = {"./internal/core": "example.com/s/internal/core"}
        reverse_set = set()
        for idx in range(20):
            rel = f"./internal/u{idx}"
            imp = f"example.com/s/internal/u{idx}"
            dir_to_import[rel] = imp
            reverse_set.add(imp)
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        selected, notes = mv.select_packages_to_test(
            {"./internal/core"},
            {"./internal/core"},
            set(),
            dir_to_import,
            import_to_rel,
            {"example.com/s/internal/core": reverse_set},
            frozenset(),
            max_per_pkg=15,
            max_total=25,
        )
        self.assertEqual(selected, ["./internal/core"])
        self.assertTrue(any("skipped 20 reverse importers" in n for n in notes), notes)

    def test_total_reverse_importer_cap_bounds_added_packages(self):
        dir_to_import = {"./a": "m/a", "./b": "m/b"}
        reverse = {"m/a": set(), "m/b": set()}
        for idx in range(4):
            dir_to_import[f"./ca{idx}"] = f"m/ca{idx}"
            reverse["m/a"].add(f"m/ca{idx}")
            dir_to_import[f"./cb{idx}"] = f"m/cb{idx}"
            reverse["m/b"].add(f"m/cb{idx}")
        import_to_rel = {v: k for k, v in dir_to_import.items()}
        selected, notes = mv.select_packages_to_test(
            {"./a", "./b"}, {"./a", "./b"}, set(), dir_to_import, import_to_rel, reverse,
            frozenset(), max_per_pkg=10, max_total=5
        )
        # 2 direct + 5 reverse importers
        self.assertEqual(len(selected), 7)
        self.assertTrue(any("total reverse-importer cap" in n for n in notes), notes)


class MergeVerifyRepoTests(unittest.TestCase):
    """End-to-end tests of scripts/ci/merge_verify.py on temporary Git repositories."""

    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="test-merge-verify-")
        self.addCleanup(temp.cleanup)
        self.root_tmp = Path(temp.name)
        self.repo = self.root_tmp / "repo"
        self.work_tmp = self.root_tmp / "work-tmp"
        self.bin_dir = self.root_tmp / "bin"
        for d in (self.repo, self.work_tmp, self.bin_dir):
            d.mkdir()
        self.env = {k: v for k, v in os.environ.items()
                    if not k.startswith(("GIT_", "PERSONA_MERGE_")) and k not in ("GOCACHE", "GOTMPDIR")}
        self.env.update({
            "TMPDIR": str(self.work_tmp),
            "TMP": str(self.work_tmp),
            "TEMP": str(self.work_tmp),
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_AUTHOR_NAME": "Test User",
            "GIT_AUTHOR_EMAIL": "test@example.com",
            "GIT_COMMITTER_NAME": "Test User",
            "GIT_COMMITTER_EMAIL": "test@example.com",
        })
        self.git("init", "-q", "-b", "main")
        self.git("config", "commit.gpgSign", "false")
        self.write_files({
            "server/go.mod": "module example.com/demo/server\n\ngo 1.22\n",
            "server/pkg/api/api.go": "package api\n\nfunc Value() int { return 1 }\n",
            "server/pkg/api/api_test.go": (
                "package api\n\nimport \"testing\"\n\n"
                "func TestValue(t *testing.T) {\n\tif Value() != 1 {\n\t\tt.Fatalf(\"got %d\", Value())\n\t}\n}\n"
            ),
            "server/pkg/consumer/consumer.go": (
                "package consumer\n\nimport \"example.com/demo/server/pkg/api\"\n\n"
                "func Double() int { return api.Value() * 2 }\n"
            ),
            "server/pkg/consumer/consumer_test.go": (
                "package consumer\n\nimport \"testing\"\n\n"
                "func TestDouble(t *testing.T) {\n\tif Double() != 2 {\n\t\tt.Fatalf(\"got %d\", Double())\n\t}\n}\n"
            ),
        })
        self.base = self.commit("Initial Go module")

    def git(self, *args):
        result = subprocess.run(["git", "-C", str(self.repo), *args], env=self.env,
                                capture_output=True, encoding="utf-8", errors="replace", timeout=30)
        if result.returncode != 0:
            self.fail(f"git {' '.join(args)} failed:\n{result.stdout}\n{result.stderr}")
        return result.stdout.strip()

    def write_files(self, files):
        for rel, content in files.items():
            path = self.repo / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content, encoding="utf-8", newline="\n")

    def commit(self, message):
        self.git("add", "-A")
        self.git("commit", "-q", "-m", message)
        return self.git("rev-parse", "HEAD")

    def run_verify(self, base, head, extra_env=None):
        env = dict(self.env)
        if extra_env:
            env.update(extra_env)
        return subprocess.run(
            [sys.executable, "-B", str(ROOT / "scripts/ci/merge_verify.py"),
             "--root", str(self.repo), "--base", base, "--head", head],
            cwd=str(self.repo),
            env=env,
            capture_output=True,
            encoding="utf-8",
            errors="replace",
            timeout=90,
        )

    def assert_cleaned_up(self):
        worktrees = [ln for ln in self.git("worktree", "list", "--porcelain").splitlines() if ln.startswith("worktree ")]
        self.assertEqual(len(worktrees), 1, f"leaked worktree: {worktrees}")
        leftovers = list(self.work_tmp.glob("merge-verify-*"))
        self.assertEqual(leftovers, [], f"leaked temp/cache dirs: {leftovers}")

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_clean_merge_passes_and_cleans_up_private_gocache(self):
        self.git("checkout", "-q", "-b", "pr", self.base)
        self.write_files({
            "server/pkg/consumer/extra.go": "package consumer\n\nfunc Triple() int { return Double() + 1 }\n",
        })
        head = self.commit("Add Triple")
        result = self.run_verify(self.base, head)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("go build ./... in server passed", result.stdout)
        self.assertIn("go test (1 pkg(s)) in server passed", result.stdout)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_preserves_configured_gocache(self):
        configured = self.root_tmp / "shared-gocache"
        configured.mkdir()
        marker = configured / "keep.txt"
        marker.write_text("keep\n", encoding="utf-8")
        self.git("checkout", "-q", "-b", "pr-cache", self.base)
        self.write_files({
            "server/pkg/consumer/extra.go": "package consumer\n\nfunc Quad() int { return Double() * 2 }\n",
        })
        head = self.commit("Add Quad")
        result = self.run_verify(self.base, head, extra_env={"GOCACHE": str(configured)})
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertTrue(marker.is_file(), "pre-configured GOCACHE must not be deleted")
        self.assertGreater(len(list(configured.iterdir())), 1, "go should populate configured GOCACHE")
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_concurrent_interface_compile_break_is_refused_and_cleaned_up(self):
        # PR branch compiles fine against self.base (Value() takes 0 args).
        self.git("checkout", "-q", "-b", "pr-caller", self.base)
        self.write_files({
            "server/pkg/other/other.go": (
                "package other\n\nimport \"example.com/demo/server/pkg/api\"\n\n"
                "func Read() int { return api.Value() }\n"
            ),
        })
        head = self.commit("Add caller of api.Value()")
        # Meanwhile main changes api.Value's signature and updates existing consumer.
        self.git("checkout", "-q", "main")
        self.write_files({
            "server/pkg/api/api.go": "package api\n\nfunc Value(scale int) int { return scale }\n",
            "server/pkg/api/api_test.go": (
                "package api\n\nimport \"testing\"\n\n"
                "func TestValue(t *testing.T) { if Value(1) != 1 { t.Fatal() } }\n"
            ),
            "server/pkg/consumer/consumer.go": (
                "package consumer\n\nimport \"example.com/demo/server/pkg/api\"\n\n"
                "func Double() int { return api.Value(1) * 2 }\n"
            ),
        })
        new_main = self.commit("Change api.Value signature on main")
        result = self.run_verify(new_main, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("go build ./... failed in server", result.stderr)
        self.assertIn("example.com/demo/server/pkg/other", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_failing_reverse_importer_test_is_refused_and_cleaned_up(self):
        # PR changes api.Value() to return 2 and updates api_test.go, breaking consumer's TestDouble.
        self.git("checkout", "-q", "-b", "pr-break-importer", self.base)
        self.write_files({
            "server/pkg/api/api.go": "package api\n\nfunc Value() int { return 2 }\n",
            "server/pkg/api/api_test.go": (
                "package api\n\nimport \"testing\"\n\n"
                "func TestValue(t *testing.T) { if Value() != 2 { t.Fatal() } }\n"
            ),
        })
        head = self.commit("Change api.Value return value")
        result = self.run_verify(self.base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("go test failed in server", result.stderr)
        self.assertIn("example.com/demo/server/pkg/consumer", result.stderr)
        self.assertIn("TestDouble", result.stderr)
        self.assert_cleaned_up()

    @unittest.skipUnless(shutil.which("go"), "requires go on PATH")
    def test_cross_module_replace_breaks_server_and_is_refused(self):
        self.git("checkout", "-q", "main")
        self.write_files({
            "sdk/go/go.mod": "module example.com/demo/sdk/go\n\ngo 1.22\n",
            "sdk/go/ext/ext.go": "package ext\n\nfunc Version() int { return 1 }\n",
            "server/go.mod": (
                "module example.com/demo/server\n\ngo 1.22\n\n"
                "require example.com/demo/sdk/go v0.0.0\n\n"
                "replace example.com/demo/sdk/go => ../sdk/go\n"
            ),
            "server/pkg/usesdk/usesdk.go": (
                "package usesdk\n\nimport \"example.com/demo/sdk/go/ext\"\n\n"
                "func Check() int { return ext.Version() }\n"
            ),
        })
        base = self.commit("Wire sdk/go into server")
        self.git("checkout", "-q", "-b", "pr-sdk-break", base)
        self.write_files({
            "sdk/go/ext/ext.go": "package ext\n\nfunc Version(prefix string) string { return prefix }\n",
        })
        head = self.commit("Break sdk/go/ext.Version signature")
        result = self.run_verify(base, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("go build ./... failed in server", result.stderr)
        self.assertIn("example.com/demo/server/pkg/usesdk", result.stderr)
        self.assert_cleaned_up()

    def test_timeout_refuses_merge_and_cleans_up_worktree_and_cache(self):
        fake_go = fake_exe.write(
            self.bin_dir / "go",
            fake_exe.PYTHON + "import time\ntime.sleep(30)\n",
        )
        self.addCleanup(lambda: fake_go.unlink(missing_ok=True))
        self.git("checkout", "-q", "-b", "pr-slow", self.base)
        self.write_files({"server/pkg/api/extra.go": "package api\n\nfunc Extra() int { return 1 }\n"})
        head = self.commit("Add Extra")
        result = self.run_verify(
            self.base,
            head,
            extra_env={
                "PATH": str(self.bin_dir) + os.pathsep + self.env["PATH"],
                "PERSONA_MERGE_VERIFY_BUILD_TIMEOUT": "1",
            },
        )
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertIn("timed out", result.stderr)
        self.assertIn("PERSONA_MERGE_SKIP_VERIFY=1", result.stderr)
        self.assert_cleaned_up()

    def test_web_typecheck_and_build_failures_are_refused_and_clean_passes(self):
        self.git("checkout", "-q", "main")
        self.write_files({
            "web/package.json": json.dumps({
                "name": "demo-web",
                "scripts": {"typecheck": "tsc", "build": "vite build"},
            }) + "\n",
            "web/src/app.ts": "export const ok = true;\n",
        })
        base = self.commit("Add web package")
        npm_log = self.root_tmp / "npm.log"
        fake_npm = fake_exe.write(
            self.bin_dir / "npm",
            fake_exe.PYTHON + (
                "import os, sys\n"
                "args = sys.argv[1:]\n"
                "with open(os.environ['FAKE_NPM_LOG'], 'a', encoding='utf-8') as f:\n"
                "    f.write(' '.join(args) + '\\n')\n"
                "mode = os.environ.get('FAKE_NPM_MODE', 'ok')\n"
                "if args == ['run', 'typecheck'] and mode == 'typecheck-fail':\n"
                "    print('src/app.ts(1,14): error TS2322: Type string is not assignable to type boolean.')\n"
                "    raise SystemExit(1)\n"
                "if args == ['run', 'build'] and mode == 'build-fail':\n"
                "    print('vite build failed: budget exceeded')\n"
                "    raise SystemExit(1)\n"
            ),
        )
        fake_node = fake_exe.write(self.bin_dir / "node", fake_exe.PYTHON + "raise SystemExit(0)\n")
        self.addCleanup(lambda: fake_npm.unlink(missing_ok=True))
        self.addCleanup(lambda: fake_node.unlink(missing_ok=True))

        self.git("checkout", "-q", "-b", "pr-web", base)
        self.write_files({"web/src/app.ts": "export const ok = false;\n"})
        head = self.commit("Update web app")
        base_extra = {
            "PATH": str(self.bin_dir) + os.pathsep + self.env["PATH"],
            "FAKE_NPM_LOG": str(npm_log),
        }

        res_tc = self.run_verify(base, head, extra_env={**base_extra, "FAKE_NPM_MODE": "typecheck-fail"})
        self.assertEqual(res_tc.returncode, 1, res_tc.stdout + res_tc.stderr)
        self.assertIn("web typecheck failed (files: src/app.ts)", res_tc.stderr)
        self.assert_cleaned_up()

        res_bld = self.run_verify(base, head, extra_env={**base_extra, "FAKE_NPM_MODE": "build-fail"})
        self.assertEqual(res_bld.returncode, 1, res_bld.stdout + res_bld.stderr)
        self.assertIn("web build (npm run build) failed", res_bld.stderr)
        self.assert_cleaned_up()

        npm_log.unlink(missing_ok=True)
        res_ok = self.run_verify(base, head, extra_env={**base_extra, "FAKE_NPM_MODE": "ok"})
        self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)
        self.assertEqual(npm_log.read_text(encoding="utf-8").splitlines(), ["run typecheck", "run build"])
        self.assert_cleaned_up()

    def test_merge_conflict_is_refused_and_cleaned_up(self):
        self.git("checkout", "-q", "-b", "pr-conflict", self.base)
        self.write_files({"server/pkg/api/api.go": "package api\n\nfunc Value() int { return 10 }\n"})
        head = self.commit("PR edits Value")
        self.git("checkout", "-q", "main")
        self.write_files({"server/pkg/api/api.go": "package api\n\nfunc Value() int { return 20 }\n"})
        new_main = self.commit("Main edits Value differently")
        result = self.run_verify(new_main, head)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("does not merge cleanly", result.stderr)
        self.assert_cleaned_up()


if __name__ == "__main__":
    unittest.main()
