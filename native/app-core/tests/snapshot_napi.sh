#!/usr/bin/env bash
# Optional Linux pass through the generated ohos-rs callbacks and real Node-API strings.
# No OHOS device, SDK, production link flags or replacement projection functions.
set -euo pipefail
cd "$(dirname "$0")/.."
[[ $(uname -s) == Linux ]] || { printf 'Requires a Linux host\n' >&2; exit 2; }
headers=${NODE_INCLUDE_DIR:-$(node -p 'require("node:path").resolve(process.execPath, "../../include/node")')}
work=$(mktemp -d "${TMPDIR:-/tmp}/snapshot-napi.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT

# ohos-rs hands the loader a constructor-local descriptor and module name. Node's
# legacy registration API retains the pointer until the constructor has returned.
# Extend only those two lifetimes, leaving the callback and every NAPI call intact.
"${CC:-cc}" -std=c11 -Wall -Wextra -Werror -fPIC -I"$headers" -c -x c -o "$work/lifetime.o" - <<'C'
#include <node_api.h>
#include <stdlib.h>
#include <string.h>

void __real_napi_module_register(napi_module *);
void __wrap_napi_module_register(napi_module *source) {
    static napi_module saved;
    static char name[256];
    if (saved.nm_modname || !source || !source->nm_modname || !source->nm_register_func) abort();
    size_t length = strlen(source->nm_modname);
    if (length >= sizeof(name)) abort();
    saved = *source;
    saved.nm_modname = memcpy(name, source->nm_modname, length + 1);
    __real_napi_module_register(&saved);
}
C

cargo build --locked --offline -p persona-core-ohos --example host_replay
cargo rustc --locked --offline -p persona-core-ohos --features ohos --lib --target-dir "$work/target" -- \
  -C link-arg="$work/lifetime.o" -C link-arg=-Wl,--wrap=napi_module_register
cp "$work/target/debug/libpersona_core_ohos.so" "$work/snapshot.node"
PERSONA_CORE_HOST_REPLAY="${CARGO_TARGET_DIR:-$PWD/target}/debug/examples/host_replay" \
  PERSONA_SNAPSHOT_NAPI="$work/snapshot.node" node --test \
    ../../harmony/tests/core-host/alignment-highlights-push.test.mjs \
    ../../harmony/tests/core-host/lookup-background-presets.test.mjs \
    ../../harmony/tests/core-host/handoff.test.mjs \
    ../../harmony/tests/core-host/halfclose-handoff-plan.test.mjs \
    ../../harmony/tests/core-host/task-review.test.mjs
