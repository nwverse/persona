#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/common.sh"

# Bounded parallel execution for independent runtime and SDK checks, with optional CI sharding.
#
# Optional first argument (or CI_RUNTIMES_SHARD):
#   all                  - run everything (default, local & unsharded callers)
#   antigravity-1        - integrations/antigravity install+check:build + LPT test shard 1/6
#   antigravity-2        - integrations/antigravity install+check:build + LPT test shard 2/6
#   antigravity-3        - integrations/antigravity install+check:build + LPT test shard 3/6
#   antigravity-4        - integrations/antigravity install+check:build + LPT test shard 4/6
#   antigravity-5        - integrations/antigravity install+check:build + LPT test shard 5/6
#   antigravity-6        - integrations/antigravity install+check:build + LPT test shard 6/6
#   opencode-1           - pinned OpenCode 1.19.6 native contracts (fake model)
#   opencode-2           - pinned OpenCode 2.5.1 native contracts (fake model)
#   sdk-and-integrations - TypeScript SDK + all integrations/* except antigravity
#
# Defaults to 3 concurrent suites in `all` mode, and bounds each package's inner `node --test` worker concurrency
# (`CI_RUNTIMES_TEST_CONCURRENCY`, default 3) so concurrent suites never oversubscribe a runner and starve
# load-sensitive timers (such as rapid SIGTERM startup waits and ACP worker recycle windows).
shard="${1:-${CI_RUNTIMES_SHARD:-all}}"
case "$shard" in
  all|antigravity-1|antigravity-2|antigravity-3|antigravity-4|antigravity-5|antigravity-6|opencode-1|opencode-2|sdk-and-integrations)
    ;;
  *)
    printf 'runtimes: unknown shard %s; expected all, antigravity-1..6, opencode-1, opencode-2, or sdk-and-integrations\n' "$shard" >&2
    exit 2
    ;;
esac

max_jobs="${CI_RUNTIMES_JOBS:-3}"
test_concurrency="${CI_RUNTIMES_TEST_CONCURRENCY:-3}"
case "$max_jobs" in
  ''|*[!0-9]*|0)
    printf 'runtimes: CI_RUNTIMES_JOBS must be a positive integer; got %s\n' "$max_jobs" >&2
    exit 2
    ;;
esac
case "$test_concurrency" in
  ''|*[!0-9]*|0)
    printf 'runtimes: CI_RUNTIMES_TEST_CONCURRENCY must be a positive integer; got %s\n' "$test_concurrency" >&2
    exit 2
    ;;
esac

