#!/bin/bash
# Focused verification for the additive supervisor projection and its Web views.
# The ordinary web.sh gate retains the full and core-only suites.
set -euo pipefail
source "$(dirname "$0")/common.sh"
build_config="$(mktemp -d "${TMPDIR:-/tmp}/persona-supervisors-config.XXXXXX")"
trap 'rm -rf "$build_config"' EXIT
ci_run 'Web install' 600 bash -c 'cd web && npm ci --no-audit --no-fund'
ci_run 'Supervisor view regressions' 180 bash -c 'cd web && npm test -- src/lib/state-labels.test.ts src/lib/tracks.test.ts src/lib/direction-tree.test.ts src/views/spaces/Space.test.tsx src/views/overview/SupervisorProgress.test.tsx src/views/SidebarCompleteSessions.test.tsx'
ci_run 'Web typecheck' 300 bash -c 'cd web && npm run typecheck'
ci_run 'Web build and privacy' 600 env XDG_CONFIG_HOME="$build_config" bash -c 'cd web && npm run build'
ci_run 'Space supervisor light/dark preview' 420 python3 scripts/ci/supervisor_preview.py
