# Port forwarding WebSocket half-close control frames (`persona-port-halfclose.1`)

Minimized cross-client fixtures for the directional write-EOF control protocol negotiated on
`GET /api/v1/machines/{mid}/ports/{port}/connect` (#9418, `docs/protocol/protocol.md`). Both the Go hub bridge
(`server/internal/hub/ports.go`, `server/internal/hub/port_halfclose_test.go`) and the Android forwarder
(`android/core/hub/src/main/kotlin/persona/core/hub/PortForwarder.kt`,
`android/core/hub/src/test/kotlin/persona/core/hub/PortForwarderTest.kt`) replay `control_frames.json` directly.
Future iOS `PortForwarder` adoption replays the same cases.

## Contract

- Subprotocol: `persona-port-halfclose.1` (clients offer `persona-port-halfclose.1, binary`).
- Data frames: WebSocket binary messages carry raw TCP payload bytes.
- Control frames: WebSocket text messages carry only the single-member JSON object `{"t":"eof"}` (canonical emitted
  form), encoded in at most `256` UTF-8 bytes:
  - Must be one JSON object with no trailing tokens.
  - Must contain exactly one member whose decoded key is literally `"t"` (case-sensitive; rejects `"T"`, extra fields,
    and duplicate keys).
  - The value must be a JSON string whose decoded value is literally `"eof"` (rejects internal spaces such as
    `"e of"`, uppercase `"EOF"`, numbers, booleans, arrays, objects, and `null`).
  - JSON structural whitespace (`0x20`, `0x09`, `0x0A`, `0x0D`) outside strings is allowed as long as the total UTF-8
    length does not exceed `256` bytes.
- Sequence / violation policy:
  - Receiving one valid `{"t":"eof"}` delivers directional write-EOF (`CloseWrite` / `Socket.shutdownOutput`) once.
  - Any invalid text frame, oversized text frame (`> 256` UTF-8 bytes), duplicate `{"t":"eof"}`, or binary data frame
    received after `{"t":"eof"}` is a protocol violation and aborts the connection immediately without blocking on a
    drain or close handshake.

Expected values in `control_frames.json` are authored directly from the protocol specification, never generated from
the implementation under test.
