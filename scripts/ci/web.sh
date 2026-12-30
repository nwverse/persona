#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/common.sh"
# Give the prebuild's privacy step the same change range as the guards. Without a base, its wrapper
# keeps the full tracked-tree scan; an already-passed gate may name a range through PRIVACY_GATE_RANGE.
if [ -z "${PRIVACY_CHECK_RANGE:-}" ] && [ -z "${PRIVACY_GATE_RANGE:-}" ] && [ -n "${CI_BASE_SHA:-}" ]; then
  export PRIVACY_CHECK_RANGE="${CI_BASE_SHA}..HEAD"
fi
# Unsharded local runs execute every shared check (lint, typecheck, full build and core-only build) plus the full and
# core-only test suites. On hosted multi-shard runs (N >= 2), shared checks are spread across the first two shards so
# shard 1/N does not become a serial bottleneck:
# - Shard 1/N runs lint, then typecheck + full build in parallel with its full Vitest slice, followed by its core-only tests.
# - Shard 2/N runs the core-only build in parallel with its core-only Vitest slice (neither reads what the other writes:
#   build:core-only writes web/node_modules/.cache/persona-core-only), plus its full Vitest slice.
# - Shards 3/N..N/N skip duplicate lint/typecheck/build work and execute only their disjoint Vitest slices.
RUN_PRIMARY_SHARED=1
RUN_CORE_ONLY_BUILD=1
if [ -n "${PERSONA_WEB_TEST_SHARD:-}" ]; then
  case "${PERSONA_WEB_TEST_SHARD}" in
    1/1)
      RUN_PRIMARY_SHARED=1
      RUN_CORE_ONLY_BUILD=1
      ;;
    1/*)
      RUN_PRIMARY_SHARED=1
      RUN_CORE_ONLY_BUILD=0
      ;;
    2/*)
      RUN_PRIMARY_SHARED=0
      RUN_CORE_ONLY_BUILD=1
      ;;
    *)
      RUN_PRIMARY_SHARED=0
      RUN_CORE_ONLY_BUILD=0
      ;;
  esac
fi
ci_run 'Web install' 600 bash -c 'cd web && npm ci --no-audit --no-fund'
if [ "$RUN_PRIMARY_SHARED" -eq 1 ]; then
  ci_run 'Web lint' 300 bash -c 'cd web && npm run lint'
  # The typecheck and the build (whose own tsc -b then has the typecheck's build info) run beside the tests rather than
  # after them: neither reads what the other writes (the build writes web/dist, ../dist/public-share and public/pake,
  # which npm test does not read). Their output follows the tests'; the exit code is the first failed step's, in this order.
  log="$(mktemp "${TMPDIR:-/tmp}/persona-web-build.XXXXXX")"
  trap 'rm -f "$log"' EXIT
  (
    set -e
    ci_run 'Web typecheck' 300 bash -c 'cd web && PERSONA_TYPECHECK_JOBS="${PERSONA_TYPECHECK_JOBS:-2}" npm run typecheck'
    ci_run 'Web build and privacy' 600 bash -c 'cd web && PERSONA_TYPECHECK_JOBS="${PERSONA_TYPECHECK_JOBS:-2}" npm run build'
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
else
  # Non-first hosted shards validate PERSONA_WEB_TEST_SHARD inside npm test (web/scripts/test-shard.mjs) and run only
  # their disjoint Vitest partitions; shard 1 owns lint, typecheck, and the full build.
  ci_run 'Web tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm test'
fi
if [ "$RUN_CORE_ONLY_BUILD" -eq 1 ]; then
  # Persona Core alone (#13932, docs/web/web.md "Modules"): built and tested with zero feature modules. Fails when a file
  # outside web/src/modules reaches a module's files, or a core test only passes with a module registered.
  # Run the core-only build beside the core-only tests: build:core-only writes only node_modules/.cache/persona-core-only,
  # which Vitest does not read. On hosted multi-shard runs this executes on shard 2/N to balance wall-clock latency.
  core_log="$(mktemp "${TMPDIR:-/tmp}/persona-web-core-build.XXXXXX")"
  trap 'rm -f "${log:-}" "$core_log"' EXIT
  (
    set -e
    ci_run 'Web core-only build' 600 bash -c 'cd web && npm run build:core-only'
  ) > "$core_log" 2>&1 &
  core_build_pid=$!
  core_tests_rc=0
  ci_run 'Web core-only tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm run test:core-only' || core_tests_rc=$?
  core_build_rc=0
  wait "$core_build_pid" || core_build_rc=$?
  cat "$core_log"
  if [ "$core_build_rc" -ne 0 ]; then exit "$core_build_rc"; fi
  if [ "$core_tests_rc" -ne 0 ]; then exit "$core_tests_rc"; fi
else
  ci_run 'Web core-only tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm run test:core-only'
fi
