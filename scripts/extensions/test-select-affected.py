#!/usr/bin/env python3
"""Tests for the shared-module reverse dependency selector."""

from __future__ import annotations

import contextlib
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent
ROOT = SCRIPT_DIR.parents[1]
sys.path.insert(0, str(SCRIPT_DIR))

import select_affected as selector  # noqa: E402


def clean_git_env():
    """Synthetic fixtures must not inherit repo-locator GIT_* variables.

    ``GIT_DIR``/``GIT_WORK_TREE``/``GIT_INDEX_FILE`` and friends can redirect a
    command even when invoked with ``git -C`` against a temporary fixture.
    """
    return {key: value for key, value in os.environ.items()
            if not key.startswith("GIT_")}


def write(path: Path, text: str):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")


def make_extension(root: Path, ext_id: str, go_mod: str | None = None,
                   go_files: dict | None = None):
    ext_dir = root / "extensions" / ext_id
    ext_dir.mkdir(parents=True, exist_ok=True)
    if go_mod is not None:
        write(ext_dir / "go.mod", go_mod)
    for rel, body in (go_files or {}).items():
        write(ext_dir / rel, body)
    return ext_dir


SDK_MOD = selector.SDK_GO_MODULE
PLUGIN_MOD = selector.PLUGINKIT_MODULE


def go_mod(require=None, replaces=None, module="example.com/ext"):
    lines = [f"module {module}", ""]
    if require:
        if len(require) == 1:
            lines.append(f"require {require[0]} v0.0.0")
        else:
            lines.append("require (")
            for item in require:
                lines.append(f"\t{item} v0.0.0")
            lines.append(")")
    if replaces:
        if len(replaces) == 1:
            key, target = replaces[0]
            lines.append(f"replace {key} => {target}")
        else:
            lines.append("replace (")
            for key, target in replaces:
                lines.append(f"\t{key} => {target}")
            lines.append(")")
    return "\n".join(lines) + "\n"


class GoModParsingTests(unittest.TestCase):
    def test_single_and_block_require_and_comments(self):
        text = """\
module example.com/demo

require github.com/nwverse/persona/sdk/go v0.0.0
require (
\tgithub.com/nwverse/persona-extensions/pluginkit v0.0.0
\tgithub.com/yuin/goldmark v1.0.0 // indirect
)
"""
        parsed = selector.parse_go_mod(text)
        self.assertEqual(parsed.module, "example.com/demo")
        self.assertEqual(
            parsed.requires,
            {SDK_MOD, PLUGIN_MOD, "github.com/yuin/goldmark"},
        )

    def test_replace_blocks_with_optional_versions_and_comments(self):
        text = f"""\
module example.com/demo

replace {SDK_MOD} v0.0.0 => ../../sdk/go // local
replace (
\t{PLUGIN_MOD} => ../../pluginkit
\tgithub.com/other/mod v1.2.3 => ../other
)
"""
        parsed = selector.parse_go_mod(text)
        self.assertEqual(parsed.replaces[SDK_MOD], "../../sdk/go")
        self.assertEqual(parsed.replaces[PLUGIN_MOD], "../../pluginkit")
        self.assertEqual(parsed.replaces["github.com/other/mod"], "../other")

    def test_exact_module_match_does_not_prefix_match(self):
        parsed = selector.parse_go_mod(
            f"module x\nrequire {SDK_MOD}-extra v1.0.0\n"
        )
        self.assertNotIn(SDK_MOD, parsed.requires)
        self.assertIn(SDK_MOD + "-extra", parsed.requires)


class SyntheticGraphTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        write(self.root / "sdk" / "go" / "go.mod", "module " + SDK_MOD + "\n")
        write(self.root / "pluginkit" / "go.mod", "module " + PLUGIN_MOD + "\n")
        write(self.root / "pluginkit" / "spaces" / "kernel" / "kernel.go",
              "package kernel\n")

    def tearDown(self):
        self.tmp.cleanup()

    def test_local_replace_edges_are_detected_without_require(self):
        make_extension(
            self.root, "a",
            go_mod=go_mod(
                replaces=[(SDK_MOD, "../../sdk/go"),
                          (PLUGIN_MOD, "../../pluginkit")]),
        )
        graph = selector.build_dependency_graph(self.root)
        self.assertEqual(graph.sdk_go, {"a"})
        self.assertEqual(graph.pluginkit, {"a"})

    def test_require_edges_are_detected(self):
        make_extension(
            self.root, "b",
            go_mod=go_mod(require=[SDK_MOD, PLUGIN_MOD]),
        )
        graph = selector.build_dependency_graph(self.root)
        self.assertEqual(graph.sdk_go, {"b"})
        self.assertEqual(graph.pluginkit, {"b"})

    def test_spaces_package_import_scan(self):
        make_extension(
            self.root, "spaceuser",
            go_mod=go_mod(require=[PLUGIN_MOD]),
            go_files={
                "x.go": (
                    'package x\nimport _ "'
                    + PLUGIN_MOD
                    + '/spaces/kernel"\n'
                ),
                "y.go": (
                    'package y\nimport "'
                    + PLUGIN_MOD
                    + '/spaces/store"\n'
                ),
            },
        )
        make_extension(
            self.root, "ordinary",
            go_mod=go_mod(require=[PLUGIN_MOD]),
            go_files={"z.go": f'package z\nimport "{PLUGIN_MOD}/group"\n'},
        )
        graph = selector.build_dependency_graph(self.root)
        self.assertEqual(graph.pluginkit_spaces, {"spaceuser"})

    def test_spaces_raw_string_import_scan(self):
        make_extension(
            self.root, "rawspace",
            go_mod=go_mod(require=[PLUGIN_MOD]),
            go_files={
                "x.go": (
                    'package x\nimport _ `'
                    + PLUGIN_MOD
                    + '/spaces/store`\n'
                ),
            },
        )
        graph = selector.build_dependency_graph(self.root)
        self.assertIn("rawspace", graph.pluginkit_spaces)
        payload = selector.plan(
            self.root, ["pluginkit/spaces/store/foo.go"], anchors=[]
        )
        self.assertEqual(payload["affected"], ["rawspace"])

    def test_plan_buckets_and_anchors(self):
        make_extension(
            self.root, "a",
            go_mod=go_mod(require=[SDK_MOD, PLUGIN_MOD]),
        )
        # Only the requested anchors that exist and have go.mod are kept.
        payload = selector.plan(
            self.root,
            ["pluginkit/http.go", "tools/x.go"],
            anchors=["a", "missing-anchor"],
        )
        self.assertTrue(payload["shared_changed"])
        self.assertTrue(payload["triggered"]["pluginkit"])
        self.assertTrue(payload["triggered"]["other_shared"])
        self.assertEqual(payload["affected"], ["a"])
        self.assertEqual(payload["anchors"], ["a"])
        self.assertEqual(payload["anchors_missing"], ["missing-anchor"])
        self.assertEqual(payload["groups"], [["a"]])

    def test_spaces_change_is_narrow(self):
        make_extension(self.root, "spaceuser",
                       go_mod=go_mod(require=[PLUGIN_MOD]),
                       go_files={"x.go": f'import _ "{PLUGIN_MOD}/spaces/kernel"'})
        make_extension(self.root, "ordinary",
                       go_mod=go_mod(require=[PLUGIN_MOD]))
        payload = selector.plan(
            self.root, ["pluginkit/spaces/store/store.go"], anchors=[]
        )
        self.assertEqual(payload["affected"], ["spaceuser"])
        self.assertNotIn("ordinary", payload["affected"])

    def test_extension_only_change_is_not_shared(self):
        make_extension(self.root, "a", go_mod=go_mod(require=[SDK_MOD]))
        payload = selector.plan(self.root, ["extensions/a/api.go"], anchors=[])
        self.assertFalse(payload["shared_changed"])
        self.assertEqual(payload["affected"], [])
        self.assertEqual(payload["changed_extensions"], ["a"])


class RealRepositoryGraphTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.graph = selector.build_dependency_graph(ROOT)

    def test_real_graph_matches_top_level_go_modules(self):
        # The marketplace grows over time, so derive the module set from the
        # filesystem instead of pinning absolute counts.
        expected_modules = {
            path.parent.name
            for path in (ROOT / "extensions").glob("*/go.mod")
        }
        self.assertEqual(set(self.graph.extensions), expected_modules)
        self.assertTrue(self.graph.sdk_go)
        self.assertTrue(self.graph.pluginkit)
        # The spaces package is imported by a small, stable set; pin its exact
        # members to keep the narrow package-level reverse graph precise.
        self.assertEqual(self.graph.pluginkit_spaces, {"household", "spaces"})

    def test_every_dependency_is_a_top_level_go_extension(self):
        for bucket in (self.graph.sdk_go, self.graph.pluginkit,
                       self.graph.pluginkit_spaces):
            self.assertTrue(bucket)
            self.assertTrue(bucket <= set(self.graph.extensions))

    def test_sdk_change_hits_all_sdk_dependents(self):
        payload = selector.plan(ROOT, ["sdk/go/ext/ext.go"])
        self.assertTrue(payload["shared_changed"])
        self.assertEqual(payload["affected"], sorted(self.graph.sdk_go))
        self.assertEqual(
            payload["graph"]["sdk_go"], len(self.graph.sdk_go)
        )

    def test_pluginkit_change_hits_pluginkit_dependents(self):
        payload = selector.plan(ROOT, ["pluginkit/http.go"])
        self.assertEqual(payload["affected"], sorted(self.graph.pluginkit))

    def test_spaces_change_hits_only_spaces_importers(self):
        payload = selector.plan(
            ROOT, ["pluginkit/spaces/kernel/foo.go"], anchors=[]
        )
        self.assertEqual(payload["affected"], ["household", "spaces"])

    def test_other_shared_paths_select_anchors(self):
        for path in (
            "tools/go.mod",
            "catalog/l10n.json",
            "scripts/extensions/select_affected.py",
            "sdk/ts/src/index.ts",
            "schema/extension/author.schema.json",
            ".github/workflows/extensions-ci.yml",
            ".github/workflows/extensions-publish.yml",
        ):
            with self.subTest(path=path):
                payload = selector.plan(ROOT, [path])
                self.assertTrue(payload["shared_changed"], path)
                self.assertEqual(
                    payload["affected"],
                    sorted(selector.DEFAULT_ANCHORS),
                    path,
                )

    def test_all_mode_selects_every_go_extension(self):
        payload = selector.plan(ROOT, [], all_extensions=True)
        self.assertTrue(payload["shared_changed"])
        self.assertEqual(payload["affected"], sorted(self.graph.extensions))

    def test_default_anchors_exist_with_go_mod(self):
        anchors, missing = selector.resolve_anchors(
            ROOT, selector.DEFAULT_ANCHORS
        )
        self.assertEqual(anchors, sorted(selector.DEFAULT_ANCHORS))
        self.assertEqual(missing, [])


class ShardingTests(unittest.TestCase):
    def test_shards_are_deterministic_complete_and_balanced(self):
        ids = [f"ext-{i:03d}" for i in range(119)]
        first = selector.shard_extensions(ids, 4)
        second = selector.shard_extensions(list(reversed(ids)), 4)
        self.assertEqual(first, second)
        self.assertEqual(len(first), 4)
        self.assertTrue(all(group for group in first))
        self.assertEqual(
            [ext for group in first for ext in group], sorted(ids)
        )
        sizes = [len(group) for group in first]
        self.assertLessEqual(max(sizes) - min(sizes), 1)

    def test_empty_input_produces_no_shards(self):
        self.assertEqual(selector.shard_extensions([], 4), [])

    def test_more_shards_than_extensions_filters_empty_groups(self):
        groups = selector.shard_extensions(["a", "b"], 6)
        self.assertEqual(groups, [["a"], ["b"]])

    def test_every_shard_count_is_deterministic(self):
        ids = [f"e{i}" for i in range(37)]
        for count in range(1, 9):
            groups = selector.shard_extensions(ids, count)
            self.assertEqual(
                [ext for group in groups for ext in group], sorted(ids)
            )
            self.assertLessEqual(len(groups), count)


