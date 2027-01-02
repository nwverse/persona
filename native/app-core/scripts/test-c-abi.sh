#!/usr/bin/env bash
# Compile an independent C client against the exact release library and check its dynamic C exports (#8560, #8912).
# The client replays the unchanged spec fixtures through every pure C projection: sort's empty_list, Needs You (18),
# agent bots (8 rows + 2 orders + 3 chat lists), attention (6 summaries),
# Assistant entries (64 snapshots + 13 grouped trays), triage (75 decisions + 14 lists + 3 related-key sets),
# session search (32 shared arrays + 2 Web regressions), chat search (20 items), Inbox (65), sidebar chats (39),
# fold changes and sources (13 + 11 cases, including swapped manifest checks),
# deep links (110 + 12 owner paths), side fold (15), pending cards (33 + 4 direction and review cases),
# background folds (20), link classification (50), permission titles (16), model names (164),
# file kinds (208 extensions in two spellings + 10 plain files), kept views and token counts (14 + 26),
# navigation (5 + both alias spellings), usage windows (4) and agent names (10 singles + batches),
# tool names (81), reply language (22), straight RGBA from five PNGs (host zlib), injected messages (18 with split),
# star prompts (13), answer and display_answer (15 + 9 cases), stream_chunks (21),
# stream_repair (80 complete objects, #9241),
# forwarding (12), time forms (12) and tool input clipping (21 per encoder),
# due groups (9 per reader, join and fallback + 9 waits), attention stats and policy (4 + 11), scrolls (9 x 2 + 6),
# filed to-do counts (11), preference scope (9), file types (2 byte probes and extension checks),
# rewind/edit (36 eligibility decisions, 26 points, 8 branch views),
# graph layouts (19), wait lines (17 plus 10 hub snapshots) and prompt cache estimates (6),
# session info (53), provider import links (61) and Inbox sources (7),
# bot sessions (30), passed-up cards (13) and Markdown exports (5),
# approval policies (40 current + 40 unified), link and video frames (17 + 20 in both directions),
# to-do writes (24 outcomes and 3 settlements), comments (14) and map tiles (9 descriptors and 11 coordinates),
# display tiers (13 ladders, 14 receiver timelines and 29 policy timelines),
# meeting echo (25), transcription problems (9) and capability snapshots (6),
# speaker alignment (23), agent highlights (4) and to-do push (8),
# people lookup (17 hrefs + 6 batches + 7 rewrites), main-chat background (46) and preset previews (7),
# preview handoffs (36), plan continuation (37) and pending Persona cards (4),
# port half-close (20 controls + 5 sequences), handoff sync (11) and plan snapshots (7),
# repository links (15 + preparation contract), question review (8), policy rotation (9),
# plain_open_fence (5 explicit + 31 source-derived expectations, #9563), turns (57 static
# cases with the checked-in current-iOS overlay applied by the client), task_index (5 complete expected objects plus
# the background receipt), viewed_images
# (ordinary post-overlay and source-derived folded complete objects, #9017), and all 21 recents fixture objects (#9654).
# It also creates one runtime per sync-driver case and independently encodes commands and expected replies in C11.
# Malformed inputs must return empty buffers and a deliberately wrong expectation must be detected, per domain.
# This is Linux host ABI evidence only, not Swift importer, Apple ABI, NAPI, device or performance evidence.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/../../.." && pwd)
WORK="$ROOT/native/app-core"
RELEASE="$WORK/target/release/libpersona_core.so"
OUT=${1:-"$WORK/target/c-abi-smoke"}
CC_BIN=${CC:-cc}
NM_BIN=${NM:-nm}
command -v "$CC_BIN" >/dev/null 2>&1 || { printf 'test-c-abi: FAIL C compiler not found: %s\n' "$CC_BIN" >&2; exit 2; }
command -v "$NM_BIN" >/dev/null 2>&1 || { printf 'test-c-abi: FAIL nm not found: %s\n' "$NM_BIN" >&2; exit 2; }
[ -f "$RELEASE" ] || { printf 'test-c-abi: FAIL build the exact release library first: %s\n' "$RELEASE" >&2; exit 2; }
[ -f "$WORK/tests/c_abi_smoke.c" ] || { printf 'test-c-abi: FAIL missing C client source\n' >&2; exit 2; }
[ -d "$ROOT/spec/fixtures/lines/ios" ] || { printf 'test-c-abi: FAIL missing fixture corpus: %s\n' "$ROOT/spec/fixtures" >&2; exit 2; }
[ -d "$ROOT/spec/fixtures/sync-driver" ] || { printf 'test-c-abi: FAIL missing sync-driver corpus\n' >&2; exit 2; }
mkdir -p "$OUT"
"$CC_BIN" -std=c11 -Wall -Wextra -Werror -pedantic \
  -I"$WORK/crates/persona-core-ffi/include" "$WORK/tests/c_abi_smoke.c" \
  -L"$WORK/target/release" -Wl,-rpath,"$WORK/target/release" -lpersona_core -lz -o "$OUT/c_abi_smoke"
