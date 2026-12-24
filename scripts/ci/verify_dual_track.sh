#!/usr/bin/env bash
# Local dual-track verification runner (foundation PR 0 of tracking issue #40625,
# historical origin #39657). See docs/operations/dual-track-verification.md.
#
# Runs existing local tools and repository scripts only. It adds no hosted CI,
# never edits .github/workflows/*, never raises a baseline and never modifies
# tracked files. Every result is attributed to the exact `git rev-parse HEAD`
# of the current checkout (the author-local PR HEAD target). A pass on the
# temporary pre-merge tree of scripts/ci/merge_verify.py or on merged main is a
# different target and is never recorded here.
#
# Note: scripts/ci/merge_verify.py skips a change with no Go candidate and no
# web/ non-Markdown file, so pure Rust changes under native/app-core must be
# checked explicitly with --rust on the exact head.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

usage() {
  cat <<'EOF'
Usage: bash scripts/ci/verify_dual_track.sh <option>...

Local dual-track verification runner for Persona's Core (Track A) and UX
(Track B) verification lanes. Every result is attributed to the exact
`git rev-parse HEAD` of this checkout and the target name
`exact-pr-head`. No hosted GitHub Actions workflow is added or modified.

Options:
  -h, --help           Show this help and exit.
  --docs               Documentation and review-invariant checks:
                       scripts/test/test_doc_paths.py, test_doc_sections.py,
                       test_doc_wire.py, test_doc_go_paths.py and
                       scripts/hooks/sync_review_ux.py --check.
  --go-rapid           Go rapid property tests (existing `^TestRapid` tests) in
                       server/internal/assistant/task/permconfirm,
                       server/internal/assistant/rolepipeline,
                       server/internal/extmgr and server/internal/sessionlist.
  --go-bench           Fast Go hot-path benchmark smoke run (`-benchtime=1x`
                       unless BENCHTIME is set) for the existing benchmarks in
                       server/internal/sessionlist and server/internal/extmgr.
  --rust               Shared Rust core checks: cargo test for the existing
                       persona-core property/fixture targets under
                       native/app-core. The full Rust core lane is
                       scripts/ci/core.sh. merge_verify.py skips pure Rust
                       changes, so run this on the exact head.
  --web-vitals         Web telemetry and startup budget tests
                       (web/src/lib/web-telemetry.test.ts and
                       web/src/startup-preload.test.ts) with the local vitest.
  --formal-existing    Existing formal lanes, unchanged:
                       scripts/ci/upgrade_formal.sh (UnifiedCutover TLA+ and
                       trace refinement), the AGY turnfsm edge drift check,
                       Go TestTraceExport trace validation and TLC normal /
                       crash / deadlock runs, and apple/verify/composer-hold/run.sh.
                       Needs Java, Go and the TLA+ tools jars; a missing tool
                       is a failure, never a pass.
  --all-fast           --docs, --go-rapid and --web-vitals (the fast local set).
  --changed            Select lanes from paths changed vs BASE_REF (default
                       origin/main), including staged, unstaged and untracked
                       working tree changes; explicit lane options are also run.

Environment:
  BENCHTIME   benchtime for --go-bench (default 1x)
  BASE_REF    base ref for --changed (default origin/main)
  TLA_JAR / TLA2TOOLS_JAR   tla2tools.jar for the AGY turnfsm TLC runs
  TLA2TOOLS   tla2tools 1.7.4 jar used by apple/verify/composer-hold/run.sh

Examples:
  bash scripts/ci/verify_dual_track.sh --help
  bash scripts/ci/verify_dual_track.sh --docs
  bash scripts/ci/verify_dual_track.sh --all-fast
  bash scripts/ci/verify_dual_track.sh --rust --go-bench
  bash scripts/ci/verify_dual_track.sh --changed

Exit codes: 0 every selected lane passed; 1 a lane failed or a tracked file
changed during the run; 2 invalid arguments.
EOF
}

