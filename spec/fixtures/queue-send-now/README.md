# Send now on a queued message

Codex takes Send now only for the queue the owner was looking at. The node names that queue in
`capabilities.queue_revision` and a client returns the name as `expected_queue_revision`. The words alone are not
enough: another message can read the same. These cases pin what each client shows, offers and asks for.

| Rule | Cases |
| --- | --- |
| Send now returns the name of the queue on screen. | `the_main_assistant_on_codex_names_the_queue_it_shows`, `a_codex_agent_names_the_queue_it_shows` |
| A list summary (a row with `waiting`) leaves `queued` out but names the queue that waits now. A client that keeps the queue it read before keeps the name it came with. Otherwise Send now would vouch for a message nobody has seen. | `a_summary_does_not_rename_the_queue_it_leaves_out`, `the_next_full_row_brings_its_own_name` |
| A queue the node could not read (`queue_unverified`) is shown but not offered. It is offered again once the node names the same queue, or with the next full row. | `a_queue_that_could_not_be_read_is_not_offered`, `a_summary_that_could_not_read_the_queue_withdraws_the_offer`, `the_same_queue_read_again_is_offered_again`, `another_queue_read_after_a_failure_waits_for_its_full_row` |
| Without a name the request stays the one older nodes and other agents know: no body. | `an_older_node_gets_the_request_it_knows`, `claude_in_a_terminal_names_no_queue`, `an_empty_name_is_no_name`, `a_name_that_cannot_be_read_does_not_lose_the_row` |

- Structure: `{"version": 1, "cases": [...]}`. `input.rows` are the hub's wire rows of one session in the order they
  arrive. `expected.shows` is the queue on screen after the last one and `expected.offered` says whether Send now is
  there. `expected.request` is the JSON body of `POST /api/v1/sessions/{machine}/{session}/queue/send-now`, `null` for no body, and absent where nothing is
  offered.
- Replayed by: Android (`QueueSendNowFixtureTest` in `core:hub` for what the session list keeps and asks,
  `QueueSendNowOfferTest` in `feature:chat` for what the open chat offers), Apple
  (`PersonaTests/QueueSendNowTests.swift`) and HarmonyOS (`harmony/tests/queue-send-now-revision.test.mjs`). HarmonyOS
  and PICO Space Pro read full rows only: HarmonyOS replays the cases without a summary, and Space Pro has its own test,
  `sendNowNamesTheDrawnQueue` in `SpaceProWave39TranscriptMutationsTest`.
- The node's side of the same rule is `TestCodexQueueSendNowRejectsAReplacedHead` in
  `server/internal/node/integration/sessionops`.
