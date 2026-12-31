#!/usr/bin/env python3
"""Check that Android Release variants exclude debug/test projections without a device."""
from __future__ import annotations

import argparse
import subprocess
from pathlib import Path

# Storage uses dispatch/drain, not its own JNI entry point. Pin the entire reviewed surface so a new
# observer or a device instrumentation method cannot enter the app under a different name.
RELEASE_JNI = {"Java_persona_core_rustcore_NativeBridge_" + name for name in (
    "create", "dispatch", "sync", "drain", "drainLaunch", "flush", "destroy", "projectTurns",
    "projectStreamChunks", "projectStreamRepair", "projectPlainOpenFence", "projectTaskIndex", "projectViewedImages",
)}

SHADOW_SYMBOLS = {
    "Java_persona_core_rustcore_NativeBridge_projectSort": "sort shadow",
    "Java_persona_core_rustcore_NativeBridge_projectNeedsYou": "Needs You replay",
    "Java_persona_core_rustcore_NativeBridge_projectState": "state replay",
    "Java_persona_core_rustcore_NativeBridge_projectEntries": "Assistant entries replay",
    "persona_core_project_entries": "Assistant entries C replay",
    "Java_persona_core_rustcore_NativeBridge_projectAnswer": "answer shadow",
    "Java_persona_core_rustcore_NativeBridge_displayAnswer": "answer shadow",
}


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("root", type=Path, help="Directory holding <variant>/<abi>/libpersona_core.so")
    parser.add_argument("readelf", type=Path)
    args = parser.parse_args()
    found = False
    libraries = sorted(args.root.glob("*/libpersona_core.so"))
    if {library.parent.name for library in libraries} != {"arm64-v8a", "x86_64"}:
        raise SystemExit("Release native guard requires exactly arm64-v8a and x86_64")
    for library in libraries:
        output = subprocess.check_output([str(args.readelf), "--dyn-syms", "--wide", str(library)], text=True)
        exported = sorted(symbol for symbol in SHADOW_SYMBOLS if symbol in output)
        jni = {word for word in output.split() if word.startswith("Java_")}
        if jni != RELEASE_JNI:
            raise SystemExit(f"{library}: unexpected JNI={sorted(jni - RELEASE_JNI)}, missing={sorted(RELEASE_JNI - jni)}")
        print(f"{library}: reviewed JNI={len(jni)}, DEBUG-only exports={exported or 'none'}")
        found |= bool(exported)
    if found:
        raise SystemExit("Release Android native libraries must not export debug/test projections")
    print("PASS: Release Android native libraries have no debug/test projection exports")


if __name__ == "__main__":
    main()
