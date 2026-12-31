package nodescreen

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

type rtcTestBridge struct {
	mu         sync.Mutex
	tabs       map[rtcPeerKey]bool
	closers    map[rtcPeerKey]map[uint64]func()
	nextCloser uint64
	delivered  []nodeproto.PreviewInputEvent
	deliverErr error
	bindErr    error
}

func newRTCTestBridge(keys ...rtcPeerKey) *rtcTestBridge {
	b := &rtcTestBridge{
		tabs:    map[rtcPeerKey]bool{},
		closers: map[rtcPeerKey]map[uint64]func(){},
	}
	for _, k := range keys {
		b.tabs[k] = true
	}
	return b
}

func (b *rtcTestBridge) DeliverPreviewInput(session, tab string, ev nodeproto.PreviewInputEvent) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.deliverErr != nil {
		return b.deliverErr
	}
	if !b.tabs[rtcPeerKey{session: session, tab: tab}] {
		return errors.New("preview tab is not active")
	}
	b.delivered = append(b.delivered, ev)
	return nil
}

func (b *rtcTestBridge) BindPreviewRTCPeer(session, tab string, close func()) (func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bindErr != nil {
		return nil, b.bindErr
	}
	key := rtcPeerKey{session: session, tab: tab}
	if !b.tabs[key] {
		return nil, errors.New("preview tab is not active")
	}
	b.nextCloser++
	id := b.nextCloser
	if b.closers[key] == nil {
		b.closers[key] = map[uint64]func(){}
	}
	b.closers[key][id] = close
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if m := b.closers[key]; m != nil {
			delete(m, id)
		}
	}, nil
}

func (b *rtcTestBridge) HasPreviewTab(session, tab string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tabs[rtcPeerKey{session: session, tab: tab}]
}

func (b *rtcTestBridge) closeTab(session, tab string) {
	key := rtcPeerKey{session: session, tab: tab}
	b.mu.Lock()
	delete(b.tabs, key)
	closers := b.closers[key]
	delete(b.closers, key)
	b.mu.Unlock()
	for _, close := range closers {
		close()
	}
}

func (b *rtcTestBridge) boundCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, m := range b.closers {
		n += len(m)
	}
	return n
}

func (b *rtcTestBridge) deliveredEvents() []nodeproto.PreviewInputEvent {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]nodeproto.PreviewInputEvent(nil), b.delivered...)
}

