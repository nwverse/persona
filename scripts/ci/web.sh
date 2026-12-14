#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/common.sh"
ci_run 'Web install' 600 bash -c 'cd web && npm ci --no-audit --no-fund'
ci_run 'Web lint' 300 bash -c 'cd web && npm run lint'
if [ -n "${CI_BASE_SHA:-}" ] && ! git diff --quiet "$CI_BASE_SHA...HEAD" -- \
  web/src/views/spaces/SpaceSupervisor.tsx web/src/views/overview/SupervisorProgress.tsx web/e2e/space-supervisor.mjs; then
  ci_run 'Supervisor view focused regressions' 120 bash -c 'cd web && npm test -- src/lib/state-labels.test.ts src/lib/tracks.test.ts src/lib/direction-tree.test.ts src/views/spaces/Space.test.tsx src/views/overview/SupervisorProgress.test.tsx'
fi
# The typecheck and the build (whose own tsc -b then has the typecheck's build info) run beside the tests rather than
# after them: neither reads what the other writes (the build writes web/dist, ../dist/public-share and public/pake,
# which npm test does not read). Their output follows the tests'; the exit code is the first failed step's, in this order.
log="$(mktemp "${TMPDIR:-/tmp}/persona-web-build.XXXXXX")"
trap 'rm -f "$log"' EXIT
(
  set -e
  ci_run 'Web typecheck' 300 bash -c 'cd web && npm run typecheck'
  ci_run 'Web build and privacy' 600 bash -c 'cd web && npm run build'
) > "$log" 2>&1 &
build_pid=$!
tests_rc=0
# The inner watchdog stops and reports its own processes first; the outer runner leaves 20 seconds for that cleanup.
ci_run 'Web tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm test' || tests_rc=$?
build_rc=0
wait "$build_pid" || build_rc=$?
cat "$log"
if [ "$build_rc" -ne 0 ]; then exit "$build_rc"; fi
if [ "$tests_rc" -ne 0 ]; then exit "$tests_rc"; fi
# Keep the new supervision views checkable when their UI or smoke fixture changes.
if [ -n "${CI_BASE_SHA:-}" ] && ! git diff --quiet "$CI_BASE_SHA...HEAD" -- \
  web/src/views/spaces/SpaceSupervisor.tsx web/src/views/overview/SupervisorProgress.tsx web/e2e/space-supervisor.mjs; then
  ci_run 'Space supervisor light/dark preview' 420 python3 scripts/ci/supervisor_preview.py
fi
# Persona Core alone (#13932, docs/web/web.md "Modules"): built and tested with zero feature modules. Fails when a file
# outside web/src/modules reaches a module's files, or a core test only passes with a module registered.
ci_run 'Web core-only build' 600 bash -c 'cd web && npm run build:core-only'
ci_run 'Web core-only tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm run test:core-only'
