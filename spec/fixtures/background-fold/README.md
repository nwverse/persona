# Background round folding

The [20 shared cases](cases.json) describe one settled round each. A routine patrol, scheduled run, relay or
supervision turn can collapse. A final answer, question, owner decision, failure or incomplete tool call can keep
it visible. A recovered tool error is not a failed turn. A successful silent supervision receipt can suppress
trailing generation noise, never a refusal or interruption.

- `items` is the entire input, in transcript order. Never pass the case name, explanation or expected output to a reader.
- `folds` is the default decision and the decision with all classes selected. `marked` is the last item ID marked
  for the owner on the display copy, absent when there is none. Neither changes stored items.
- `lock`, when specified, is the first round's `timeline_entries` reason once the next owner input has settled it.
  The Go fixture test does not assert omitted reasons. The [native manifest](../../../native/app-core/tests/background_fold_manifest.json)
  pins the names in order and fills only two unspecified locks from `TimelineEntries`: `unknown` for `open_question`
  (no paired receipt) and `pending` for `review_needs_owner` (the receipt confirms an owner decision).

The [Go reader](../../../server/internal/transcript/fold_background_fixtures_test.go) checks both fold modes,
`MarkFormalReplies` and the supplied locks. [Web](../../../web/src/lib/background-fold-cases.test.ts) checks
`projectChatLines` with the page verdict and separately checks failures without marks or verdicts. An unfinished
command with no recorded failure needs the hub's `unknown` lock; a raw Web read can still fold it.

[The native projection](../../../native/app-core/README.md#background-rounds-52221), a separately compiled C11
client, host JNI and the ArkTS host compare the full settled result. These are host replays, not production readers.