python3 -I "$WORK/tests/message_projection_cases.py" > "$OUT/message_cases.json"
python3 -I "$WORK/tests/session_provider_inbox_cases.py" > "$OUT/session_provider_inbox_manifest.json"
python3 -I "$WORK/tests/due_decay_scroll_cases.py" > "$OUT/due_decay_scroll.json"
python3 -I "$WORK/tests/todo_comments_map_cases.py" > "$OUT/todo_comments_map_manifest.json"
args=("$ROOT/spec/fixtures" "$WORK/tests/entries_manifest.json" \
  "$WORK/tests/session_search_manifest.json" "$WORK/tests/inbox_manifest.json" \
  "$WORK/tests/triage_manifest.json" "$WORK/tests/sidebar_chats_manifest.json" \
  "$WORK/tests/chat_search_manifest.json" "$WORK/tests/fold_summary_manifest.json" \
  "$WORK/tests/deep_links_manifest.json" "$WORK/tests/side_fold_manifest.json" "$WORK/tests/card_actions_manifest.json" \
  "$WORK/tests/background_fold_manifest.json" "$WORK/tests/link_routing_permission_title_manifest.json" \
  "$WORK/tests/counts_manifest.json" "$WORK/tests/tool_names_manifest.json" \
  "$WORK/tests/reply_language_look_colors_manifest.json" \
  "$WORK/tests/injected_star_prompt_manifest.json" "$WORK/tests/sidebar_usage_manifest.json" \
  "$OUT/message_cases.json" "$WORK/tests/message_projection_manifest.json" \
  "$WORK/tests/todo_counts_pref_scope_file_types_manifest.json" \
  "$WORK/tests/rewind_edit_manifest.json" \
  "$WORK/tests/graph_layout_minutes_wait_prompt_cache_manifest.json" \
  "$WORK/tests/agent_summaries_manifest.json" \
  "$OUT/session_provider_inbox_manifest.json" \
  "$WORK/tests/chat_projections_manifest.json" \
  "$OUT/due_decay_scroll.json" \
  "$WORK/tests/approval_screen_manifest.json" \
  "$OUT/todo_comments_map_manifest.json" \
  "$WORK/tests/screen_tiers_manifest.json" \
  "$WORK/tests/meeting_capabilities_manifest.json" \
  "$WORK/tests/alignment_highlights_push_manifest.json" \
  "$WORK/tests/lookup_background_presets_manifest.json" \
  "$WORK/tests/handoff_manifest.json" \
  "$WORK/tests/halfclose_handoff_plan_manifest.json" \
  "$WORK/tests/task_review_manifest.json")