# Deterministically partition integrations/antigravity/test/*.test.js into N duration-balanced disjoint shards
# using Longest Processing Time first (LPT) over measured CI weights (falling back to line count for new or
# small files, tie-broken by filename). Every file belongs to exactly one shard so the union of
# antigravity-1..6 is 100% of test/*.test.js.
select_antigravity_shard_files() {
  local shard_index="$1" shard_total="$2"
  python3 - "$shard_index" "$shard_total" <<'PY'
import glob, os, sys

index = int(sys.argv[1])
total = int(sys.argv[2])
if total < 1 or index < 1 or index > total:
    raise SystemExit(f"invalid shard {index}/{total}")

# Measured CI durations (seconds) for the heaviest Antigravity test files so LPT balances real wall-clock
# load instead of line count (for example, desktop.test.js is ~9k lines / ~12s while queue-handoff.test.js
# is ~8k lines / ~220s and node-program.test.js is ~100 lines / ~31s).
#
# queue-handoff.test.js (~220s) and stream.test.js (~86s) each exceed a single shard's target budget serially inside
# one node:test worker, so when sharded across N > 1 shards their top-level tests are split evenly across all N shards
# via node-test-shard-hook.mjs, and the remaining test files are LPT-partitioned across the N shards. Every file and
# every top-level test runs in exactly one shard (100% coverage, zero overlap).
SPLIT_FILES = ("test/queue-handoff.test.js", "test/stream.test.js")
KNOWN_WEIGHTS = {
    "test/stream.test.js": 85,
    "test/rewind.test.js": 47,
    "test/node-program.test.js": 31,
    "test/stale-models.test.js": 28,
    "test/stale-working.test.js": 26,
    "test/acp-cancel.test.js": 25,
    "test/mcp-preload-recovery.test.js": 25,
    "test/account-switch.test.js": 24,
    "test/history-rotation.test.js": 23,
    "test/quiet-settle.test.js": 20,
    "test/list-cache.test.js": 19,
    "test/models.test.js": 18,
    "test/cut-reconcile-and-summary-cache.test.js": 17,
    "test/history-tip-reset.test.js": 17,
    "test/turn-errors.test.js": 16,
    "test/usage-runtime.test.js": 15,
    "test/assistant-acp.test.js": 14,
    "test/desktop.test.js": 12,
    "test/models-discovery.test.js": 12,
    "test/status.test.js": 12,
    "test/transcript-read-perf.test.js": 12,
    "test/inbox-policy.test.js": 11,
    "test/summary-behind-retention.test.js": 10,
    "test/channel-pool.test.js": 9,
    "test/prepared-session.test.js": 9,
    "test/cache-thrash-and-stat-storm.test.js": 8,
    "test/compact.test.js": 8,
    "test/shared-acp-idle.test.js": 8,
    "test/acp-background-lifecycle.test.js": 7,
    "test/companion-perf-paging-and-cache.test.js": 7,
    "test/fork.test.js": 7,
    "test/incremental-sync-append.test.js": 6,
    "test/huge-active-session-perf.test.js": 5,
    "test/orca-worker.test.js": 5,
    "test/plan.test.js": 5,
    "test/profile-oauth.test.js": 5,
}

files = sorted(glob.glob("integrations/antigravity/test/*.test.js"))
present_split_files = []
weighted = []
for path in files:
    rel = os.path.relpath(path, "integrations/antigravity")
    if rel in SPLIT_FILES and total > 1:
        present_split_files.append(rel)
        continue
    with open(path, "rb") as fh:
        lines = sum(1 for _ in fh)
    weight = KNOWN_WEIGHTS.get(rel, max(1, (lines + 199) // 200))
    weighted.append((weight, lines, rel))

weighted.sort(key=lambda item: (-item[0], -item[1], item[2]))
loads = [0] * total
buckets = [[] for _ in range(total)]
for weight, _lines, rel in weighted:
    target = min(range(total), key=lambda i: (loads[i], i))
    loads[target] += weight
    buckets[target].append(rel)

selected = []
for split_rel in SPLIT_FILES:
    if split_rel in present_split_files:
        # Put split files first so their workers start immediately alongside other files.
        selected.append(split_rel)
selected.extend(sorted(buckets[index - 1]))
for rel in selected:
    print(rel)
PY
}

# Dedicated single-purpose shards run directly without unneeded installs or extra orchestration.
case "$shard" in
  opencode-1)
    ci_run 'Pinned OpenCode 1.19.6 MCP isolation and policy contracts (fake model)' 600 \
      node scripts/ci/opencode-contract.mjs --version 1.19.6
    exit 0
    ;;
  opencode-2)
    ci_run 'Pinned OpenCode 2.5.1 MCP isolation and policy contracts (fake model)' 600 \
      node scripts/ci/opencode-contract.mjs --version 2.5.1
    exit 0
    ;;
  antigravity-1|antigravity-2|antigravity-3|antigravity-4|antigravity-5|antigravity-6)
    shard_num="${shard#antigravity-}"
    shard_total=6
    ci_run 'Antigravity runtime TypeScript install, typecheck and build check' 300 \
      bash -c 'cd integrations/antigravity && npm ci --no-audit --no-fund && npm run check:build'
    shard_files=()
    while IFS= read -r rel_file; do
      [ -n "$rel_file" ] && shard_files+=("$rel_file")
    done < <(select_antigravity_shard_files "$shard_num" "$shard_total")
    if [ "${#shard_files[@]}" -eq 0 ]; then
      printf 'runtimes: antigravity shard %s/%s selected 0 test files\n' "$shard_num" "$shard_total" >&2
      exit 1
    fi
    hook_path="$(cd "$(dirname "$0")" && pwd)/node-test-shard-hook.mjs"
    split_basenames=()
    for candidate in queue-handoff.test.js stream.test.js; do
      if [ -f "integrations/antigravity/test/$candidate" ]; then
        split_basenames+=("$candidate")
      fi
    done
    if [ "${#split_basenames[@]}" -gt 0 ]; then
      split_csv="$(IFS=,; printf '%s' "${split_basenames[*]}")"
      PERSONA_NODE_TEST_SPLIT_FILE="$split_csv" \
      PERSONA_NODE_TEST_SPLIT_SHARD="${shard_num}/${shard_total}" \
      ci_run "integrations/antigravity tests (shard ${shard_num}/${shard_total})" 300 \
        bash -c 'cd integrations/antigravity && hook="$1" conc="$2"; shift 2; node --import "$hook" --test "--test-concurrency=$conc" "$@"' \
        bash "$hook_path" "$test_concurrency" "${shard_files[@]}"
    else
      ci_run "integrations/antigravity tests (shard ${shard_num}/${shard_total})" 300 \
        bash -c 'cd integrations/antigravity && conc="$1"; shift; node --test "--test-concurrency=$conc" "$@"' \
        bash "$test_concurrency" "${shard_files[@]}"
    fi
    exit 0
    ;;