func TestRTCDataChannelFixtureReplay(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "spec", "fixtures", "preview-rtc", "datachannel.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version         int `json:"version"`
		MaxMessageBytes int `json:"max_message_bytes"`
		Cases           []struct {
			Name    string          `json:"name"`
			Valid   bool            `json:"valid"`
			Error   string          `json:"error"`
			Channel string          `json:"channel"`
			Payload json.RawMessage `json:"payload"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("datachannel fixture version %d with %d cases", fixture.Version, len(fixture.Cases))
	}
	if fixture.MaxMessageBytes != rtcMaxDataChannelMessage {
		t.Fatalf("fixture max_message_bytes = %d, want %d", fixture.MaxMessageBytes, rtcMaxDataChannelMessage)
	}
	validKinds := map[nodeproto.PreviewInputEventKind]bool{}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			channel := tc.Channel
			if channel == "" {
				channel = rtcDataChannelInput
			}
			ev, err := decodeRTCDataChannelMessage(channel, true, tc.Payload)
			if tc.Valid {
				if err != nil {
					t.Fatalf("valid fixture rejected: %v", err)
				}
				validKinds[ev.Kind] = true
				// The same event round-trips through the versioned binary framing.
				frame, err := encodeRTCDataChannelBinary(ev)
				if err != nil {
					t.Fatalf("encode binary: %v", err)
				}
				got, err := decodeRTCDataChannelMessage(channel, false, frame)
				if err != nil {
					t.Fatalf("decode binary: %v", err)
				}
				if !sameRTCInputEvent(got, ev) {
					t.Fatalf("binary round trip = %+v, want %+v", got, ev)
				}
				return
			}
			if err == nil {
				t.Fatalf("invalid fixture accepted: %+v", ev)
			}
			if tc.Error == "" || !strings.Contains(err.Error(), tc.Error) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.Error)
			}
		})
	}
	for _, kind := range []nodeproto.PreviewInputEventKind{"mouse", "wheel", "key", "text", "cmd", "nav", "reload", "back", "forward",
		"select_choose", "select_close", "dialog", "resize", "degrade", "heartbeat"} {
		if !validKinds[kind] {
			t.Errorf("datachannel fixture has no valid case for %q", kind)
		}
	}
}

// sameRTCInputEvent compares decoded events including the optional index pointer by value.
func sameRTCInputEvent(a, b nodeproto.PreviewInputEvent) bool {
	aIndex, bIndex := a.Index, b.Index
	a.Index, b.Index = nil, nil
	if a != b {
		return false
	}
	if aIndex == nil || bIndex == nil {
		return aIndex == nil && bIndex == nil
	}
	return *aIndex == *bIndex
}

func TestRTCDataChannelFailsClosedOnBadFrames(t *testing.T) {
	valid := []byte(`{"t":"mouse","type":"move","x":1,"y":2}`)
	textFrame := []byte(`{"t":"text","text":"x"}`)
	for _, tc := range []struct {
		name    string
		channel string
		isText  bool
		data    []byte
		want    string
	}{
		{"unknown channel", "media", true, valid, "unsupported data channel"},
		{"empty text", rtcDataChannelInput, true, nil, "empty data channel message"},
		{"whitespace text", rtcDataChannelInput, true, []byte("  \n"), "empty data channel message"},
		{"invalid utf8", rtcDataChannelInput, true, []byte{0xff, 0xfe}, "not valid UTF-8"},
		{"invalid json", rtcDataChannelInput, true, []byte("{"), "invalid data channel JSON"},
		{"trailing json", rtcDataChannelInput, true, []byte(`{"t":"reload"}{"t":"reload"}`), "invalid data channel JSON"},
		{"null json", rtcDataChannelInput, true, []byte("null"), "unknown data channel event"},
		{"oversized text", rtcDataChannelInput, true, []byte(`{"t":"text","text":"` + strings.Repeat("a", rtcMaxDataChannelMessage) + `"}`), "too large"},
		{"oversized text field", rtcDataChannelInput, true, []byte(`{"t":"text","text":"` + strings.Repeat("a", rtcMaxEventTextBytes+1) + `"}`), "text is too large"},
		{"empty binary", rtcDataChannelInput, false, nil, "empty data channel message"},
		{"truncated binary", rtcDataChannelInput, false, []byte{1, rtcFrameTagMouse}, "truncated data channel frame"},
		{"binary wrong version", rtcDataChannelInput, false, []byte{2, rtcFrameTagMouse, 0, 0, 0, 1, '{'}, "unsupported data channel frame version"},
		{"binary unknown tag", rtcDataChannelInput, false, []byte{1, 99, 0, 0, 0, 1, '{'}, "unknown data channel frame tag"},
		{"binary zero length", rtcDataChannelInput, false, []byte{1, rtcFrameTagMouse, 0, 0, 0, 0}, "empty data channel message"},
		{"binary length mismatch", rtcDataChannelInput, false, []byte{1, rtcFrameTagMouse, 0, 0, 0, 5, '{'}, "invalid data channel frame length"},
		{"binary tag mismatch", rtcDataChannelInput, false, append([]byte{1, rtcFrameTagMouse, 0, 0, 0, byte(len(textFrame))}, textFrame...), "frame tag does not match event"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeRTCDataChannelMessage(tc.channel, tc.isText, tc.data); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}

	// The binary length field is big-endian and rejects an oversized frame even when the declared length matches.
	big := make([]byte, rtcMaxDataChannelMessage+1)
	big[0], big[1] = rtcBinaryFrameVersion, rtcFrameTagText
	binary.BigEndian.PutUint32(big[2:6], uint32(len(big)-rtcBinaryFrameHeader))
	if _, err := decodeRTCDataChannelMessage(rtcDataChannelInput, false, big); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized binary error = %v", err)
	}
}

func TestRTCDataChannelValidationBoundsAndForwardFields(t *testing.T) {
	// Additive unknown JSON fields stay readable for rolling upgrades.
	ev, err := decodeRTCDataChannelMessage(rtcDataChannelInput, true, []byte(`{"t":"reload","future_field":{"ok":true}}`))
	if err != nil || ev.Kind != "reload" {
		t.Fatalf("forward field reload = %+v, %v", ev, err)
	}
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"mouse buttons", `{"t":"mouse","type":"down","x":1,"y":2,"buttons":99}`, "mouse buttons is out of range"},
		{"mouse clicks", `{"t":"mouse","type":"down","x":1,"y":2,"clicks":99}`, "mouse clicks is out of range"},
		{"mouse mods", `{"t":"mouse","type":"down","x":1,"y":2,"mods":99}`, "mouse mods is out of range"},
		{"wheel delta", `{"t":"wheel","x":1,"y":2,"dx":1e9}`, "wheel delta is out of range"},
		{"key type", `{"t":"key","type":"press","key":"a"}`, "key type"},
		{"key missing", `{"t":"key","type":"down"}`, "key event needs key"},
		{"key code range", `{"t":"key","type":"down","key":"a","key_code":70000}`, "key_code is out of range"},
		{"key location", `{"t":"key","type":"down","key":"a","location":9}`, "key location is out of range"},
		{"key text large", `{"t":"key","type":"down","key":"a","text":"` + strings.Repeat("a", rtcMaxEventTextBytes+1) + `"}`, "key text is too large"},
		{"nav large", `{"t":"nav","url":"` + strings.Repeat("a", rtcMaxEventURLBytes+1) + `"}`, "nav url is too large"},
		{"dialog text large", `{"t":"dialog","text":"` + strings.Repeat("a", rtcMaxEventTextBytes+1) + `"}`, "dialog text is too large"},
		{"resize large", `{"t":"resize","w":99999,"h":600}`, "resize dimensions are out of range"},
		{"resize dpr", `{"t":"resize","w":500,"h":600,"dpr":99}`, "resize dpr is out of range"},
		{"degrade detail large", `{"t":"degrade","reason":"error","detail":"` + strings.Repeat("a", rtcMaxEventDetailBytes+1) + `"}`, "degrade detail is too large"},
		{"degrade missing reason", `{"t":"degrade"}`, "unknown fallback reason"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeRTCDataChannelMessage(rtcDataChannelControl, true, []byte(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestRTCDataChannelDispatch(t *testing.T) {
	ev := nodeproto.PreviewInputEvent{Kind: "text", Text: "hi"}
	if err := dispatchRTCDataChannelEvent(nil, "v1", "tab-1", ev); err == nil {
		t.Fatal("nil bridge accepted an event")
	}
	bridge := newRTCTestBridge(rtcPeerKey{session: "v1", tab: "tab-1"})
	if err := dispatchRTCDataChannelEvent(bridge, "v1", "tab-1", ev); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if got := bridge.deliveredEvents(); len(got) != 1 || got[0].Text != "hi" {
		t.Fatalf("delivered = %+v", got)
	}
	if err := dispatchRTCDataChannelEvent(bridge, "v1", "missing", ev); err == nil {
		t.Fatal("dispatch to missing tab succeeded")
	}
	bridge.mu.Lock()
	bridge.deliverErr = errors.New("closed")
	bridge.mu.Unlock()
	if err := dispatchRTCDataChannelEvent(bridge, "v1", "tab-1", ev); err == nil {
		t.Fatal("dispatch did not propagate bridge error")
	}
}

func TestRTCDataChannelBinaryFrameMatchesText(t *testing.T) {
	ev := nodeproto.PreviewInputEvent{Kind: "wheel", X: 3, Y: 4, DX: 1, DY: -2, Mods: 2}
	frame, err := encodeRTCDataChannelBinary(ev)
	if err != nil {
		t.Fatal(err)
	}
	if len(frame) < rtcBinaryFrameHeader || frame[0] != rtcBinaryFrameVersion || frame[1] != rtcFrameTagWheel {
		t.Fatalf("frame header = %x", frame[:min(len(frame), rtcBinaryFrameHeader)])
	}
	got, err := decodeRTCDataChannelMessage(rtcDataChannelControl, false, frame)
	if err != nil {
		t.Fatal(err)
	}
	if got != ev {
		t.Fatalf("decoded = %+v, want %+v", got, ev)
	}
	if _, err := encodeRTCDataChannelBinary(nodeproto.PreviewInputEvent{Kind: "unknown"}); err == nil {
		t.Fatal("encoded unknown event")
	}
}
