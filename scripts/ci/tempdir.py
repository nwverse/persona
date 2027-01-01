"""Selection of the temporary directory CI processes should write to.

Self-hosted CI hosts can stall on ext4/overlayfs journal and writeback pressure
under concurrent ``io_psi`` load; the same test I/O measured 31.9 s on ``/tmp``
versus 5.6 s on ``/dev/shm`` (#51388; the host-level openat stalls are also
documented in #52631). When tmpfs has enough free space, CI temp roots go there
instead of the runner's disk; callers keep the ambient ``TMPDIR`` fallback when
tmpfs is unavailable or too small.
"""
from __future__ import annotations

import os
from pathlib import Path
import shutil

SHM_DIR = Path("/dev/shm")
MIN_SHM_FREE_BYTES = 1 * 1024 * 1024 * 1024


def preferred_temp_dir(min_free_bytes: int = MIN_SHM_FREE_BYTES) -> str | None:
    """Return the directory to create disposable temp roots in.

    ``/dev/shm`` is used when it is a writable directory with at least
    ``min_free_bytes`` free; otherwise the ambient ``TMPDIR`` (or the system
    default when unset) is returned. The directory itself is not created; callers
    create and clean up their own unique subdirectory.
    """
    if SHM_DIR.is_dir() and os.access(SHM_DIR, os.W_OK | os.X_OK):
        try:
            free_bytes = shutil.disk_usage(SHM_DIR).free
        except OSError:
            free_bytes = 0
        if free_bytes >= min_free_bytes:
            return str(SHM_DIR)
    return os.environ.get("TMPDIR") or None
