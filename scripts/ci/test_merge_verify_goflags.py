"""Focused tests for merge verification's Go parallelism and controlled-host guard."""
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/ci"))
import merge_verify as mv  # noqa: E402


class ControlledGoFlagsTests(unittest.TestCase):
    def test_bounds_and_preserves_parallelism(self):
        def p_values(flags):
            return mv._go_parallel_values(flags)

        self.assertEqual(p_values(mv._controlled_goflags({})), [2])
        self.assertEqual(p_values(mv._controlled_goflags({"GOFLAGS": "-p=1"})), [1])
        self.assertEqual(p_values(mv._controlled_goflags({}, "-p 3")), [2])
        self.assertEqual(p_values(mv._controlled_goflags({"GOFLAGS": "-p=16"})), [2])
        self.assertEqual(p_values(mv._controlled_goflags({mv.GOFLAGS_ENV: "-p=4"}, "-p=1")), [1])
        combined = mv._controlled_goflags({mv.GOFLAGS_ENV: "-p=8 -trimpath"}, "-p=16")
        self.assertEqual(p_values(combined), [2])
        self.assertIn("-trimpath", combined)

    def test_resolve_host_go_paths_reads_global_goflags(self):
        payload = json.dumps({"GOMODCACHE": "/mod", "GOPATH": "/go", "GOROOT": "/goroot", "GOFLAGS": "-p=1"})
        with mock.patch.object(mv.shutil, "which", return_value="/usr/bin/go"), \
                mock.patch.object(mv, "run_bounded", return_value=(0, payload, "")) as run:
            values = mv.resolve_host_go_paths({"PATH": "/usr/bin"})
        self.assertEqual(values["GOFLAGS"], "-p=1")
        self.assertIn("GOFLAGS", run.call_args.args[0])

    def test_controlled_ci_host_requires_a_gate_slot_or_explicit_override(self):
        self.assertIsNone(mv.controlled_ci_host_reason({}))
        self.assertEqual(mv.controlled_ci_host_reason({mv.CI_HOST_ENV: "1"}), mv.CI_HOST_ENV)
        self.assertIsNone(mv.controlled_ci_host_reason({mv.CI_HOST_ENV: "1", mv.CI_SLOT_ENV: "1"}))
        with tempfile.TemporaryDirectory(prefix="test-ci-marker-") as tmp:
            marker = Path(tmp) / "host-marker"
            marker.write_text("controlled\n", encoding="utf-8")
            env = {mv.CI_HOST_MARKER_ENV: str(marker)}
            self.assertEqual(mv.controlled_ci_host_reason(env), mv.CI_HOST_MARKER_ENV)
            with self.assertRaises(mv.VerifyError):
                mv.enforce_controlled_ci_host(env)
            env[mv.ALLOW_CI_HOST_ENV] = "1"
            mv.enforce_controlled_ci_host(env)


if __name__ == "__main__":
    unittest.main()