"$OUT/c_abi_smoke" "${args[@]}"
# Verify the positional contract with the compiled client too. Keep older argument slots intact.
expect_failure() {
  local want=$1 reason=$2 status=0
  shift 2
  "$OUT/c_abi_smoke" "$@" >"$OUT/negative.log" 2>&1 || status=$?
  if [[ $status != "$want" ]] || ! grep -Fq "$reason" "$OUT/negative.log"; then
    printf 'test-c-abi: FAIL expected exit %s and %s, got exit %s\n' "$want" "$reason" "$status" >&2
    exit 1
  fi
}
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:22}" "${args[@]:23}"
expect_failure 1 'FAIL graph_layout/manifest' "${args[@]:0:21}" "${args[22]}" "${args[21]}" "${args[@]:23}"
printf 'test-c-abi: ok missing argument 23 (exit 2), swapped arguments 22/23 (exit 1)\n'
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:23}" "${args[@]:24}"
expect_failure 1 'FAIL agent summaries/manifest' "${args[@]:0:22}" "${args[23]}" "${args[22]}" "${args[@]:24}"
printf 'test-c-abi: ok missing argument 24 (exit 2), swapped arguments 23/24 (exit 1)\n'
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:24}" "${args[@]:25}"
expect_failure 1 'FAIL session_provider_inbox/manifest' "${args[@]:0:23}" "${args[24]}" "${args[23]}" "${args[@]:25}"
printf 'test-c-abi: ok missing argument 25 (exit 2), swapped arguments 24/25 (exit 1)\n'
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:25}" "${args[@]:26}"
expect_failure 1 'FAIL chat_projections/manifest' "${args[@]:0:24}" "${args[25]}" "${args[24]}" "${args[@]:26}"
printf 'test-c-abi: ok missing argument 26 (exit 2), swapped arguments 25/26 (exit 1)\n'
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:26}" "${args[@]:27}"
expect_failure 1 'FAIL due_decay_scroll/manifest' "${args[@]:0:25}" "${args[26]}" "${args[25]}" "${args[@]:27}"
printf 'test-c-abi: ok missing argument 27 (exit 2), swapped arguments 26/27 (exit 1)\n'
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:27}" "${args[@]:28}"
expect_failure 1 'FAIL approval_screen/manifest' "${args[@]:0:26}" "${args[27]}" "${args[26]}" "${args[@]:28}"
printf 'test-c-abi: ok missing argument 28 (exit 2), swapped arguments 27/28 (exit 1)\n'
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:28}" "${args[@]:29}"
expect_failure 1 'FAIL todo_comments_map/manifest' "${args[@]:0:27}" "${args[28]}" "${args[27]}" "${args[@]:29}"
printf 'test-c-abi: ok missing argument 29 (exit 2), swapped arguments 28/29 (exit 1)\n'
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:29}" "${args[@]:30}"
expect_failure 1 'FAIL screen_tiers/manifest' "${args[@]:0:28}" "${args[29]}" "${args[28]}" "${args[@]:30}"
# Same arity as the tier manifest. A count-only guard would accept these three unrelated keys.
expect_failure 1 'FAIL screen_tiers/manifest' "${args[@]:0:29}" "${args[25]}" "${args[@]:30}"
printf 'test-c-abi: ok missing argument 30 (exit 2), swapped arguments 29/30 and wrong three-key manifest (exit 1)\n'
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:30}" "${args[@]:31}"
expect_failure 2 'usage: c_abi_smoke' "${args[@]}" "${args[30]}"
# Both manifests have three keys. Swapping them must fail both readers, not just one.
expect_failure 1 'FAIL screen_tiers/manifest' "${args[@]:0:29}" "${args[30]}" "${args[29]}" "${args[@]:31}"
grep -Fq 'FAIL meeting_capabilities/manifest' "$OUT/negative.log"
expect_failure 1 'FAIL meeting_capabilities/manifest' "${args[@]:0:30}" "${args[29]}" "${args[@]:31}"
expect_failure 1 'FAIL meeting_capabilities/manifest' "${args[@]:0:30}" "${args[25]}" "${args[@]:31}"
printf '{' > "$OUT/bad-manifest.json"
expect_failure 1 'FAIL meeting_capabilities/manifest' "${args[@]:0:30}" "$OUT/bad-manifest.json" "${args[@]:31}"
printf 'test-c-abi: ok missing or extra argument 31 (exit 2), swapped arguments 30/31, duplicate, wrong keys and bad JSON (exit 1)\n'
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:31}" "${args[@]:32}"
# Slots 31 and 32 each have three keys. Check both readers on a swap, then each in isolation.
expect_failure 1 'FAIL alignment_highlights_push/manifest: wrong suite set' "${args[@]:0:30}" "${args[31]}" "${args[30]}" "${args[@]:32}"
grep -Fq 'FAIL meeting_capabilities/manifest: wrong suite set' "$OUT/negative.log"
expect_failure 1 'FAIL alignment_highlights_push/manifest: wrong suite set' "${args[@]:0:31}" "${args[30]}" "${args[@]:32}"
expect_failure 1 'FAIL meeting_capabilities/manifest: wrong suite set' "${args[@]:0:30}" "${args[31]}" "${args[@]:31}"
printf 'test-c-abi: ok missing argument 32 (exit 2), swapped arguments 31/32 (exit 1), wrong three-key manifests (exit 1)\n'
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:32}" "${args[@]:33}"
expect_failure 2 'usage: c_abi_smoke' "${args[@]}" "${args[32]}"
expect_failure 1 'FAIL alignment_highlights_push/manifest: wrong suite set' "${args[@]:0:31}" "${args[32]}" "${args[31]}" "${args[@]:33}"
grep -Fq 'FAIL lookup_background_presets/manifest: wrong suite set' "$OUT/negative.log"
expect_failure 1 'FAIL lookup_background_presets/manifest: wrong suite set' "${args[@]:0:32}" "${args[31]}" "${args[@]:33}"
expect_failure 1 'FAIL lookup_background_presets/manifest: wrong suite set' "${args[@]:0:32}" "$OUT/bad-manifest.json" "${args[@]:33}"
# Preserve every value and key count, replacing just one suite name with its sibling.
python3 -I -c 'from pathlib import Path
import sys
raw = Path(sys.argv[1]).read_text()
Path(sys.argv[2]).write_text(raw.replace("\"main_chat_background\"", "\"onboard_presets\"", 1))' \
  "${args[32]}" "$OUT/duplicate-key.json"
