#!/usr/bin/env bash
# Host only. No timing thresholds, changes to the normal test run or extra dependency resolution.
set -euo pipefail
cd "$(dirname "$0")/.."
# Build each side of a paired run once. Cargo's JSON names the exact test executables, even
# when several crates have a test called hotpaths or an old binary remains in the target dir.
case "$#:${1-}" in
    0:) set -- -- hotpaths --ignored --nocapture --test-threads=1 ;;
    1:--no-run) set -- --no-run --message-format=json ;;
    *) printf 'Usage: %s [--no-run]\n' "$0" >&2; exit 2 ;;
esac
cargo test --locked --offline --release -p persona-core -p persona-core-runtime -p persona-core-ffi -p persona-core-ohos \
    --lib --test hotpaths "$@"
