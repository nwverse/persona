#!/usr/bin/env python3
"""The Persona Screen release script builds what the machine can and never blocks a release."""
import os
import re
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "native" / "persona-screen" / "release.sh"
BASH = shutil.which("bash") or "/bin/bash"
TARGET = "x86_64-pc-windows-gnu"
LINKER = "x86_64-w64-mingw32-gcc"
# The outside commands the script runs. A test PATH carries these and nothing else, so no real cargo,
# rustc or mingw linker on the machine can leak into a test.
TOOLS = ("mkdir", "cp", "chmod", "rm", "dirname", "id")
# A stub cargo that "builds" the exe into CARGO_TARGET_DIR and records the RUSTFLAGS, the target
# directory and the fact that it ran at all when asked.
BUILD_OK = f"""mkdir -p "$CARGO_TARGET_DIR/{TARGET}/release"
echo stub > "$CARGO_TARGET_DIR/{TARGET}/release/persona-screen.exe"
[ -z "$PS_TEST_RECORD" ] || echo "$RUSTFLAGS" > "$PS_TEST_RECORD"
[ -z "$PS_TEST_TARGET_RECORD" ] || echo "$CARGO_TARGET_DIR" > "$PS_TEST_TARGET_RECORD"
[ -z "$PS_TEST_CALLED" ] || echo "$CARGO_TARGET_DIR" > "$PS_TEST_CALLED"
exit 0"""


