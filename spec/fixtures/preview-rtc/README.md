# Remote browser preview WebRTC signaling (`preview_webrtc_v1`)

Shared cases for the remote browser preview's WebRTC signaling contract and fallback state machine (RFC #51948,
Track B, slice B2.1). The Go hub package `server/internal/hub/previeworigin` replays every file here:
`rtc_rolling_test.go` loads `signaling.json`, `fsm-cases.json` and `rolling-upgrade.json` and asserts the expected
values, alongside the `rapid` property tests and route authorization tests in `rtc_fsm_test.go` and
`rtc_signal_test.go`.

- `signaling.json`: versioned, strictly additive signaling envelopes (offer, answer, trickle ICE candidate and
  degrade) bound to a preview session and tab with a positive monotonic `(epoch, generation)` pair. Invalid shapes
  fail closed with the listed error substring; unknown future fields stay readable.
- `fsm-cases.json`: deterministic transitions of the reference transport/fallback state machine (`idle`/`connecting`
  -> `webrtc` -> `degraded_cdp`/`closed`), the bounded ICE/connect timeout, monotonic degradation, stale-generation
  rejection, idempotent close and capability-absent fallback to the Phase 1 CDP stream. In B2.1 the machine is the
  property-tested reference model; Hub runtime wiring lands in a later slice.
- `rolling-upgrade.json`: `New Hub + Old Node` and `Old Hub + New Node` transport negotiation. The capability
  `preview_webrtc_v1` is additive and optional and is not in the default node `Announced` list until the B2.2
  handler ships; the cases construct capability lists explicitly. A node without it is never called and stays on
  CDP without an error, and an old hub has no signaling route so a node stays on CDP.

Expected values are authored here, never generated from the implementation under test (#51948).