expect_failure 1 'FAIL lookup_background_presets/manifest: wrong suite set' "${args[@]:0:32}" "$OUT/duplicate-key.json" "${args[@]:33}"
printf 'test-c-abi: ok missing or extra argument 33 (exit 2), swapped arguments 32/33, duplicate, wrong keys and bad JSON (exit 1)\n'
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:33}" "${args[@]:34}"
expect_failure 2 'usage: c_abi_smoke' "${args[@]}" "${args[33]}"
# Both adjacent manifests have three suites. Exercise both readers on a swap and independently on duplication.
expect_failure 1 'FAIL handoff/manifest: wrong suite set' "${args[@]:0:32}" "${args[33]}" "${args[32]}" "${args[@]:34}"
grep -Fq 'FAIL lookup_background_presets/manifest: wrong suite set' "$OUT/negative.log"
expect_failure 1 'FAIL handoff/manifest: wrong suite set' "${args[@]:0:33}" "${args[32]}" "${args[@]:34}"
expect_failure 1 'FAIL lookup_background_presets/manifest: wrong suite set' "${args[@]:0:32}" "${args[33]}" "${args[@]:33}"
expect_failure 1 'FAIL handoff/manifest: wrong suite set' "${args[@]:0:33}" "$OUT/bad-manifest.json" "${args[@]:34}"
printf '{"preview_handoff":[],"plan_continuation":[],"plan_continuation":[]}' > "$OUT/duplicate-suite.json"
expect_failure 1 'FAIL handoff/manifest: wrong suite set' "${args[@]:0:33}" "$OUT/duplicate-suite.json" "${args[@]:34}"
printf 'test-c-abi: ok missing/extra argument 34 (exit 2), swapped arguments 33/34, duplicate and malformed manifests (exit 1)\n'
# A duplicate in either slot and an adjacent swap must fail even with three top-level keys apiece.
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:34}" "${args[@]:35}"
expect_failure 2 'usage: c_abi_smoke' "${args[@]}" "${args[34]}"
expect_failure 1 'FAIL handoff/manifest: wrong suite set' "${args[@]:0:33}" "${args[34]}" "${args[33]}" "${args[@]:35}"
grep -Fq 'FAIL halfclose_handoff_plan/manifest: wrong suite set' "$OUT/negative.log"
expect_failure 1 'FAIL handoff/manifest: wrong suite set' "${args[@]:0:33}" "${args[34]}" "${args[@]:34}"
for bad in "${args[33]}" "$OUT/bad-manifest.json"; do
  expect_failure 1 'FAIL halfclose_handoff_plan/manifest: wrong suite set' "${args[@]:0:34}" "$bad" "${args[@]:35}"