esac

# Remaining modes (`all` and `sdk-and-integrations`) run independent prerequisites and suites concurrently
# with isolated temp logs replayed in deterministic order.
log_dir="$(mktemp -d "${TMPDIR:-/tmp}/persona-ci-runtimes.XXXXXX")"
cleanup() {
  rm -rf "${log_dir:?}"
}
trap cleanup EXIT

run_task() {
  local idx="$1" name="$2" label="$3" timeout="$4"
  shift 4
  local log_file="${log_dir}/${idx}.log"
  local rc_file="${log_dir}/${idx}.rc"
  local rc=0
  ci_run "$label" "$timeout" "$@" >"$log_file" 2>&1 || rc=$?
  printf '%s\n' "$rc" >"$rc_file"
  printf '%s\n' "$name" >"${log_dir}/${idx}.name"
}

# Wait until fewer than max_jobs background jobs are active.
wait_slot() {
  local limit="$1"
  while [ "$(jobs -rp | wc -l | tr -d ' ')" -ge "$limit" ]; do
    sleep 0.1
  done
}

# Phase 1: fast independent installs and build check.
if [ "$shard" = "all" ]; then
  run_task 0 'sdk/ts install' 'TypeScript SDK install' 600 bash -c 'cd sdk/ts && npm ci --no-audit --no-fund' &
  run_task 1 'integrations/antigravity check:build' 'Antigravity runtime TypeScript install, typecheck and build check' 300 bash -c 'cd integrations/antigravity && npm ci --no-audit --no-fund && npm run check:build' &
  wait
  prereq_indices=(0 1)
else
  run_task 0 'sdk/ts install' 'TypeScript SDK install' 600 bash -c 'cd sdk/ts && npm ci --no-audit --no-fund'
  prereq_indices=(0)
fi

prereq_rc=0
for idx in "${prereq_indices[@]}"; do
  cat "${log_dir}/${idx}.log"
  rc="$(cat "${log_dir}/${idx}.rc")"
  if [ "$rc" -ne 0 ] && [ "$prereq_rc" -eq 0 ]; then
    prereq_rc="$rc"
  fi
done
if [ "$prereq_rc" -ne 0 ]; then
  exit "$prereq_rc"
fi

