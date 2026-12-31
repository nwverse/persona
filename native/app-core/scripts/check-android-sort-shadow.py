#!/usr/bin/env python3
"""Check that Android Release variants exclude debug/test projections and sync exports without a device."""
from __future__ import annotations

import argparse
import subprocess
from pathlib import Path

SHADOW_SYMBOLS = {
    "Java_persona_core_rustcore_NativeBridge_projectSort": "sort shadow",
    "Java_persona_core_rustcore_NativeBridge_projectNeedsYou": "Needs You replay",
    "Java_persona_core_rustcore_NativeBridge_projectState": "state replay",
    "Java_persona_core_rustcore_NativeBridge_projectEntries": "Assistant entries replay",
    "persona_core_project_entries": "Assistant entries C replay",
    "Java_persona_core_rustcore_NativeBridge_projectSessionSearch": "session search replay",
    "persona_core_project_session_search": "session search C replay",
    "Java_persona_core_rustcore_NativeBridge_projectInbox": "Inbox replay",
    "persona_core_project_inbox": "Inbox C replay",
    "Java_persona_core_rustcore_NativeBridge_projectAnswer": "answer shadow",
    "Java_persona_core_rustcore_NativeBridge_displayAnswer": "answer shadow",
    "Java_persona_core_rustcore_NativeBridge_sync": "sync shadow",
    "persona_core_sync": "sync C entry point",
}


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("root", type=Path, help="Directory holding <variant>/<abi>/libpersona_core.so")
    parser.add_argument("readelf", type=Path)
    args = parser.parse_args()
    found = False
    libraries = sorted(args.root.glob("*/libpersona_core.so"))
    for abi in ("arm64-v8a", "x86_64"):
        if not (args.root / abi / "libpersona_core.so").is_file():
            raise SystemExit(f"Release native guard missing library for {abi}")
    for library in libraries:
        output = subprocess.check_output([str(args.readelf), "--dyn-syms", str(library)], text=True)
        exported = sorted(symbol for symbol in SHADOW_SYMBOLS if symbol in output)
        print(f"{library}: DEBUG-only exports={exported or 'none'}")
        found |= bool(exported)
    if found:
        raise SystemExit("Release Android native libraries must not export debug/test projections or sync symbols")
    print("PASS: Release Android native libraries have no debug/test projection or sync exports")


if __name__ == "__main__":
    main()