done
python3 -I -c 'from pathlib import Path
import sys
raw = Path(sys.argv[1]).read_text()
for old, new in [("handoff_todo_sync", "plan_snapshot"), ("control", "sequence")]:
    Path(sys.argv[2], old + ".json").write_text(raw.replace(f"\"{old}\"", f"\"{new}\"", 1))' "${args[34]}" "$OUT"
for bad in "$OUT/handoff_todo_sync.json" "$OUT/control.json"; do
  expect_failure 1 'FAIL halfclose_handoff_plan/manifest: wrong suite set' "${args[@]:0:34}" "$bad" "${args[@]:35}"
done
printf 'test-c-abi: ok missing or extra argument 35 (exit 2), swapped arguments 34/35, duplicate manifests, duplicate keys and bad JSON (exit 1)\n'
expect_failure 2 'usage: c_abi_smoke' "${args[@]:0:35}" "${args[@]:36}"
expect_failure 2 'usage: c_abi_smoke' "${args[@]}" "${args[35]}"
expect_failure 1 'FAIL task_review/manifest: wrong suite set' "${args[@]:0:34}" "${args[35]}" "${args[34]}" "${args[@]:36}"
grep -Fq 'FAIL halfclose_handoff_plan/manifest: wrong suite set' "$OUT/negative.log"
expect_failure 1 'FAIL task_review/manifest: wrong suite set' "${args[@]:0:35}" "${args[34]}" "${args[@]:36}"
expect_failure 1 'FAIL halfclose_handoff_plan/manifest: wrong suite set' "${args[@]:0:34}" "${args[35]}" "${args[@]:35}"
expect_failure 1 'FAIL task_review/manifest: wrong suite set' "${args[@]:0:35}" "$OUT/bad-manifest.json" "${args[@]:36}"
printf '{"task_repositories":[],"question_review":[],"question_review":[]}' > "$OUT/duplicate-review-key.json"
expect_failure 1 'FAIL task_review/manifest: wrong suite set' "${args[@]:0:35}" "$OUT/duplicate-review-key.json" "${args[@]:36}"
printf 'test-c-abi: ok missing/extra argument 36 (exit 2), swapped arguments 35/36, duplicate and malformed manifests (exit 1)\n'
"$NM_BIN" -D --defined-only "$RELEASE" > "$OUT/exports.txt"
python3 -I -c 'import pathlib,re,sys
header=pathlib.Path(sys.argv[1]).read_text()
exports=pathlib.Path(sys.argv[2]).read_text().splitlines()
required=sorted(set(re.findall(r"\b(persona_core_[A-Za-z0-9_]+)\s*\(",header)))
# A defined data object with the same name is not a callable function export.
actual={fields[2] for fields in (line.split() for line in exports)
        if len(fields) == 3 and fields[1] in {"T", "W"} and fields[2].startswith("persona_core_")}
missing=sorted(set(required)-actual)
extra=sorted(actual-set(required))
if not required or missing or extra:
    raise SystemExit(f"test-c-abi: FAIL missing or non-function dynamic C exports: {missing}; unexpected: {extra}")
# Detect a declaration and its definition disappearing together, too.
expected = 93 + 3  # Existing C API plus task repositories, question review and runtime policy rotation.
if len(actual) != expected:
    raise SystemExit(f"test-c-abi: FAIL expected {expected} dynamic C exports, got {len(actual)}")
print("test-c-abi: ok independently compiled C client and",len(actual),"required dynamic exports")' \
  "$WORK/crates/persona-core-ffi/include/persona_core.h" "$OUT/exports.txt"
printf 'test-c-abi: ok %s\n' "$OUT"
