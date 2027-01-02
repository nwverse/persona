#!/usr/bin/env python3
"""Wiring tests for the shared_changed output consumed by Extensions CI.

The `select` job computes `shared_changed`, but before the shared-impact jobs existed
no other job consumed it, so changes confined to sdk/go or pluginkit skipped extension
validation. These tests parse the workflow and fail if that output becomes dead again
or if the required shared-module checks disappear.
"""

from __future__ import annotations

import re
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
WORKFLOW = ROOT / ".github" / "workflows" / "extensions-ci.yml"

SHARED_GATE = "needs.select.outputs.shared_changed == 'true'"


def workflow_text():
    return WORKFLOW.read_text(encoding="utf-8")


def job_block(text, name):
    """Return the body of a top-level (two-space indent) job."""
    start = re.search(r"^  " + re.escape(name) + r":\s*$", text, re.MULTILINE)
    if not start:
        raise AssertionError(f"missing job {name}")
    tail = text[start.end():]
    end = re.search(r"^  [a-z0-9-]+:\s*$", tail, re.MULTILINE)
    return tail[:end.start()] if end else tail


def all_jobs(text):
    return re.findall(r"^  ([a-z0-9-]+):\s*$", text, re.MULTILINE)


class SharedChangedOutputTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = workflow_text()

    def test_select_job_emits_shared_changed(self):
        select = job_block(self.text, "select")
        self.assertIn("shared_changed:", select)
        self.assertIn("steps.pick.outputs.shared_changed", select)
        self.assertIn("shared_changed={'true' if shared else 'false'}", select)

    def test_shared_changed_is_consumed_by_a_gated_job(self):
        consumers = []
        for name in all_jobs(self.text):
            if name == "select":
                continue
            block = job_block(self.text, name)
            if "needs.select.outputs.shared_changed" in block:
                consumers.append((name, block))
        self.assertTrue(
            consumers,
            "shared_changed is computed but no job consumes it",
        )
        for name, block in consumers:
            with self.subTest(job=name):
                self.assertIn(SHARED_GATE, block)


class SharedImpactJobTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = workflow_text()
        cls.select = job_block(cls.text, "select")
        cls.plan = job_block(cls.text, "shared-impact-plan")
        cls.tests = job_block(cls.text, "shared-impact-tests")
        cls.sdk_race = job_block(cls.text, "shared-sdk-race")
        cls.compile = job_block(cls.text, "shared-impact-compile")
        cls.anchors = job_block(cls.text, "shared-impact-anchors")

    def test_select_diff_disables_rename_detection(self):
        # A shared-path rename into extensions/ must still set shared_changed.
        # The API path reports only filename, so also carry previous_filename;
        # the bare-git fallback must disable rename detection.
        self.assertIn('"previous_filename"', self.select)
        self.assertIn('"--no-renames"', self.select)

    def test_plan_job_is_gated_and_emits_matrix_outputs(self):
        self.assertIn(SHARED_GATE, self.plan)
        for output in ("groups", "shards", "anchors", "has_groups"):
            expected = (
                f"{output}: ${{{{ steps.plan.outputs.{output} }}}}"
            )
            self.assertIn(expected, self.plan)
        self.assertIn("select_affected.py", self.plan)

    def test_selector_tests_run_in_an_ungated_job(self):
        # Graph/anchor invariants must run on extension-only PRs too; the tests
        # therefore live in a job without the shared_changed gate.
        self.assertNotIn("shared_changed", self.tests)
        self.assertIn("test-select-affected.py", self.tests)
        self.assertIn("test-shared-impact-ci.py", self.tests)

    def test_sdk_race_job_runs_race_tests(self):
        self.assertIn(SHARED_GATE, self.sdk_race)
        self.assertIn("go -C sdk/go test -race -count=1 ./...", self.sdk_race)

    def test_compile_job_shards_reverse_dependencies(self):
        self.assertIn(SHARED_GATE, self.compile)
        self.assertIn("needs: [select, shared-impact-plan]", self.compile)
        self.assertIn(
            "${{ fromJSON(needs.shared-impact-plan.outputs.shards) }}",
            self.compile,
        )
        self.assertIn("go -C \"$ext_dir\" vet ./...", self.compile)
        self.assertIn(
            'go -C "$ext_dir" test -c -o /dev/null ./...',
            self.compile,
        )

    def test_anchors_job_runs_race_tests_over_the_anchor_matrix(self):
        self.assertIn(SHARED_GATE, self.anchors)
        self.assertIn(
            "${{ fromJSON(needs.shared-impact-plan.outputs.anchors) }}",
            self.anchors,
        )
        self.assertIn("go -C \"$ext_dir\" test -race -count=1", self.anchors)

    def test_every_shared_impact_job_actually_needs_the_selector_plan(self):
        self.assertIn("needs: [select, shared-impact-plan]", self.compile)
        self.assertIn("needs: [select, shared-impact-plan]", self.anchors)


class GuardsJobRegressionTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.guards = job_block(workflow_text(), "guards")

    def test_guards_job_keeps_policy_and_pkg_suites(self):
        for test in (
            "test-ci-policy.py",
            "test-ci-pkg.py",
            "test-publication-regressions.py",
            "test-publish-oci.py",
        ):
            self.assertIn(f"python3 -I scripts/extensions/{test}", self.guards)

    def test_guards_job_keeps_pluginkit_and_tools_tests(self):
        self.assertIn("go -C tools test -race -count=1 ./...", self.guards)
        self.assertIn("go -C pluginkit test -race -count=1 ./...", self.guards)


class WorkflowSyntaxTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = workflow_text()

    def test_required_trigger_paths_remain(self):
        for path in (
            "extensions/**",
            "pluginkit/**",
            "sdk/go/**",
            "scripts/extensions/**",
            ".github/workflows/extensions-ci.yml",
        ):
            self.assertIn(f"- '{path}'", self.text)

    @unittest.skipUnless(
        __import__("importlib.util").util.find_spec("yaml") is not None,
        "PyYAML not installed; regex assertions already cover the contract",
    )
    def test_yaml_parses_and_jobs_are_structurally_valid(self):
        import yaml

        document = yaml.safe_load(self.text)
        jobs = document["jobs"]
        for name in (
            "select",
            "guards",
            "test-extension",
            "shared-impact-plan",
            "shared-impact-tests",
            "shared-sdk-race",
            "shared-impact-compile",
            "shared-impact-anchors",
        ):
            self.assertIn(name, jobs)
        # Every job must declare a runs-on; matrices are valid mappings.
        for name, spec in jobs.items():
            self.assertIn("runs-on", spec, name)


if __name__ == "__main__":
    unittest.main()