LANES=()
RESULTS=()
TEMP_DIRS=()
select_changed=0

register_temp_dir() {
  TEMP_DIRS+=("$1")
}

cleanup_temp_dirs() {
  local d
  for d in ${TEMP_DIRS[@]+"${TEMP_DIRS[@]}"}; do
    if [ -n "$d" ] && [ -d "$d" ]; then
      rm -rf "$d"
    fi
  done
  TEMP_DIRS=()
}

trap cleanup_temp_dirs EXIT
trap 'cleanup_temp_dirs; exit 130' INT
trap 'cleanup_temp_dirs; exit 143' TERM

add_lane() {
  local lane="$1" existing
  if [ "${#LANES[@]}" -gt 0 ]; then
    for existing in "${LANES[@]}"; do
      if [ "$existing" = "$lane" ]; then
        return 0
      fi
    done
  fi
  LANES+=("$lane")
}

lane_docs() {
  python3 scripts/test/test_doc_paths.py || return 1
  python3 scripts/test/test_doc_sections.py || return 1
  python3 scripts/test/test_doc_wire.py || return 1
  python3 scripts/test/test_doc_go_paths.py || return 1
  python3 scripts/hooks/sync_review_ux.py --check || return 1
}

lane_go_rapid() {
  echo "note: packages with no ^TestRapid tests currently pass as 'no tests to run' (tracking issue item A1)."
  go -C server test -count=1 -run '^TestRapid' -timeout 10m \
    ./internal/assistant/task/permconfirm \
    ./internal/assistant/rolepipeline \
    ./internal/extmgr \
    ./internal/sessionlist || return 1
}

lane_go_bench() {
  local benchtime="${BENCHTIME:-1x}"
  echo "note: permconfirm and rolepipeline benchmarks are a tracking issue item (A3); using -benchtime=$benchtime."
  go -C server test -run '^$' \
    -bench '^Benchmark(ExactLookup|WarmQuery|WarmCounts|WarmDelta|HotPathScalePlaceCounts|MarketChannels|RedactSecrets|StatsLog|StorageCallRead|PagePrepareSamePage|PagePrepareRedraw)$' \
    -benchmem -benchtime="$benchtime" -timeout 20m \
    ./internal/sessionlist ./internal/extmgr || return 1
}

lane_rust() {
  cargo test --locked --manifest-path native/app-core/Cargo.toml -p persona-core \
    --test wire_snapshot_properties \
    --test sync_driver \
    --test continuity_fixtures \
    --test stream_chunks_projection \
    --test transport_envelope_production \
    --test transport_fixtures || return 1
}

lane_web_vitals() {
  local vitest="$ROOT/web/node_modules/.bin/vitest"
  if [ ! -x "$vitest" ]; then
    echo "verify_dual_track: missing $vitest; install web dependencies first (npm ci in web/)" >&2
    return 1
  fi
  (cd "$ROOT/web" && ./node_modules/.bin/vitest run src/lib/web-telemetry.test.ts src/startup-preload.test.ts) || return 1
}

