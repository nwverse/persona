package nodescreen

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// The remote browser preview DataChannel protocol (RFC #51948 Track B, slice B2.2). The node accepts two ordered
// DataChannels from the viewer peer: "input" for pointer/key/text events and "control" for navigation, viewport,
// select/dialog and transport control events. Messages may be JSON text frames (same schema as the preview stream's
// web-to-node messages) or versioned binary frames carrying the same typed JSON payload. Every frame is bounded and
// validated before it reaches PreviewInputBridge; unknown channels, unknown event kinds, oversized payloads and
// malformed kind-specific fields fail closed and are never delivered to a preview tab.

const (
	rtcDataChannelInput   = "input"
	rtcDataChannelControl = "control"

	// rtcMaxDataChannelMessage bounds one text or binary DataChannel message in either direction.
	rtcMaxDataChannelMessage = 64 << 10
	rtcMaxEventTextBytes     = 16 << 10
	rtcMaxEventURLBytes      = 4096
	rtcMaxEventKeyBytes      = 64
	rtcMaxEventDetailBytes   = 512
	rtcMaxSelectIndex        = 1_000_000
	rtcMaxResizeSide         = 16384
	rtcMaxResizeDPR          = 8
	rtcMaxMods               = 15
	rtcMaxButtons            = 31
	rtcMaxClicks             = 10

	rtcBinaryFrameVersion = 1
	rtcBinaryFrameHeader  = 6
)

// Binary frame type tags. A frame is [version=1][tag][payload length uint32 big-endian][JSON payload]; the tag
// must match the decoded event Kind so a tagged frame cannot smuggle a different event type.
const (
	rtcFrameTagMouse byte = 1 + iota
	rtcFrameTagWheel
	rtcFrameTagKey
	rtcFrameTagText
	rtcFrameTagCmd
	rtcFrameTagNav
	rtcFrameTagReload
	rtcFrameTagBack
	rtcFrameTagForward
	rtcFrameTagSelectChoose
	rtcFrameTagSelectClose
	rtcFrameTagDialog
	rtcFrameTagResize
	rtcFrameTagDegrade
	rtcFrameTagHeartbeat
)

// decodeRTCDataChannelMessage validates one DataChannel message of channel and decodes it into a typed event.
// isText selects the JSON text framing; binary messages use the versioned binary frame. Unknown channels and
// oversized messages fail closed before any parsing.
func decodeRTCDataChannelMessage(channel string, isText bool, data []byte) (nodeproto.PreviewInputEvent, error) {
	if channel != rtcDataChannelInput && channel != rtcDataChannelControl {
		return nodeproto.PreviewInputEvent{}, fmt.Errorf("unsupported data channel %q", channel)
	}
	if len(data) == 0 {
		return nodeproto.PreviewInputEvent{}, errors.New("empty data channel message")
	}
	if len(data) > rtcMaxDataChannelMessage {
		return nodeproto.PreviewInputEvent{}, fmt.Errorf("data channel message is too large: %d bytes", len(data))
	}
	if isText {
		if !utf8.Valid(data) {
			return nodeproto.PreviewInputEvent{}, errors.New("data channel message is not valid UTF-8")
		}
		if strings.TrimSpace(string(data)) == "" {
			return nodeproto.PreviewInputEvent{}, errors.New("empty data channel message")
		}
		return decodeRTCDataChannelJSON(data)
	}
	return decodeRTCDataChannelBinary(data)
}

// decodeRTCDataChannelJSON decodes a JSON text frame into one typed event and validates it.
func decodeRTCDataChannelJSON(data []byte) (nodeproto.PreviewInputEvent, error) {
	var ev nodeproto.PreviewInputEvent
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&ev); err != nil {
		return nodeproto.PreviewInputEvent{}, errors.New("invalid data channel JSON")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nodeproto.PreviewInputEvent{}, errors.New("invalid data channel JSON")
	}
	if err := validatePreviewInputEvent(ev); err != nil {
		return nodeproto.PreviewInputEvent{}, err
	}
	return ev, nil
}

// decodeRTCDataChannelBinary decodes one versioned binary frame into its typed event and validates it.
func decodeRTCDataChannelBinary(data []byte) (nodeproto.PreviewInputEvent, error) {
	if len(data) < rtcBinaryFrameHeader {
		return nodeproto.PreviewInputEvent{}, errors.New("truncated data channel frame")
	}
	if data[0] != rtcBinaryFrameVersion {
		return nodeproto.PreviewInputEvent{}, fmt.Errorf("unsupported data channel frame version %d", data[0])
	}
	kind, ok := rtcEventKindForTag(data[1])
	if !ok {
		return nodeproto.PreviewInputEvent{}, fmt.Errorf("unknown data channel frame tag %d", data[1])
	}
	n := binary.BigEndian.Uint32(data[2:6])
	if n == 0 {
		return nodeproto.PreviewInputEvent{}, errors.New("empty data channel message")
	}
	if int(n) != len(data)-rtcBinaryFrameHeader {
		return nodeproto.PreviewInputEvent{}, errors.New("invalid data channel frame length")
	}
	if len(data[rtcBinaryFrameHeader:]) > rtcMaxDataChannelMessage-rtcBinaryFrameHeader {
		return nodeproto.PreviewInputEvent{}, fmt.Errorf("data channel message is too large: %d bytes", len(data))
	}
	ev, err := decodeRTCDataChannelJSON(data[rtcBinaryFrameHeader:])
	if err != nil {
		return nodeproto.PreviewInputEvent{}, err
	}
	if ev.Kind != kind {
		return nodeproto.PreviewInputEvent{}, errors.New("data channel frame tag does not match event")
	}
	return ev, nil
}