class MissingAnchorToleranceTests(unittest.TestCase):
    def test_missing_and_non_go_anchors_are_filtered(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            make_extension(root, "present", go_mod="module x\n")
            # "renamed" directory exists but has no go.mod -> filtered out.
            (root / "extensions" / "renamed").mkdir(parents=True)
            anchors, missing = selector.resolve_anchors(
                root, ["present", "gone", "renamed"]
            )
            self.assertEqual(anchors, ["present"])
            self.assertEqual(missing, ["gone", "renamed"])
            payload = selector.plan(
                root, ["tools/x"], anchors=["present", "gone"]
            )
            self.assertEqual(payload["anchors"], ["present"])
            self.assertEqual(payload["anchors_missing"], ["gone"])
            self.assertEqual(payload["groups"], [["present"]])


class CliTests(unittest.TestCase):
    def test_main_prints_json_and_writes_github_output(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            write(root / "sdk" / "go" / "go.mod",
                  "module " + SDK_MOD + "\n")
            make_extension(
                root, "a",
                go_mod=go_mod(require=[SDK_MOD]),
            )
            out_file = root / "gh-output"
            stdout = io.StringIO()
            with contextlib.redirect_stdout(stdout):
                rc = selector.main([
                    "--root", str(root),
                    "sdk/go/ext.go",
                    "--github-output", str(out_file),
                ])
            self.assertEqual(rc, 0)
            payload = json.loads(stdout.getvalue())
            self.assertEqual(payload["affected"], ["a"])
            lines = dict(
                line.split("=", 1)
                for line in out_file.read_text().splitlines()
            )
            self.assertEqual(lines["has_groups"], "true")
            self.assertEqual(json.loads(lines["groups"]), [["a"]])
            self.assertEqual(json.loads(lines["anchors"]), [])

    def test_stdin_paths(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            make_extension(root, "a", go_mod=go_mod(require=[SDK_MOD]))
            old_stdin = sys.stdin
            sys.stdin = io.StringIO("sdk/go/a.go\nsdk/go/b.go\n")
            try:
                stdout = io.StringIO()
                with contextlib.redirect_stdout(stdout):
                    selector.main(["--root", str(root), "--stdin"])
            finally:
                sys.stdin = old_stdin
            payload = json.loads(stdout.getvalue())
            self.assertEqual(payload["triggered"]["sdk_go"], True)
            self.assertEqual(payload["affected"], ["a"])

    def test_git_diff_reader(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            env = clean_git_env()
            subprocess.run(["git", "init", "-q"], cwd=root, check=True, env=env)
            subprocess.run(
                ["git", "-c", "user.email=t@example.com",
                 "-c", "user.name=Test", "commit", "--allow-empty",
                 "-q", "-m", "base"],
                cwd=root, check=True, env=env,
            )
            base = subprocess.run(
                ["git", "rev-parse", "HEAD"], cwd=root, check=True,
                stdout=subprocess.PIPE, text=True, env=env,
            ).stdout.strip()
            write(root / "pluginkit" / "http.go", "package pluginkit\n")
            subprocess.run(["git", "add", "."], cwd=root, check=True, env=env)
            subprocess.run(
                ["git", "-c", "user.email=t@example.com",
                 "-c", "user.name=Test", "commit", "-q", "-m", "change"],
                cwd=root, check=True, env=env,
            )
            paths = selector.git_diff_paths(root, f"{base}...HEAD")
            self.assertIn("pluginkit/http.go", paths)

    def test_cross_bucket_rename_lists_both_source_and_destination(self):
        # Git rename detection would otherwise emit only the destination and
        # hide the source bucket's reverse dependents.
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            env = clean_git_env()
            subprocess.run(["git", "init", "-q"], cwd=root, check=True, env=env)
            subprocess.run(
                ["git", "-c", "user.email=t@example.com",
                 "-c", "user.name=Test", "commit", "--allow-empty",
                 "-q", "-m", "base"],
                cwd=root, check=True, env=env,
            )
            write(root / "pluginkit" / "spaces" / "kernel" / "k.go",
                  "package k\n")
            subprocess.run(["git", "add", "."], cwd=root, check=True, env=env)
            subprocess.run(
                ["git", "-c", "user.email=t@example.com",
                 "-c", "user.name=Test", "commit", "-q", "-m", "add"],
                cwd=root, check=True, env=env,
            )
            (root / "sdk" / "go").mkdir(parents=True, exist_ok=True)
            subprocess.run(
                ["git", "mv", "pluginkit/spaces/kernel/k.go", "sdk/go/k.go"],
                cwd=root, check=True, env=env,
            )
            subprocess.run(
                ["git", "-c", "user.email=t@example.com",
                 "-c", "user.name=Test", "commit", "-q", "-m", "move"],
                cwd=root, check=True, env=env,
            )
            paths = selector.git_diff_paths(root, "HEAD~1...HEAD")
            self.assertIn("pluginkit/spaces/kernel/k.go", paths)
            self.assertIn("sdk/go/k.go", paths)
            self.assertEqual(
                selector.classify_path("pluginkit/spaces/kernel/k.go"),
                selector.KIND_SPACES,
            )
            self.assertEqual(
                selector.classify_path("sdk/go/k.go"),
                selector.KIND_SDK_GO,
            )

    def test_bad_git_range_fails_closed(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            subprocess.run(
                ["git", "init", "-q"], cwd=root, check=True,
                env=clean_git_env(),
            )
            with self.assertRaises(SystemExit):
                selector.git_diff_paths(root, "deadbeef...HEAD")


if __name__ == "__main__":
    unittest.main()