lane_formal_existing() {
  echo "== UnifiedCutover TLA+ and Go trace refinement (scripts/ci/upgrade_formal.sh)"
  bash scripts/ci/upgrade_formal.sh || return 1

  echo "== AGY turnfsm edge drift check and Go trace export validation"
  python3 -I -B scripts/ci/agy_trace_check.py edges || return 1
  local trace_dir trace_file
  if ! trace_dir="$(mktemp -d "${TMPDIR:-/tmp}/agy-trace.XXXXXX")"; then
    echo "verify_dual_track: could not create a temporary directory for the AGY turnfsm trace" >&2
    return 1
  fi
  register_temp_dir "$trace_dir"
  trace_file="$trace_dir/trace.jsonl"
  if ! AGY_TRACE_OUT="$trace_file" go -C server test -count=1 -run '^TestTraceExport$' ./internal/node/agentexec/agy/turnfsm/; then
    rm -rf "$trace_dir"
    return 1
  fi
  if [ ! -s "$trace_file" ]; then
    rm -rf "$trace_dir"
    echo "verify_dual_track: AGY turnfsm trace export produced no events" >&2
    return 1
  fi
  if ! python3 -I -B scripts/ci/agy_trace_check.py trace "$trace_file"; then
    rm -rf "$trace_dir"
    return 1
  fi
  rm -rf "$trace_dir"

  echo "== AGY turnfsm TLC runs (normal, crash, deadlock)"
  local jar="${TLA_JAR:-${TLA2TOOLS_JAR:-}}"
  if [ -z "$jar" ]; then
    for candidate in "$ROOT/server/internal/upgrade/spec/build/tla2tools.jar" "/tmp/tla-tools/tla2tools.jar" "$HOME/.cache/tla2tools/1.8.0/tla2tools.jar"; do
      if [ -f "$candidate" ]; then
        jar="$candidate"
        break
      fi
    done
  fi
  if [ -z "$jar" ] || [ ! -f "$jar" ]; then
    echo "verify_dual_track: no tla2tools.jar for AGY turnfsm; set TLA_JAR or let scripts/ci/upgrade_formal.sh fetch the pinned jar" >&2
    return 1
  fi
  case "$jar" in
    /*) ;;
    *) jar="$ROOT/$jar" ;;
  esac
  local meta cfg out
  if ! meta="$(mktemp -d "${TMPDIR:-/tmp}/tla-turnfsm.XXXXXX")"; then
    echo "verify_dual_track: could not create a temporary directory for AGY turnfsm TLC runs" >&2
    return 1
  fi
  register_temp_dir "$meta"
  for cfg in normal crash deadlock; do
    if ! out="$(cd "$ROOT/server/internal/node/agentexec/agy/turnfsm/tla" && java -XX:+UseParallelGC -cp "$jar" tlc2.TLC -workers 1 -metadir "$meta/$cfg" -config "cfg/$cfg.cfg" AgyTurnRecon.tla 2>&1)"; then
      printf '%s\n' "$out" >&2
      rm -rf "$meta"
      echo "verify_dual_track: AGY turnfsm TLC cfg/$cfg.cfg failed" >&2
      return 1
    fi
    if ! printf '%s\n' "$out" | grep -q 'Model checking completed. No error has been found'; then
      printf '%s\n' "$out" >&2
      rm -rf "$meta"
      echo "verify_dual_track: AGY turnfsm TLC cfg/$cfg.cfg did not report a clean pass" >&2
      return 1
    fi
    echo "AGY turnfsm cfg/$cfg.cfg: PASS"
  done
  rm -rf "$meta"

  echo "== Composer hold TLA+ model (apple/verify/composer-hold/run.sh)"
  bash apple/verify/composer-hold/run.sh || return 1
}

select_changed_lanes() {
  local base="${BASE_REF:-origin/main}" files p worktree="" committed=""
  if ! git -C "$ROOT" rev-parse --verify --quiet "$base^{commit}" >/dev/null; then
    echo "verify_dual_track: base ref $base is unavailable; using HEAD plus working tree changes" >&2
    base=""
  fi
  worktree="$(git -C "$ROOT" diff --name-only; git -C "$ROOT" diff --cached --name-only; git -C "$ROOT" ls-files --others --exclude-standard)"
  if [ -n "$base" ]; then
    committed="$(git -C "$ROOT" diff --name-only "$base"...HEAD)"
    files="$committed
$worktree"
  else
    files="$worktree"
  fi
  while IFS= read -r p; do
    [ -n "$p" ] || continue
    case "$p" in
      docs/*|scripts/hooks/sync_review_ux.py|scripts/test/test_doc_*.py|scripts/ci/verify_dual_track.sh)
        add_lane docs
        ;;
      server/internal/assistant/task/permconfirm/*|server/internal/assistant/rolepipeline/*|server/internal/extmgr/*|server/internal/sessionlist/*)
        add_lane go-rapid
        add_lane go-bench
        ;;
      native/app-core/*)
        add_lane rust
        ;;
      web/*)
        add_lane web-vitals
        ;;
      server/internal/upgrade/spec/*|server/internal/node/agentexec/agy/turnfsm/*|server/internal/node/agy*.go|server/internal/node/steerrest/agy_stop*.go|integrations/antigravity/src/turn-*.ts|integrations/antigravity/src/work-progress.ts|*.tla|apple/verify/composer-hold/*|scripts/ci/upgrade_formal.sh|scripts/ci/agy_trace_check.py|scripts/ci/agy_trace_gate.sh)
        add_lane formal-existing
        ;;
      spec/fixtures/*)
        add_lane go-rapid
        add_lane rust
        add_lane web-vitals
        ;;
      schema/*)
        add_lane go-rapid
        add_lane web-vitals
        ;;
    esac
  done <<EOF
$files
EOF
}

run_lane() {
  local lane="$1" head="$2" status
  echo
  echo "--- lane: $lane target=exact-pr-head sha=$head"
  if "lane_${lane//-/_}"; then
    status=PASS
  else
    status=FAIL
  fi
  RESULTS+=("$lane=$status")
  echo "LANE $lane target=exact-pr-head sha=$head status=$status"
}

while [ $# -gt 0 ]; do
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    --docs)
      add_lane docs
      ;;
    --go-rapid)
      add_lane go-rapid
      ;;
    --go-bench)
      add_lane go-bench
      ;;
    --rust)
      add_lane rust
      ;;
    --web-vitals)
      add_lane web-vitals
      ;;
    --formal-existing)
      add_lane formal-existing
      ;;
    --all-fast)
      add_lane docs
      add_lane go-rapid
      add_lane web-vitals
      ;;
    --changed)
      select_changed=1
      ;;
    *)
      echo "verify_dual_track: unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
  shift
done

if [ "$select_changed" -eq 1 ]; then
  select_changed_lanes
fi

if [ "${#LANES[@]}" -eq 0 ]; then
  echo "verify_dual_track: no lanes selected (use --help)" >&2
  exit 2
fi

exact_head="$(git -C "$ROOT" rev-parse HEAD)"
branch="$(git -C "$ROOT" branch --show-current || true)"
[ -n "$branch" ] || branch="detached"
before_tracked="$(git -C "$ROOT" status --porcelain=v1 -uno)"

echo "verify_dual_track: target=exact-pr-head sha=$exact_head branch=$branch root=$ROOT"
echo "verify_dual_track: lanes=${LANES[*]}"
echo "verify_dual_track: zero hosted CI; this runner does not modify any .github/workflows file"

for lane in "${LANES[@]}"; do
  run_lane "$lane" "$exact_head"
done

after_tracked="$(git -C "$ROOT" status --porcelain=v1 -uno)"
tracked_clean=PASS
if [ "$after_tracked" != "$before_tracked" ]; then
  tracked_clean=FAIL
  echo "verify_dual_track: tracked files changed during verification:" >&2
  printf '%s\n' "$after_tracked" >&2
fi

failed=0
echo
echo "== summary (target=exact-pr-head sha=$exact_head)"
for entry in "${RESULTS[@]}"; do
  name="${entry%%=*}"
  status="${entry##*=}"
  echo "SUMMARY lane=$name target=exact-pr-head sha=$exact_head status=$status"
  if [ "$status" != "PASS" ]; then
    failed=1
  fi
done
echo "SUMMARY lane=tracked-files target=exact-pr-head sha=$exact_head status=$tracked_clean"
if [ "$tracked_clean" != "PASS" ]; then
  failed=1
fi
if [ "$failed" -eq 0 ]; then
  echo "RESULT: PASS (${#RESULTS[@]} lane(s), target=exact-pr-head sha=$exact_head)"
  exit 0
fi
echo "RESULT: FAIL (target=exact-pr-head sha=$exact_head)"
exit 1