// encodeRTCDataChannelBinary builds the versioned binary frame for one validated event. It is the inverse of
// decodeRTCDataChannelBinary and is used by tests and by any future binary control reply.
func encodeRTCDataChannelBinary(ev nodeproto.PreviewInputEvent) ([]byte, error) {
	if err := validatePreviewInputEvent(ev); err != nil {
		return nil, err
	}
	tag, ok := rtcEventTagForKind(ev.Kind)
	if !ok {
		return nil, fmt.Errorf("unknown data channel event %q", ev.Kind)
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return nil, errors.New("could not encode data channel event")
	}
	if rtcBinaryFrameHeader+len(payload) > rtcMaxDataChannelMessage {
		return nil, fmt.Errorf("data channel message is too large: %d bytes", rtcBinaryFrameHeader+len(payload))
	}
	out := make([]byte, rtcBinaryFrameHeader+len(payload))
	out[0] = rtcBinaryFrameVersion
	out[1] = tag
	binary.BigEndian.PutUint32(out[2:6], uint32(len(payload)))
	copy(out[rtcBinaryFrameHeader:], payload)
	return out, nil
}

// dispatchRTCDataChannelEvent hands one validated event to the node core's preview tab bridge. The bridge is the
// only delivery path: the module never imports preview/local and never touches a preview tab directly.
func dispatchRTCDataChannelEvent(bridge screenport.PreviewInputBridge, session, tab string, ev nodeproto.PreviewInputEvent) error {
	if bridge == nil {
		return errors.New("preview input bridge is unavailable")
	}
	return bridge.DeliverPreviewInput(session, tab, ev)
}

// validatePreviewInputEvent fails closed on any unknown kind or invalid kind-specific field.
func validatePreviewInputEvent(ev nodeproto.PreviewInputEvent) error {
	switch ev.Kind {
	case "mouse":
		if ev.Type != "down" && ev.Type != "up" && ev.Type != "move" {
			return fmt.Errorf("mouse type %q is not down, up or move", ev.Type)
		}
		if !finiteFloat(ev.X) || !finiteFloat(ev.Y) {
			return errors.New("mouse coordinates must be finite")
		}
		if !validMouseButton(ev.Button) {
			return fmt.Errorf("mouse button %q is not supported", ev.Button)
		}
		if ev.Buttons < 0 || ev.Buttons > rtcMaxButtons {
			return errors.New("mouse buttons is out of range")
		}
		if ev.Clicks < 0 || ev.Clicks > rtcMaxClicks {
			return errors.New("mouse clicks is out of range")
		}
		if ev.Mods < 0 || ev.Mods > rtcMaxMods {
			return errors.New("mouse mods is out of range")
		}
	case "wheel":
		if !finiteFloat(ev.X) || !finiteFloat(ev.Y) || !finiteFloat(ev.DX) || !finiteFloat(ev.DY) {
			return errors.New("wheel coordinates and deltas must be finite")
		}
		if math.Abs(ev.DX) > 1e6 || math.Abs(ev.DY) > 1e6 {
			return errors.New("wheel delta is out of range")
		}
		if ev.Mods < 0 || ev.Mods > rtcMaxMods {
			return errors.New("wheel mods is out of range")
		}
	case "key":
		if ev.Type != "down" && ev.Type != "up" {
			return fmt.Errorf("key type %q is not down or up", ev.Type)
		}
		if len(ev.Key) > rtcMaxEventKeyBytes || len(ev.Code) > rtcMaxEventKeyBytes {
			return errors.New("key or code is too large")
		}
		if !utf8.ValidString(ev.Key) || !utf8.ValidString(ev.Code) {
			return errors.New("key or code is not valid UTF-8")
		}
		if ev.Key == "" && ev.Code == "" && ev.KeyCode == 0 {
			return errors.New("key event needs key, code or key_code")
		}
		if ev.KeyCode < 0 || ev.KeyCode > 0xFFFF {
			return errors.New("key_code is out of range")
		}
		if ev.Location < 0 || ev.Location > 7 {
			return errors.New("key location is out of range")
		}
		if ev.Mods < 0 || ev.Mods > rtcMaxMods {
			return errors.New("key mods is out of range")
		}
		if err := validateBoundedText("key text", ev.Text, rtcMaxEventTextBytes, true); err != nil {
			return err
		}
	case "text":
		if ev.Text == "" {
			return errors.New("text event needs text")
		}
		if err := validateBoundedText("text", ev.Text, rtcMaxEventTextBytes, false); err != nil {
			return err
		}
	case "cmd":
		switch ev.Name {
		case "selectAll", "undo", "redo", "delete", "copy", "cut":
		default:
			return fmt.Errorf("unknown edit command %q", ev.Name)
		}
	case "nav":
		if ev.URL == "" {
			return errors.New("nav needs url")
		}
		if len(ev.URL) > rtcMaxEventURLBytes {
			return errors.New("nav url is too large")
		}
		if !printableUTF8(ev.URL) {
			return errors.New("nav url contains a control character")
		}
	case "reload", "back", "forward":
	case "select_choose":
		if ev.ID == 0 {
			return errors.New("select_choose needs id")
		}
		if ev.Index == nil {
			return errors.New("select_choose needs index")
		}
		if *ev.Index < 0 || *ev.Index > rtcMaxSelectIndex {
			return errors.New("select_choose index is out of range")
		}
	case "select_close":
		if ev.ID == 0 {
			return errors.New("select_close needs id")
		}
	case "dialog":
		if err := validateBoundedText("dialog text", ev.Text, rtcMaxEventTextBytes, true); err != nil {
			return err
		}
	case "resize":
		if ev.W <= 0 || ev.W > rtcMaxResizeSide || ev.H <= 0 || ev.H > rtcMaxResizeSide {
			return errors.New("resize dimensions are out of range")
		}
		if !finiteFloat(ev.DPR) || ev.DPR < 0 || ev.DPR > rtcMaxResizeDPR {
			return errors.New("resize dpr is out of range")
		}
	case "degrade":
		if !validPreviewRTCFallbackReason(ev.Reason) {
			return fmt.Errorf("unknown fallback reason %q", ev.Reason)
		}
		if len(ev.Detail) > rtcMaxEventDetailBytes {
			return errors.New("degrade detail is too large")
		}
		if !utf8.ValidString(ev.Detail) {
			return errors.New("degrade detail is not valid UTF-8")
		}
	case "heartbeat":
	default:
		return fmt.Errorf("unknown data channel event %q", ev.Kind)
	}
	return nil
}

func finiteFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func validMouseButton(button string) bool {
	switch button {
	case "", "none", "left", "middle", "right", "back", "forward":
		return true
	}
	return false
}

func validateBoundedText(what, value string, maxBytes int, allowEmpty bool) error {
	if !allowEmpty && value == "" {
		return errors.New(what + " is empty")
	}
	if len(value) > maxBytes {
		return errors.New(what + " is too large")
	}
	if !utf8.ValidString(value) {
		return errors.New(what + " is not valid UTF-8")
	}
	return nil
}

func printableUTF8(value string) bool {
	if !utf8.ValidString(value) {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] == 0x7f {
			return false
		}
	}
	return true
}

func validPreviewRTCFallbackReason(reason string) bool {
	switch reason {
	case nodeproto.PreviewRTCFallbackCapabilityAbsent, nodeproto.PreviewRTCFallbackICETimeout,
		nodeproto.PreviewRTCFallbackError, nodeproto.PreviewRTCFallbackUnsupported:
		return true
	}
	return false
}

func rtcEventTagForKind(kind nodeproto.PreviewInputEventKind) (byte, bool) {
	switch kind {
	case "mouse":
		return rtcFrameTagMouse, true
	case "wheel":
		return rtcFrameTagWheel, true
	case "key":
		return rtcFrameTagKey, true
	case "text":
		return rtcFrameTagText, true
	case "cmd":
		return rtcFrameTagCmd, true
	case "nav":
		return rtcFrameTagNav, true
	case "reload":
		return rtcFrameTagReload, true
	case "back":
		return rtcFrameTagBack, true
	case "forward":
		return rtcFrameTagForward, true
	case "select_choose":
		return rtcFrameTagSelectChoose, true
	case "select_close":
		return rtcFrameTagSelectClose, true
	case "dialog":
		return rtcFrameTagDialog, true
	case "resize":
		return rtcFrameTagResize, true
	case "degrade":
		return rtcFrameTagDegrade, true
	case "heartbeat":
		return rtcFrameTagHeartbeat, true
	}
	return 0, false
}

func rtcEventKindForTag(tag byte) (nodeproto.PreviewInputEventKind, bool) {
	switch tag {
	case rtcFrameTagMouse:
		return "mouse", true
	case rtcFrameTagWheel:
		return "wheel", true
	case rtcFrameTagKey:
		return "key", true
	case rtcFrameTagText:
		return "text", true
	case rtcFrameTagCmd:
		return "cmd", true
	case rtcFrameTagNav:
		return "nav", true
	case rtcFrameTagReload:
		return "reload", true
	case rtcFrameTagBack:
		return "back", true
	case rtcFrameTagForward:
		return "forward", true
	case rtcFrameTagSelectChoose:
		return "select_choose", true
	case rtcFrameTagSelectClose:
		return "select_close", true
	case rtcFrameTagDialog:
		return "dialog", true
	case rtcFrameTagResize:
		return "resize", true
	case rtcFrameTagDegrade:
		return "degrade", true
	case rtcFrameTagHeartbeat:
		return "heartbeat", true
	}
	return "", false
}
