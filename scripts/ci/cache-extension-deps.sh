#!/bin/bash
set -euo pipefail

# The server can select newer versions than the standalone Go modules.
# Cache their own pins before archguard and server integration tests run
# go list / go build / go test offline with GOPROXY=off.
for mod in server/extensions/*/go.mod \
  extensions/github/go.mod \
  extensions/imessage/go.mod \
  extensions/mail/go.mod \
  extensions/openai-speech/go.mod \
  extensions/recording/go.mod; do
  [ -f "$mod" ] || continue
  GOWORK=off go -C "${mod%/*}" mod download
done
