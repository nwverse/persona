"""preferred_temp_dir picks writable tmpfs when it has room and otherwise follows TMPDIR."""
import importlib.util
import os
from collections import namedtuple
from pathlib import Path
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
_spec = importlib.util.spec_from_file_location("ci_tempdir_under_test", ROOT / "scripts/ci/tempdir.py")
tempdir = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(tempdir)

Usage = namedtuple("Usage", ("total", "used", "free"))


class PreferredTempDirTests(unittest.TestCase):
    def test_uses_tmpfs_when_writable_and_large_enough(self):
        with tempfile.TemporaryDirectory() as shm:
            with mock.patch.object(tempdir, "SHM_DIR", Path(shm)), \
                    mock.patch.object(os, "access", return_value=True), \
                    mock.patch.object(tempdir.shutil, "disk_usage",
                                      return_value=Usage(10**12, 0, 2 * 10**9)):
                self.assertEqual(tempdir.preferred_temp_dir(), shm)

    def test_falls_back_to_tmpdir_when_tmpfs_is_small(self):
        with tempfile.TemporaryDirectory() as shm, tempfile.TemporaryDirectory() as disk:
            with mock.patch.object(tempdir, "SHM_DIR", Path(shm)), \
                    mock.patch.object(os, "access", return_value=True), \
                    mock.patch.object(tempdir.shutil, "disk_usage",
                                      return_value=Usage(10**12, 10**12 - 100, 100)), \
                    mock.patch.dict(os.environ, {"TMPDIR": disk}):
                self.assertEqual(tempdir.preferred_temp_dir(), disk)

    def test_falls_back_to_tmpdir_when_tmpfs_is_missing_or_not_writable(self):
        with tempfile.TemporaryDirectory() as disk:
            missing = Path(disk) / "no-shm"
            with mock.patch.object(tempdir, "SHM_DIR", missing), \
                    mock.patch.dict(os.environ, {"TMPDIR": disk}):
                self.assertEqual(tempdir.preferred_temp_dir(), disk)
            with mock.patch.object(tempdir, "SHM_DIR", Path(disk)), \
                    mock.patch.object(os, "access", return_value=False), \
                    mock.patch.dict(os.environ, {"TMPDIR": disk}):
                self.assertEqual(tempdir.preferred_temp_dir(), disk)

    def test_without_tmpfs_or_tmpdir_returns_none_for_system_default(self):
        with tempfile.TemporaryDirectory() as shm, \
                mock.patch.object(tempdir, "SHM_DIR", Path(shm)), \
                mock.patch.object(os, "access", return_value=False), \
                mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop("TMPDIR", None)
            self.assertIsNone(tempdir.preferred_temp_dir())


if __name__ == "__main__":
    unittest.main()