# Phase 2: run every independent suite concurrently with bounded parallelism:
# - TypeScript SDK tests/typecheck/portability
# - Every selected integrations/*/package.json npm test
# - Pinned OpenCode MCP isolation and policy contracts (in `all` mode)
# Every suite runs even when another fails: one red package must not hide results of the suites that follow.
# Each suite writes to its own temp log, replayed in deterministic order; failures are aggregated and exit nonzero.
rm -f "${log_dir:?}"/*.log "${log_dir:?}"/*.rc "${log_dir:?}"/*.name

task_names=()
task_idx=0

launch_suite() {
  local name="$1" label="$2" timeout="$3"
  shift 3
  wait_slot "$max_jobs"
  local idx
  idx="$(printf '%04d' "$task_idx")"
  task_names+=("$name")
  run_task "$idx" "$name" "$label" "$timeout" "$@" &
  task_idx=$((task_idx + 1))
}

# Collect integration directories sorted deterministically.
integration_dirs=()
if [ "$shard" = "all" ] && [ -f "integrations/antigravity/package.json" ]; then
  integration_dirs+=("integrations/antigravity")
fi
for package in integrations/*/package.json; do
  [ -f "$package" ] || continue
  directory="${package%/package.json}"
  if [ "$directory" = "integrations/antigravity" ]; then
    continue
  fi
  integration_dirs+=("$directory")
done

# Schedule long-running suites first to minimize wall-clock critical path.
if [ "$shard" = "all" ]; then
  if [ "${#integration_dirs[@]}" -gt 0 ] && [ "${integration_dirs[0]}" = "integrations/antigravity" ]; then
    launch_suite "integrations/antigravity" "integrations/antigravity tests" 300 bash -c 'cd "$1" && npm test -- "--test-concurrency=$2"' bash "integrations/antigravity" "$test_concurrency"
  fi
  launch_suite "opencode-contract" 'Pinned OpenCode MCP isolation and policy contracts (fake model)' 600 node scripts/ci/opencode-contract.mjs
fi
launch_suite "sdk/ts" 'TypeScript SDK source authoring, portability, types and tests' 600 bash -c 'cd sdk/ts && npm run test:portable && npm run typecheck && bun test'

# Schedule heavier non-antigravity integrations (paseo ~60s, runtime-sdk ~34s, kiro ~24s) ahead of tiny suites.
priority_dirs=("integrations/paseo" "integrations/runtime-sdk" "integrations/kiro")
for pdir in "${priority_dirs[@]}"; do
  for directory in "${integration_dirs[@]}"; do
    if [ "$directory" = "$pdir" ]; then
      launch_suite "$directory" "$directory tests" 300 bash -c 'cd "$1" && npm test -- "--test-concurrency=$2"' bash "$directory" "$test_concurrency"
      break
    fi
  done
done

for directory in "${integration_dirs[@]}"; do
  if [ "$directory" = "integrations/antigravity" ]; then
    continue
  fi
  skip=0
  for pdir in "${priority_dirs[@]}"; do
    if [ "$directory" = "$pdir" ]; then
      skip=1
      break
    fi
  done
  if [ "$skip" -eq 1 ]; then
    continue
  fi
  launch_suite "$directory" "$directory tests" 300 bash -c 'cd "$1" && npm test -- "--test-concurrency=$2"' bash "$directory" "$test_concurrency"
done

wait

# Replay logs in a stable, readable order (sdk/ts, sorted integrations/*, opencode-contract) and aggregate failures.
replay_order=()
find_idx() {
  local target="$1" i
  for ((i = 0; i < ${#task_names[@]}; i++)); do
    if [ "${task_names[$i]}" = "$target" ]; then
      printf '%04d' "$i"
      return 0
    fi
  done
  return 1
}

replay_order+=("$(find_idx "sdk/ts")")
for package in integrations/*/package.json; do
  [ -f "$package" ] || continue
  directory="${package%/package.json}"
  if [ "$shard" != "all" ] && [ "$directory" = "integrations/antigravity" ]; then
    continue
  fi
  replay_order+=("$(find_idx "$directory")")
done
if [ "$shard" = "all" ]; then
  replay_order+=("$(find_idx "opencode-contract")")
fi

failures=()
for idx in "${replay_order[@]}"; do
  cat "${log_dir}/${idx}.log"
  rc="$(cat "${log_dir}/${idx}.rc")"
  if [ "$rc" -ne 0 ]; then
    failures+=("$(cat "${log_dir}/${idx}.name")")
  fi
done

if [ "${#failures[@]}" -gt 0 ]; then
  printf 'runtimes: %d suite(s) failed: %s\n' "${#failures[@]}" "${failures[*]}" >&2
  exit 1
fi
