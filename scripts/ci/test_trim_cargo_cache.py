#!/usr/bin/env python3
"""Unit tests for scripts/ci/trim-cargo-cache.py."""

from __future__ import annotations

import importlib.util
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts/ci/trim-cargo-cache.py"

SPEC = importlib.util.spec_from_file_location("trim_cargo_cache", SCRIPT)
assert SPEC is not None and SPEC.loader is not None
MOD = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MOD)


def _write_bytes(path: Path, size: int = 16) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(b"x" * size)


class TrimCargoCacheTests(unittest.TestCase):
    def _make_sample_workspace(self, root: Path) -> Path:
        ws = root / "ws"
        (ws / "crates/persona-core/tests").mkdir(parents=True)
        (ws / "crates/persona-core-ffi/src").mkdir(parents=True)
        (ws / "crates/persona-core-ohos/examples").mkdir(parents=True)
        (ws / "crates/persona-core-typegen/src").mkdir(parents=True)
        (ws / "Cargo.toml").write_text(
            '[workspace]\nmembers = ["crates/*"]\n',
            encoding="utf-8",
        )
        (ws / "crates/persona-core/Cargo.toml").write_text(
            '[package]\nname = "persona-core"\nversion = "0.1.0"\n',
            encoding="utf-8",
        )
        (ws / "crates/persona-core/tests/sync_driver.rs").write_text("fn main() {}\n", encoding="utf-8")
        (ws / "crates/persona-core-ffi/Cargo.toml").write_text(
            '[package]\nname = "persona-core-ffi"\nversion = "0.1.0"\n\n[lib]\nname = "persona_core"\n',
            encoding="utf-8",
        )
        (ws / "crates/persona-core-ohos/Cargo.toml").write_text(
            '[package]\nname = "persona-core-ohos"\nversion = "0.1.0"\n',
            encoding="utf-8",
        )
        (ws / "crates/persona-core-ohos/examples/host_replay.rs").write_text("fn main() {}\n", encoding="utf-8")
        (ws / "crates/persona-core-typegen/Cargo.toml").write_text(
            '[package]\nname = "persona-core-typegen"\nversion = "0.1.0"\n',
            encoding="utf-8",
        )
        return ws

    def test_manifest_discovery_finds_packages_libs_tests_and_examples(self):
        with tempfile.TemporaryDirectory(prefix="persona-trim-cargo-") as tmp:
            ws = self._make_sample_workspace(Path(tmp))
            names = MOD.discover_workspace_names(ws, use_cargo=False)
            for expected in (
                "persona-core",
                "persona_core",
                "persona-core-ffi",
                "persona_core_ffi",
                "persona-core-ohos",
                "persona_core_ohos",
                "persona-core-typegen",
                "persona_core_typegen",
                "sync_driver",
                "host_replay",
            ):
                self.assertIn(expected, names)

    def test_trim_removes_workspace_and_incremental_while_preserving_third_party_deps(self):
        with tempfile.TemporaryDirectory(prefix="persona-trim-cargo-") as tmp:
            root = Path(tmp)
            ws = self._make_sample_workspace(root)
            target = root / "target"

            # Scratch directories at target root
            _write_bytes(target / "c-abi-smoke/c_abi_smoke", 100)
            _write_bytes(target / "no-ohos-sdk/stub", 10)
            _write_bytes(target / "tmp/scratch", 10)
            _write_bytes(target / "doc/index.html", 10)

            # Host debug profile
            dbg = target / "debug"
            _write_bytes(dbg / "incremental/persona_core-1/s-001/dep-graph.bin", 500)
            _write_bytes(dbg / "examples/host_replay", 400)
            _write_bytes(dbg / "libpersona_core.so", 300)
            _write_bytes(dbg / "persona-core-typegen", 250)
            # Workspace artifacts in deps/ (current + stale previous-run hashes)
            _write_bytes(dbg / "deps/libpersona_core-0123456789abcdef.rlib", 1000)
            _write_bytes(dbg / "deps/libpersona_core-fedcba9876543210.rmeta", 800)
            _write_bytes(dbg / "deps/libpersona_core.a", 1200)
            _write_bytes(dbg / "deps/sync_driver-0123456789abcdef", 2000)
            _write_bytes(dbg / "deps/sync_driver-0123456789abcdef.d", 50)
            _write_bytes(dbg / "deps/sync_driver-aaaaaaaaaaaaaaaa", 2000)
            _write_bytes(dbg / "deps/persona_core_typegen-0123456789abcdef", 900)
            # Third-party artifacts in deps/ (must be preserved)
            _write_bytes(dbg / "deps/libserde-0123456789abcdef.rlib", 600)
            _write_bytes(dbg / "deps/libserde_derive-0123456789abcdef.so", 700)
            _write_bytes(dbg / "deps/libcomrak-0123456789abcdef.rmeta", 500)
            # .fingerprint/ and build/
            _write_bytes(dbg / ".fingerprint/persona-core-0123456789abcdef/lib-persona_core", 60)
            _write_bytes(dbg / ".fingerprint/persona-core-ohos-0123456789abcdef/build-script-build", 60)
            _write_bytes(dbg / ".fingerprint/serde-0123456789abcdef/lib-serde", 60)
            _write_bytes(dbg / "build/persona-core-ohos-0123456789abcdef/output", 60)
            _write_bytes(dbg / "build/serde-0123456789abcdef/output", 60)

            # Cross-target profile (e.g. aarch64-unknown-linux-ohos/debug)
            ohos_dbg = target / "aarch64-unknown-linux-ohos/debug"
            _write_bytes(ohos_dbg / "incremental/ohos-1/data.bin", 300)
            _write_bytes(ohos_dbg / "deps/libpersona_core_ohos-0123456789abcdef.rmeta", 400)
            _write_bytes(ohos_dbg / "deps/libnapi_ohos-0123456789abcdef.rmeta", 350)
            _write_bytes(ohos_dbg / ".fingerprint/persona-core-ohos-0123456789abcdef/lib", 40)
            _write_bytes(ohos_dbg / ".fingerprint/napi-ohos-0123456789abcdef/lib", 40)

            stats = MOD.trim_target_dir(target, ws, use_cargo=False)
            self.assertEqual(stats["profiles"], 2)
            self.assertGreater(stats["removed_items"], 0)
            self.assertLess(stats["after_bytes"], stats["before_bytes"])

            # Scratch and incremental dirs removed
            for gone in (
                target / "c-abi-smoke",
                target / "no-ohos-sdk",
                target / "tmp",
                target / "doc",
                dbg / "incremental",
                dbg / "examples",
                dbg / "libpersona_core.so",
                dbg / "persona-core-typegen",
                dbg / "deps/libpersona_core-0123456789abcdef.rlib",
                dbg / "deps/libpersona_core-fedcba9876543210.rmeta",
                dbg / "deps/libpersona_core.a",
                dbg / "deps/sync_driver-0123456789abcdef",
                dbg / "deps/sync_driver-aaaaaaaaaaaaaaaa",
                dbg / "deps/persona_core_typegen-0123456789abcdef",
                dbg / ".fingerprint/persona-core-0123456789abcdef",
                dbg / "build/persona-core-ohos-0123456789abcdef",
                ohos_dbg / "incremental",
                ohos_dbg / "deps/libpersona_core_ohos-0123456789abcdef.rmeta",
                ohos_dbg / ".fingerprint/persona-core-ohos-0123456789abcdef",
            ):
                self.assertFalse(gone.exists(), f"expected {gone} to be removed")

            # Third-party artifacts preserved
            for kept in (
                dbg / "deps/libserde-0123456789abcdef.rlib",
                dbg / "deps/libserde_derive-0123456789abcdef.so",
                dbg / "deps/libcomrak-0123456789abcdef.rmeta",
                dbg / ".fingerprint/serde-0123456789abcdef/lib-serde",
                dbg / "build/serde-0123456789abcdef/output",
                ohos_dbg / "deps/libnapi_ohos-0123456789abcdef.rmeta",
                ohos_dbg / ".fingerprint/napi-ohos-0123456789abcdef/lib",
            ):
                self.assertTrue(kept.is_file(), f"expected {kept} to be preserved")

            # Idempotent across repeated trims (simulating repeated rebuild + trim cycles)
            first_after = stats["after_bytes"]
            _write_bytes(dbg / "deps/sync_driver-bbbbbbbbbbbbbbbb", 2000)
            _write_bytes(dbg / "deps/libpersona_core-1111111111111111.rlib", 1500)
            stats2 = MOD.trim_target_dir(target, ws, use_cargo=False)
            self.assertEqual(stats2["after_bytes"], first_after)

    def test_missing_target_dir_is_a_clean_noop(self):
        with tempfile.TemporaryDirectory(prefix="persona-trim-cargo-") as tmp:
            root = Path(tmp)
            ws = self._make_sample_workspace(root)
            proc = subprocess.run(
                [sys.executable, "-I", str(SCRIPT), "--workspace", str(ws),
                 "--target-dir", str(root / "does-not-exist"), "--no-cargo-metadata"],
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("0.0 MiB -> 0.0 MiB", proc.stdout)

    def test_real_app_core_workspace_discovery(self):
        ws = ROOT / "native/app-core"
        names = MOD.discover_workspace_names(ws, use_cargo=True)
        for expected in (
            "persona-core",
            "persona_core",
            "persona-core-runtime",
            "persona-core-ffi",
            "persona-core-ohos",
            "persona-core-typegen",
            "sync_driver",
            "host_replay",
        ):
            self.assertIn(expected, names)
        self.assertNotIn("serde", names)
        self.assertNotIn("comrak", names)


if __name__ == "__main__":
    unittest.main()
