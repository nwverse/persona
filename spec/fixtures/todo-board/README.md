# To-do v2 read fixtures

Go, Web, and Android read the same `cases.json` (#18465). Each case captures the parts of the HTTP response the v2 consumers need.
Timestamps, identifiers and repository names are synthetic and fixed.

- `folded_goal` includes a goal, two direct children and one nested child. The manager supplies the display order and
  the goal's direct-child progress. Go builds the board from the projected rows and Web renders the same membership.
- `closed_history` contains the bounded list, a continuation page and the final eligible row. The complete board
  counts all three closed rows while the client walks the per-manager cursor.
- `merged_managers` supplies each manager's reply and the expected combined response. Each input board is also the
  expected value under `boards_by_manager`. Two repositories have pull request 123. The case also pins a decision
  group response and a signed count delta with its base revision.
- `future_enums` feeds a newer manager's enum values to both clients. Go preserves their strings and Web uses its
  existing fallback presentation. The schema checker validates current producer samples.
- `owner_attestation` pins an explicit owner deployment attestation recorded from an acceptance card (`input` is
  empty; `expected.owner_attestation` carries `decision_id`, `ask_id`, `option_label`, `why_owner`, `completion_mode`,
  `gate`, `delivery_prs`, `delivery_issues`, `pr_heads`, `repo_revision`, and `attested_at`).

The wire definitions are in [todo-board.schema.json](../../../schema/wire/todo-board.schema.json) and
[todo-wait.schema.json](../../../schema/wire/todo-wait.schema.json).

## Consumers and replay

- Go manager projection (`folded_goal`, `closed_history`): `server/internal/assistant/todo/readmodel/board_test.go`
  (`TestTodoBoardProjectionFixtures`)
  - Run: `cd server && go test -count=1 -run TestTodoBoardProjectionFixtures ./internal/assistant/todo/readmodel`
- Go hub merge and future-enum round-trip (`merged_managers`, `future_enums`):
  `server/internal/hub/routeowner/lists/todo_board_fixture_test.go` (`TestTodoBoardWireFixtures`)
  - Run: `cd server && go test -count=1 -run TestTodoBoardWireFixtures ./internal/hub/routeowner/lists`
- Web: `web/src/lib/todo-board-fixture.test.ts` loads `cases.json` directly and checks all five cases. It replays
  `folded_goal`, `closed_history`, `merged_managers`, and `future_enums` through Web production helpers; it validates
  `owner_attestation` as a wire field shape and type guard, because Web production code currently defines the
  `TodoOwnerAttestation` type in `web/src/lib/todo-board-wire.ts` without a separate runtime consumer.
  - Run: `cd web && npx vitest run src/lib/todo-board-fixture.test.ts`
- Android (`merged_managers` `expected.list`):
  - `android/core/domain/src/test/kotlin/persona/core/domain/tasks/TodoDueGroupsTest.kt`
    - Run: `cd android && ./gradlew :core:domain:testDebugUnitTest --tests 'persona.core.domain.tasks.TodoDueGroupsTest'`
  - `android/core/data/src/testDebug/kotlin/persona/core/data/BotsCardsDueProjectionTest.kt`
    - Run: `cd android && ./gradlew :core:data:testDebugUnitTest --tests 'persona.core.data.BotsCardsDueProjectionTest'`

No Apple or HarmonyOS test currently loads `spec/fixtures/todo-board/cases.json` directly; those clients consume the
generated wire types from `schema/wire/todo-board.schema.json` (`apple/Packages/PersonaWire/Sources/PersonaWire/TodoBoardWire.swift`
and `harmony/entry/src/main/ets/models/TodoBoardWire.ets`).
