#!/usr/bin/env bash
# Build the committed tree without the native implementation. Keep all channel,
# identity, storage and receipt tests. Only the copy below loses files.
set -euo pipefail
: "${PERSONA_TEST_DATABASE_URL:?Lark removal tests require a disposable PostgreSQL database}"
repo="$(cd "$(dirname "$0")/../.." && pwd -P)"
copy="$(mktemp -d)"
trap 'rm -rf -- "$copy"' EXIT
git -C "$repo" archive HEAD | tar -xf - -C "$copy"
cd "$copy/server"
removed=(internal/modules/lark internal/modules/all/lark.go internal/modules/all/node/lark.go)
find "${removed[@]}" -type f | sort
rm -r -- "${removed[@]}"
targets=(./cmd/persona-hub ./cmd/persona-manager ./cmd/persona-node ./cmd/personad)
for tags in '' persona_core_only; do
  echo "Building ${targets[*]} with tags ${tags:-default}"
  go build -tags="$tags" -p 4 "${targets[@]}"
  go list -tags="$tags" -deps "${targets[@]}" > "$copy/dependencies"
  if grep -E '/server/(internal/modules/lark(/|$)|extensions/lark$)' "$copy/dependencies"; then
    echo 'A core command links the native module or the candidate program' >&2
    exit 1
  fi
done
# The tag identifies the absent provider to its registration and integration tests.
# There is no substitute client or generated adapter in this build.
# The local Unix socket tests need a short path under the system temporary directory.
TMPDIR=/tmp go test -race -tags persona_without_lark -count=1 -v -parallel 4 -p 4 -timeout 20m \
  ./internal/modules/all/... ./internal/botport ./internal/botcard ./internal/larkhost \
  ./internal/cliport ./internal/cliwire ./internal/channel ./internal/assistant/channelroute \
  ./internal/assistant/channelimages ./internal/assistant/channelpace \
  ./internal/assistant/conversation/channels ./internal/extmgr/botguard \
  ./internal/extmgr/channelcall ./internal/extmgr/syncsucc
