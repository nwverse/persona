#!/usr/bin/env python3
"""Check that Android Release variants exclude debug/test projections without a device."""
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
    if not libraries:
        raise SystemExit(f"Release native guard found no libraries under {args.root}")
    for library in libraries:
        output = subprocess.check_output([str(args.readelf), "--dyn-syms", str(library)], text=True)
        exported = sorted(symbol for symbol in SHADOW_SYMBOLS if symbol in output)
        print(f"{library}: DEBUG-only exports={exported or 'none'}")
        found |= bool(exported)
    if found:
        raise SystemExit("Release Android native libraries must not export debug/test projections")
    print("PASS: Release Android native libraries have no debug/test projection exports")


if __name__ == "__main__":
    main()