class PersonaScreenReleaseScript(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name)
        self.out = self.tmp / "out"
        self.home = self.tmp / "home"

    def write_stub(self, path, body):
        path.write_text("#!/bin/sh\n" + body + "\n")
        path.chmod(0o755)

    def make_sysroot(self, installed, complete=True):
        """<tmp>/sysroot. installed=False has no target directory at all; complete=False leaves the target
        directory without its lib/, as an interrupted `rustup target add` does."""
        sysroot = self.tmp / "sysroot"
        if installed:
            (sysroot / "lib" / "rustlib" / TARGET / ("lib" if complete else "")).mkdir(parents=True)
        else:
            sysroot.mkdir()
        return sysroot

    def make_bin(self, *, cargo=None, sysroot=None, linker=False):
        """<tmp>/bin: the core tools plus a stub cargo, a stub rustc that prints sysroot, and maybe the linker."""
        bindir = self.tmp / "bin"
        bindir.mkdir()
        for name in TOOLS:
            real = shutil.which(name)
            self.assertIsNotNone(real, name)
            os.symlink(real, bindir / name)
        if cargo is not None:
            self.write_stub(bindir / "cargo", cargo)
        if sysroot is not None:
            self.write_stub(bindir / "rustc", f'case "$*" in *"--print sysroot"*) echo "{sysroot}" ;; esac\nexit 0')
        if linker:
            self.write_stub(bindir / LINKER, "exit 0")
        return bindir

    def replace_tool(self, bindir, name, body):
        """Swap one of the symlinked core tools for a stub (unlink first: writing through the symlink would
        overwrite the real tool)."""
        (bindir / name).unlink()
        self.write_stub(bindir / name, body)

    def script_env(self, *, path=None, home=None, env=None, unset=()):
        """The environment the script runs with. `unset` names are removed last, after the HOME/TMPDIR defaults
        and `env`, so they really are absent."""
        run_env = dict(os.environ)
        for name in ("CARGO_TARGET_DIR", "RUSTFLAGS"):
            run_env.pop(name, None)
        run_env["TMPDIR"] = str(self.tmp)
        run_env["HOME"] = str(self.home if home is None else home)
        if path is not None:
            run_env["PATH"] = str(path)
        run_env.update(env or {})
        for name in unset:
            run_env.pop(name, None)
        return run_env

    def run_script(self, *platforms, path=None, home=None, env=None, unset=(), script=SCRIPT, out=None):
        return subprocess.run(
            [BASH, str(script), str(self.out if out is None else out), *platforms],
            capture_output=True, text=True,
            env=self.script_env(path=path, home=home, env=env, unset=unset),
        )

    def assert_summary(self, r, expected):
        """The summary is the last non-empty line of stdout, and the only SCREEN-RELEASE line."""
        out = r.stdout + r.stderr
        lines = [line for line in r.stdout.splitlines() if line.strip()]
        self.assertTrue(lines, out)
        summary = f"SCREEN-RELEASE: {expected}"
        self.assertEqual(lines[-1], summary, out)
        self.assertEqual([line for line in lines if line.startswith("SCREEN-RELEASE:")], [summary], out)

    def assert_refused(self, r, path):
        """A refused target directory is a failed build: exit 1, an error naming the path and why, no artifact."""
        out = r.stdout + r.stderr
        self.assertEqual(r.returncode, 1, out)
        self.assertIn(str(path), out)
        self.assertIn("would carry this computer's paths", out)
        self.assert_summary(r, "0 built, 0 skipped, 1 failed")
        self.assertFalse((self.out / "persona-screen-windows-amd64.exe").exists())

    def assert_failed(self, r, expected, path=None, out=None):
        """A refusal is a failed build: exit 1, an error that states the reason (and names the path), the failed
        summary, and nothing left in the output directory."""
        text = r.stdout + r.stderr
        self.assertEqual(r.returncode, 1, text)
        self.assertIn(expected, text)
        if path is not None:
            self.assertIn(str(path), text)
        self.assert_summary(r, "0 built, 0 skipped, 1 failed")
        target = self.out if out is None else out
        self.assertEqual(sorted(p.name for p in target.iterdir()), [], text)

    def default_target_dir(self):
        """Where the script builds when CARGO_TARGET_DIR is unset: <TMPDIR>/persona-screen-target-<uid>."""
        return self.tmp / f"persona-screen-target-{os.getuid()}"

    def copy_script_to_tmp_crate(self):
        """A copy of the script in <tmp>/checkout/native/persona-screen, so the checkout, $HOME and $TMPDIR are
        separate directories and a build writes only under the temp dir."""
        crate = self.tmp / "checkout" / "native" / "persona-screen"
        crate.mkdir(parents=True)
        script = crate / "release.sh"
        shutil.copy2(SCRIPT, script)
        return crate, script

    def test_missing_toolchain_is_a_note_not_a_failure(self):
        r = self.run_script("windows/amd64", path=self.make_bin())
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("note:", r.stdout + r.stderr)
        self.assert_summary(r, "0 built, 1 skipped")

    def test_summary_is_the_last_line(self):
        r = self.run_script("windows/amd64", "plan9/amd64", path=self.make_bin())
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("note:", r.stdout)
        self.assert_summary(r, "0 built, 2 skipped")

    def test_default_platform_is_windows_amd64(self):
        r = self.run_script(path=self.make_bin())
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("note: persona-screen windows/amd64:", r.stdout)
        self.assert_summary(r, "0 built, 1 skipped")

    def test_unknown_platform_is_skipped(self):
        r = self.run_script("plan9/amd64", path=self.make_bin())
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assert_summary(r, "0 built, 1 skipped")

    def test_two_unknown_platforms_are_both_skipped(self):
        r = self.run_script("plan9/amd64", "linux/arm64", path=self.make_bin())
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assert_summary(r, "0 built, 2 skipped")

    def test_unset_home_is_not_fatal(self):
        bindir = self.make_bin()
        # HOME must really be absent from the script's environment, or this test proves nothing.
        self.assertNotIn("HOME", self.script_env(path=bindir, unset=("HOME",)))
        r = self.run_script("windows/amd64", path=bindir, unset=("HOME",))
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("note:", r.stdout + r.stderr)
        self.assert_summary(r, "0 built, 1 skipped")

    def test_cargo_without_rustc_is_a_note_and_a_skip(self):
        bindir = self.make_bin(cargo="exit 0")
        self.assertFalse((bindir / "rustc").exists())
        r = self.run_script("windows/amd64", path=bindir)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("note: persona-screen windows/amd64: no Rust compiler here", r.stdout)
        self.assert_summary(r, "0 built, 1 skipped")

    def test_missing_linker_is_a_note_and_a_skip(self):
        bindir = self.make_bin(cargo="exit 0", sysroot=self.make_sysroot(True))
        r = self.run_script("windows/amd64", path=bindir)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn(f"note: persona-screen windows/amd64: needs the mingw-w64 linker {LINKER}", r.stdout)
        self.assert_summary(r, "0 built, 1 skipped")

    def test_missing_target_is_a_note_and_a_skip_without_rustup(self):
        bindir = self.make_bin(cargo="exit 0", sysroot=self.make_sysroot(False), linker=True)
        r = self.run_script("windows/amd64", path=bindir)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn(f"note: persona-screen windows/amd64: the Rust target {TARGET} isn't installed", r.stdout)
        self.assertIn("rustup target add", r.stdout)
        self.assert_summary(r, "0 built, 1 skipped")

    def test_target_directory_without_lib_is_a_note_and_a_skip(self):
        """The target counts as installed only with its lib/: an interrupted `rustup target add` must skip, not
        fail in the build."""
        bindir = self.make_bin(cargo="exit 0", sysroot=self.make_sysroot(True, complete=False), linker=True)
        r = self.run_script("windows/amd64", path=bindir)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn(f"note: persona-screen windows/amd64: the Rust target {TARGET} isn't installed", r.stdout)
        self.assert_summary(r, "0 built, 1 skipped")

    def test_missing_toolchain_skips_even_when_the_target_dir_would_be_refused(self):
        """The toolchain checks come before the privacy refusal: no toolchain plus a CARGO_TARGET_DIR inside
        the checkout is a skip, never a failure."""
        crate, script = self.copy_script_to_tmp_crate()
        r = self.run_script(
            "windows/amd64", path=self.make_bin(), script=script,
            env={"CARGO_TARGET_DIR": str(crate / "target")},
        )
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("note:", r.stdout)
        self.assertNotIn("FAILED", r.stdout + r.stderr)
        self.assert_summary(r, "0 built, 1 skipped")

    def test_missing_toolchain_skips_even_when_tmpdir_is_inside_the_checkout(self):
        """Same for the default target directory, which follows TMPDIR."""
        crate, script = self.copy_script_to_tmp_crate()
        r = self.run_script(
            "windows/amd64", path=self.make_bin(), script=script, env={"TMPDIR": str(crate)},
        )
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("note:", r.stdout)
        self.assertNotIn("FAILED", r.stdout + r.stderr)
        self.assert_summary(r, "0 built, 1 skipped")

    def test_failed_build_exits_1_and_is_counted(self):
        bindir = self.make_bin(cargo="exit 1", sysroot=self.make_sysroot(True), linker=True)
        r = self.run_script("windows/amd64", path=bindir)
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assertIn("FAILED", r.stdout)
        self.assert_summary(r, "0 built, 0 skipped, 1 failed")

    def test_copy_failure_is_reported_and_not_counted_as_built(self):
        """A cp that dies half way leaves a truncated binary behind; it must be removed, so the output directory
        ends up empty."""
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        self.replace_tool(bindir, "cp", 'printf trunc > "$2"\nexit 1')
        r = self.run_script("windows/amd64", path=bindir)
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assertIn("FAILED", r.stdout)
        self.assertNotIn("persona-screen windows/amd64: built", r.stdout)
        self.assert_summary(r, "0 built, 0 skipped, 1 failed")
        self.assertEqual(sorted(p.name for p in self.out.iterdir()), [], r.stdout + r.stderr)

    def test_chmod_failure_is_not_reported_as_built(self):
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        self.replace_tool(bindir, "chmod", "exit 1")
        r = self.run_script("windows/amd64", path=bindir)
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assertIn("FAILED", r.stdout)
        self.assertNotIn("persona-screen windows/amd64: built", r.stdout)
        self.assert_summary(r, "0 built, 0 skipped, 1 failed")
        self.assertEqual(sorted(p.name for p in self.out.iterdir()), [], r.stdout + r.stderr)

    @unittest.skipIf(os.geteuid() == 0, "root can enter a directory without search permission")
    def test_unresolvable_output_directory_is_reported_and_exits_1(self):
        """The cd into the output directory is checked: a directory this user cannot enter is reported, not
        swallowed."""
        blocked = self.tmp / "blocked-out"
        blocked.mkdir()
        blocked.chmod(0o000)
        self.addCleanup(blocked.chmod, 0o700)
        r = self.run_script("windows/amd64", path=self.make_bin(), out=blocked)
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assertIn("FAILED (cannot resolve output directory", r.stdout)
        # A run that ends before the builds start prints no summary line; the caller must read that as a failure.
        self.assertNotIn("SCREEN-RELEASE:", r.stdout + r.stderr)

    def test_relative_target_dir_is_used_for_both_the_build_and_the_copy(self):
        """A relative CARGO_TARGET_DIR is read against the crate directory, as cargo does, not the caller's cwd."""
        crate, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        record = self.tmp / "target-dir-relative"
        r = self.run_script(
            "windows/amd64", path=bindir, script=script,
            env={"CARGO_TARGET_DIR": "../../../outside-target", "PS_TEST_TARGET_RECORD": str(record)},
        )
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assert_summary(r, "1 built, 0 skipped")
        # <tmp>/checkout/native/persona-screen/../../../outside-target is <tmp>/outside-target.
        expected = (crate / ".." / ".." / ".." / "outside-target").resolve()
        self.assertEqual(expected, (self.tmp / "outside-target").resolve())
        self.assertEqual(record.read_text().strip(), str(expected))
        self.assertTrue((expected / TARGET / "release" / "persona-screen.exe").is_file())
        self.assertTrue((self.out / "persona-screen-windows-amd64.exe").is_file())

    def test_unset_target_dir_is_neutral_outside_checkout_and_home(self):
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        record = self.tmp / "target-dir-default"
        r = self.run_script(
            "windows/amd64", path=bindir, script=script, env={"PS_TEST_TARGET_RECORD": str(record)},
        )
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assert_summary(r, "1 built, 0 skipped")
        target_dir = record.read_text().strip()
        self.assertTrue(os.path.isabs(target_dir), target_dir)
        self.assertEqual(target_dir, str(self.default_target_dir().resolve()))
        for private in ((self.tmp / "checkout").resolve(), self.home.resolve()):
            self.assertFalse(
                target_dir == str(private) or target_dir.startswith(str(private) + "/"),
                f"{target_dir} is inside {private}",
            )

    def test_target_dir_inside_checkout_is_refused(self):
        crate, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        inside = crate / "target"
        r = self.run_script(
            "windows/amd64", path=bindir, script=script, env={"CARGO_TARGET_DIR": str(inside)},
        )
        self.assert_refused(r, inside.resolve())

    def test_relative_target_dir_inside_checkout_is_refused(self):
        crate, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        r = self.run_script(
            "windows/amd64", path=bindir, script=script, env={"CARGO_TARGET_DIR": "rel-target"},
        )
        self.assert_refused(r, (crate / "rel-target").resolve())

    def test_target_dir_inside_home_is_refused(self):
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        inside = self.home / "ps-target"
        r = self.run_script(
            "windows/amd64", path=bindir, script=script, env={"CARGO_TARGET_DIR": str(inside)},
        )
        self.assert_refused(r, inside.resolve())

    def test_symlink_that_resolves_into_the_checkout_is_refused(self):
        crate, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        hidden = crate / "hidden-target"
        hidden.mkdir()
        link = self.tmp / "looks-neutral"
        link.symlink_to(hidden)
        r = self.run_script("windows/amd64", path=bindir, script=script, env={"CARGO_TARGET_DIR": str(link)})
        self.assert_refused(r, hidden.resolve())

    def test_missing_target_dir_tail_with_dotdot_cannot_hide_inside_the_checkout(self):
        """physical() normalizes a missing tail: <crate>/missing/../target resolves to <crate>/target, inside the
        checkout, and is refused. Without the normalization the ".." tail reads as a different string."""
        crate, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        inside = crate / "target"
        self.assertFalse((crate / "missing").exists())
        r = self.run_script(
            "windows/amd64", path=bindir, script=script,
            env={"CARGO_TARGET_DIR": str(crate / "missing" / ".." / "target")},
        )
        self.assert_refused(r, inside.resolve())

    def test_missing_target_dir_tail_with_dotdot_resolves_outside_the_checkout(self):
        """The other direction: <crate>/missing/../../../../outside-target is <tmp>/outside-target, outside the
        checkout and $HOME, so it builds, and cargo is given the normalized path."""
        crate, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        record = self.tmp / "target-dir-dotdot"
        self.assertFalse((crate / "missing").exists())
        r = self.run_script(
            "windows/amd64", path=bindir, script=script,
            env={
                "CARGO_TARGET_DIR": str(crate / "missing" / ".." / ".." / ".." / ".." / "outside-target"),
                "PS_TEST_TARGET_RECORD": str(record),
            },
        )
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assert_summary(r, "1 built, 0 skipped")
        expected = (self.tmp / "outside-target").resolve()
        self.assertEqual(record.read_text().strip(), str(expected))
        self.assertTrue((self.out / "persona-screen-windows-amd64.exe").is_file())

    def test_home_remap_is_first_and_absent_when_home_is_empty(self):
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        repo = (self.tmp / "checkout").resolve()

        record = self.tmp / "rustflags-with-home"
        r = self.run_script("windows/amd64", path=bindir, env={"PS_TEST_RECORD": str(record)}, script=script)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        flags = record.read_text()
        home_remap = f"--remap-path-prefix={self.home}=~"
        self.assertIn(home_remap, flags)
        self.assertLess(flags.index(home_remap), flags.index(f"--remap-path-prefix={repo}=."))

        record = self.tmp / "rustflags-empty-home"
        r = self.run_script("windows/amd64", path=bindir, home="", env={"PS_TEST_RECORD": str(record)}, script=script)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        flags = record.read_text()
        self.assertNotIn("=~", flags)
        self.assertNotIn("--remap-path-prefix==", flags)
        self.assertIn(f"--remap-path-prefix={repo}=.", flags)

    def test_default_target_dir_is_namespaced_by_uid(self):
        """The default target directory carries the current uid, so in a shared /tmp it is not a fixed name another
        user can occupy first."""
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        record = self.tmp / "target-dir-uid"
        r = self.run_script(
            "windows/amd64", path=bindir, script=script, env={"PS_TEST_TARGET_RECORD": str(record)},
        )
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assert_summary(r, "1 built, 0 skipped")
        expected = self.default_target_dir().resolve()
        self.assertEqual(record.read_text().strip(), str(expected))
        self.assertTrue(expected.name.endswith(f"-{os.getuid()}"), expected)
        self.assertTrue((expected / TARGET / "release" / "persona-screen.exe").is_file())

    def test_planted_symlink_at_the_default_target_dir_is_refused(self):
        """Another user can plant a symlink under the default name in a shared temp directory. It must be refused,
        not followed: it would redirect the build and the binary copied out of it."""
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        elsewhere = self.tmp / "elsewhere"
        elsewhere.mkdir()
        planted = self.default_target_dir()
        planted.symlink_to(elsewhere)
        called = self.tmp / "cargo-was-called"
        r = self.run_script(
            "windows/amd64", path=bindir, script=script, env={"PS_TEST_CALLED": str(called)},
        )
        self.assert_failed(r, "is a symlink", planted)
        self.assertFalse(called.exists())
        self.assertEqual(list(elsewhere.iterdir()), [])

    def test_file_at_the_default_target_dir_is_refused(self):
        """A regular file under the default name is refused with a clear error instead of failing inside cargo."""
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        planted = self.default_target_dir()
        planted.write_text("not a directory")
        called = self.tmp / "cargo-was-called"
        r = self.run_script(
            "windows/amd64", path=bindir, script=script, env={"PS_TEST_CALLED": str(called)},
        )
        self.assert_failed(r, "is not a directory", planted)
        self.assertFalse(called.exists())

    def test_default_target_dir_created_by_this_user_is_accepted(self):
        """The ownership check must not break the normal case: a directory this user created is built into."""
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        target = self.default_target_dir()
        target.mkdir()
        r = self.run_script("windows/amd64", path=bindir, script=script)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assert_summary(r, "1 built, 0 skipped")
        self.assertTrue((target / TARGET / "release" / "persona-screen.exe").is_file())
        self.assertTrue((self.out / "persona-screen-windows-amd64.exe").is_file())

    def test_caller_target_dir_that_is_a_symlink_is_refused(self):
        """The same rule covers CARGO_TARGET_DIR: an entry that already exists there must be a real directory this
        user owns, not a symlink to one."""
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        real = self.tmp / "real-target"
        real.mkdir()
        link = self.tmp / "link-target"
        link.symlink_to(real)
        called = self.tmp / "cargo-was-called"
        r = self.run_script(
            "windows/amd64", path=bindir, script=script,
            env={"CARGO_TARGET_DIR": str(link), "PS_TEST_CALLED": str(called)},
        )
        self.assert_failed(r, "is a symlink", link)
        self.assertFalse(called.exists())
        self.assertEqual(list(real.iterdir()), [])

    @unittest.skipIf(os.geteuid() == 0, "root owns /")
    def test_caller_target_dir_owned_by_another_user_is_refused(self):
        """A directory owned by someone else is refused. / is such a directory for every non-root user, and a
        refused build writes nothing, so it is safe to name here; the stub cargo only records that it ran."""
        if os.stat("/").st_uid == os.geteuid():
            self.skipTest("no directory owned by another user to test with")
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(
            cargo='[ -z "$PS_TEST_CALLED" ] || echo ran > "$PS_TEST_CALLED"\nexit 1',
            sysroot=self.make_sysroot(True), linker=True,
        )
        called = self.tmp / "cargo-was-called"
        r = self.run_script(
            "windows/amd64", path=bindir, script=script,
            env={"CARGO_TARGET_DIR": "/", "PS_TEST_CALLED": str(called)},
        )
        self.assert_failed(r, "unsafe target directory: / is not owned by the current user")
        self.assertFalse(called.exists())

    def test_unset_home_builds_with_the_full_toolchain(self):
        """The HOME guards sit on the build path, so a run without HOME has to reach the build, not stop at the
        toolchain checks."""
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        record = self.tmp / "rustflags-no-home"
        self.assertNotIn("HOME", self.script_env(path=bindir, unset=("HOME",)))
        r = self.run_script(
            "windows/amd64", path=bindir, script=script, unset=("HOME",),
            env={"PS_TEST_RECORD": str(record)},
        )
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("persona-screen windows/amd64: built", r.stdout)
        self.assert_summary(r, "1 built, 0 skipped")
        self.assertTrue((self.out / "persona-screen-windows-amd64.exe").is_file())
        flags = record.read_text()
        self.assertNotIn("=~", flags)
        self.assertNotIn("--remap-path-prefix==", flags)
        self.assertIn(f"--remap-path-prefix={(self.tmp / 'checkout').resolve()}=.", flags)

    def test_missing_linker_skips_even_when_the_target_dir_would_be_refused(self):
        """The linker check is one of the toolchain checks, so it too comes before the privacy refusal: a missing
        mingw linker plus a CARGO_TARGET_DIR inside the checkout is a note and a skip, never a failure."""
        crate, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo="exit 0", sysroot=self.make_sysroot(True))
        self.assertFalse((bindir / LINKER).exists())
        r = self.run_script(
            "windows/amd64", path=bindir, script=script,
            env={"CARGO_TARGET_DIR": str(crate / "target")},
        )
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn(f"note: persona-screen windows/amd64: needs the mingw-w64 linker {LINKER}", r.stdout)
        self.assertNotIn("FAILED", r.stdout + r.stderr)
        self.assertNotIn("would carry this computer's paths", r.stdout + r.stderr)
        self.assert_summary(r, "0 built, 1 skipped")

    def test_target_dir_inside_out_dir_is_refused(self):
        """Everything in <out dir> is scanned and published as the release, so the build tree must not land there."""
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        inside = self.out / "target"
        called = self.tmp / "cargo-was-called"
        r = self.run_script(
            "windows/amd64", path=bindir, script=script,
            env={"CARGO_TARGET_DIR": str(inside), "PS_TEST_CALLED": str(called)},
        )
        self.assert_failed(r, "the build tree would land in the release output", inside.resolve())
        self.assertFalse(called.exists())

    def test_target_dir_equal_to_out_dir_is_refused(self):
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        r = self.run_script(
            "windows/amd64", path=bindir, script=script, env={"CARGO_TARGET_DIR": str(self.out)},
        )
        self.assert_failed(r, "the build tree would land in the release output", self.out.resolve())

    def test_default_target_dir_inside_out_dir_is_refused(self):
        """TMPDIR may point at <out dir>; the default target directory follows TMPDIR and must then be refused."""
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        out = self.tmp / "out-is-tmp"
        r = self.run_script(
            "windows/amd64", path=bindir, script=script, out=out, env={"TMPDIR": str(out)},
        )
        self.assert_failed(r, "the build tree would land in the release output", out.resolve(), out=out)

    def test_build_log_is_not_written_inside_the_out_dir(self):
        """With TMPDIR resolving inside <out dir> the build log must fall back elsewhere. A failing build keeps its
        log, so this is where the path matters."""
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo="exit 1", sysroot=self.make_sysroot(True), linker=True)
        out = self.tmp / "out-is-tmp"
        target = self.tmp / "explicit-target"
        r = self.run_script(
            "windows/amd64", path=bindir, script=script, out=out,
            env={"TMPDIR": str(out), "CARGO_TARGET_DIR": str(target)},
        )
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assert_summary(r, "0 built, 0 skipped, 1 failed")
        match = re.search(r"FAILED \(see (.+)\)", r.stdout)
        self.assertIsNotNone(match, r.stdout + r.stderr)
        log = Path(match.group(1))
        out_resolved = out.resolve()
        self.assertFalse(
            str(log) == str(out_resolved) or str(log).startswith(str(out_resolved) + "/"),
            f"{log} is inside {out_resolved}",
        )
        self.assertTrue(log.is_file())
        self.assertEqual(sorted(p.name for p in out.iterdir()), [], r.stdout + r.stderr)

    def test_successful_build_with_tmpdir_inside_out_dir_leaves_only_the_artifact(self):
        """The log fallback also works when the build succeeds and the build directory does not exist yet: the
        output directory ends up with the artifact and nothing else."""
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        out = self.tmp / "out-is-tmp"
        target = self.tmp / "explicit-target"
        self.assertFalse(target.exists())
        r = self.run_script(
            "windows/amd64", path=bindir, script=script, out=out,
            env={"TMPDIR": str(out), "CARGO_TARGET_DIR": str(target)},
        )
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assert_summary(r, "1 built, 0 skipped")
        self.assertEqual(sorted(p.name for p in out.iterdir()), ["persona-screen-windows-amd64.exe"])

    def test_symlinked_home_is_remapped_in_physical_form_too(self):
        """The refusal compares against the physical home, so the remap has to cover the physical home as well as
        $HOME as written."""
        _, script = self.copy_script_to_tmp_crate()
        bindir = self.make_bin(cargo=BUILD_OK, sysroot=self.make_sysroot(True), linker=True)
        real_home = self.tmp / "real-home"
        real_home.mkdir()
        self.home.symlink_to(real_home)
        record = self.tmp / "rustflags-symlinked-home"
        r = self.run_script("windows/amd64", path=bindir, script=script, env={"PS_TEST_RECORD": str(record)})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        flags = record.read_text()
        raw_remap = f"--remap-path-prefix={self.home}=~"
        physical_remap = f"--remap-path-prefix={real_home.resolve()}=~"
        self.assertIn(raw_remap, flags)
        self.assertIn(physical_remap, flags)
        self.assertLess(flags.index(raw_remap), flags.index(physical_remap))
        self.assertLess(
            flags.index(physical_remap),
            flags.index(f"--remap-path-prefix={(self.tmp / 'checkout').resolve()}=."),
        )


if __name__ == "__main__":
    unittest.main()
