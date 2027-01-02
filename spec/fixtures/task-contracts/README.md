# Task contract wire fixtures

Synthetic JSON wire samples for the Core Task contract (#19908) and the close-guard and still-running replies carried
alongside it (#25811). All timestamps, identifiers, repository paths, and run URLs in `wire.json` are synthetic.

## File and coverage

`wire.json` holds `{"cases": [...]}` with 21 cases. Each case names a `schema` and an `expected` object with
`{definition, value}`:

| Schema | Definition | Cases | What is pinned |
| --- | --- | --- | --- |
| [task-core.schema.json](../../../schema/wire/task-core.schema.json) | `TaskList` | 9 | Flat and multi-manager pages, planning fields (blockers, agents, thread, lineage), idle reasons (#24266), working and needs-you reasons (#38669), subtask `seen_at` and parent (#39005), `blocked_by` titles (#26743), empty last page, provenance and concern notes (#34278), and `high`/`normal`/`low`/omitted default priorities (#34745) |
| [task-core.schema.json](../../../schema/wire/task-core.schema.json) | `TaskPlannedRun` | 3 | Planned machine and runtime with model, with resolved preset and effort, and with no model |
| [task-core.schema.json](../../../schema/wire/task-core.schema.json) | `TaskWritten` | 1 | Committed scalar write receipt carrying priority and v2 scalar fields (#34745) |
| [task-core.schema.json](../../../schema/wire/task-core.schema.json) | `RolePipelineSummary` | 2 | Collaboration pipeline summaries in `blocked` and `receipt_missing` states |
| [task-wait.schema.json](../../../schema/wire/task-wait.schema.json) | `CoreTaskWait` | 2 | Scheduled wake with fallback deadline, and `usage_limit` wait start with scheduled wake |
| [task-external-run.schema.json](../../../schema/wire/task-external-run.schema.json) | `TaskExternalRun` | 1 | External run addressed within its source |
| [todo-view.schema.json](../../../schema/wire/todo-view.schema.json) | `TodoStillRunning` | 2 | Owner completion replies listing a running loop and all four kinds in order with `wake_at` (#25811) |
| [todo-view.schema.json](../../../schema/wire/todo-view.schema.json) | `TodoCloseGuard` | 1 | Completion blocker `outside_decision_pending` |

The schema index and generated wire type targets across Go, Swift, Kotlin, TypeScript, and ArkTS are listed in
[schema/wire/README.md](../../../schema/wire/README.md).

## Consumer scope

`wire.json` is scoped to **schema validation and Go wire round-trip tests**. Client apps consume the generated wire
types emitted from `schema/wire/`; no client test loads `spec/fixtures/task-contracts/wire.json` directly.

- Schema checker: `scripts/test/test_wire_schema.py` validates every case in `wire.json` against its target schema
  (`task-core.schema.json`, `task-wait.schema.json`, `task-external-run.schema.json`, and `todo-view.schema.json`).
- Go wire round-trip and pipeline projection test: `server/internal/assistantwire/task_contracts_gen_test.go`
  (`TestTaskContractSamplesRoundTrip` decodes with `DisallowUnknownFields`, checks JSON round-trip equality, and compares
  the two `RolePipelineSummary` samples against `rolepipeline.SummaryWithFacts`; `TestTaskContractEnumsPreserveUnknownValues`
  checks that unknown future enum values round-trip without being treated as valid).
- Definition lookup map (test-only): `server/internal/assistantwire/task_contracts_export_test.go`.

## Running

```sh
python3 -B scripts/test/test_wire_schema.py
cd server && go test -count=1 -run 'TestTaskContract' ./internal/assistantwire
```
