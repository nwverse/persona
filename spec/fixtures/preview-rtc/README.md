# Remote browser preview WebRTC signaling (`preview_webrtc_v1`)

Shared cases for the remote browser preview's WebRTC signaling contract, fallback state machine and DataChannel
input bridge (RFC #51948, Track B, slices B2.1 and B2.2). The Go hub package `server/internal/hub/previeworigin`
replays `signaling.json`, `fsm-cases.json` and `rolling-upgrade.json` through `rtc_rolling_test.go`, alongside the
property and route authorization tests in `rtc_fsm_test.go` and `rtc_signal_test.go`. The Go node module
`server/internal/modules/screen-share/nodescreen` replays `signaling.json` and `fsm-cases.json` against its peer
validation and state machine, and replays `datachannel.json` against its DataChannel decoder and bridge dispatch.
The Go contracts package `server/internal/proto` replays `machine-projection.json` for `Machine.preview_webrtc`
marshal and unmarshal behavior, and the Go composition root `server/internal/hubcli` replays it against the live
module-gated capability projection.

- `signaling.json`: versioned, strictly additive signaling envelopes (offer, answer, trickle ICE candidate and
  degrade) bound to a preview session and tab with a positive monotonic `(epoch, generation)` pair. Invalid shapes
  fail closed with the listed error substring; unknown future fields stay readable.
- `fsm-cases.json`: deterministic transitions of the transport/fallback state machine (`idle`/`connecting` ->
  `webrtc` -> `degraded_cdp`/`closed`), the bounded connect timeout, monotonic degradation, stale-generation
  rejection, idempotent close and capability-absent fallback to the Phase 1 CDP stream. The hub keeps the reference
  model; the node peer enforces the same transitions at runtime.
- `rolling-upgrade.json`: `New Hub + Old Node` and `Old Hub + New Node` transport negotiation. The capability
  `preview_webrtc_v1` is additive, optional and never in the static node `Announced` list: a node announces it in
  `node.info` dynamically only while the screen-share module is active and its media service implements the node's
  signaling port. The cases construct capability lists explicitly. A node without it is never called and stays on
  CDP without an error, and an old hub has no signaling route so a node stays on CDP.
- `datachannel.json`: version 1 DataChannel input/control events on the `input` and `control` channels covering all
  15 event kinds (mouse, wheel, key, text, cmd, nav, reload, back, forward, select_choose, select_close, dialog,
  resize, degrade, heartbeat), the 65536-byte message bound and fail-closed rejection cases. Valid cases also round
  trip through the versioned binary frame (`version=1`, one-byte kind tag, big-endian uint32 payload length, JSON
  payload).
- `machine-projection.json`: minimized `Machine.preview_webrtc` projections for a legacy manager without the
  modules marker, a manager whose live screen-share module is off, and a manager whose live screen-share module is
  on. The node advertises `preview_webrtc_v1` at protocol 1 in each case. `wire` fixes the JSON emitted for
  `preview_webrtc`: present as `true` when projected on and omitted when projected off.

Expected values are authored here, never generated from the implementation under test (#51948).
