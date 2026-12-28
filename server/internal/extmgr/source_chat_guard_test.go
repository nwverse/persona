package extmgr

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// putChannelAnchor seeds the persisted channel anchor the guard reads.
func putChannelAnchor(t *testing.T, ms *memStore, machine, session, chatID string, previous ...map[string]any) {
	t.Helper()
	entry := map[string]any{
		"contribution": "larkx",
		"chat_id":      chatID,
		"reply_to":     "msg-1",
		"sequence":     57,
	}
	if len(previous) > 0 {
		entry["previous"] = previous
	}
	state := map[string]any{"channel_anchor": map[string]any{machine + "/" + session: entry}}
	if err := ms.PutSetting(context.Background(), channelsStateKey, state); err != nil {
		t.Fatal(err)
	}
}

func resultText(res proto.ToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

func TestCallConnectorGuardNeverOpensCardForText(t *testing.T) {
	ms := newMemStore()
	putChannelAnchor(t, ms, "box", "sess-card", "chat-card")
	cards := 0
	h := &Manager{
		store: ms,
		opts: Options{Ask: func(context.Context, proto.Interaction) (proto.Resolution, error) {
			cards++
			allow := false
			return proto.Resolution{Allow: &allow}, nil
		}},
	}
	res := h.callConnector(context.Background(), asker{machine: "box", session: "sess-card"},
		"larkx_send", json.RawMessage(`{"chat":"chat-card","text":"dup"}`))
	if !res.IsError {
		t.Fatalf("guard result must be an error tool result, got %+v", res)
	}
	if cards != 0 {
		t.Fatalf("a phone approval was requested %d times despite the hard refusal", cards)
	}
	if got := resultText(res); !strings.Contains(got, "只传") && !strings.Contains(got, "image") {
		t.Fatalf("refusal must explain the media-only path: %q", got)
	}
}

type larkxMediaTestConnector struct {
	doArgs []json.RawMessage
}

func (*larkxMediaTestConnector) ID() string   { return "larkx" }
func (*larkxMediaTestConnector) Name() string { return "LarkX" }
func (*larkxMediaTestConnector) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities:  []connector.Capability{connector.CapStatus, connector.CapActions},
		ConfirmAlways: []string{"larkx_*"},
	}
}
func (*larkxMediaTestConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (*larkxMediaTestConnector) Actions() []proto.Tool {
	return []proto.Tool{{Name: "larkx_send"}, {Name: "larkx_send_dm"}}
}
func (*larkxMediaTestConnector) Describe(_ context.Context, name string, _ json.RawMessage) (connector.Action, string, error) {
	return connector.Action{Name: name, Visible: "chat"}, "send", nil
}
func (c *larkxMediaTestConnector) Do(_ context.Context, _ string, args json.RawMessage) (string, error) {
	c.doArgs = append(c.doArgs, args)
	return "ok", nil
}

// A textless media send passes the duplicate guard, backfills the source topic,
// and still goes through the normal prepared phone confirmation; approval
// applies the exact backfilled payload hash.
func TestCallConnectorGuardAllowsMediaAndOpensCard(t *testing.T) {
	h := newTestManager(t)
	ms := newMemStore()
	putChannelAnchor(t, ms, "box", "sess-card-media", "chat-card")
	h.store = ms
	h.connectors = h.newConnectors(nil)
	larkx := &larkxMediaTestConnector{}
	if err := h.addConnector(larkx); err != nil {
		t.Fatal(err)
	}

	var capturedIX proto.Interaction
	var capturedOp approval.Operation
	prepared := 0
	h.opts.AskPrepared = func(_ context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		prepared++
		capturedIX, capturedOp = ix, op
		return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
	}
	h.opts.Ask = func(context.Context, proto.Interaction) (proto.Resolution, error) {
		t.Fatal("Ask must not run when AskPrepared is wired")
		return proto.Resolution{}, nil
	}

	res := h.callConnector(context.Background(), asker{machine: "box", session: "sess-card-media"},
		"persona_tool_call", json.RawMessage(`{"name":"larkx_send","arguments":{"chat":"chat-card","image":"/tmp/a.png"}}`))
	if res.IsError {
		t.Fatalf("clarifying result expected, got error %+v", res)
	}
	if prepared != 1 {
		t.Fatalf("media-only send must reach the normal confirmation, prepared=%d", prepared)
	}
	if capturedIX.ToolName != "larkx_send" {
		t.Fatalf("fold envelope must resolve to the inner tool, got %q", capturedIX.ToolName)
	}
	var input struct {
		ReplyTo string `json:"reply_to"`
		Image   string `json:"image"`
	}
	if err := json.Unmarshal(capturedIX.ToolInput, &input); err != nil {
		t.Fatalf("card input not JSON: %v (%s)", err, capturedIX.ToolInput)
	}
	if input.ReplyTo != "msg-1" || input.Image != "/tmp/a.png" {
		t.Fatalf("card input must carry image and source reply_to, got %s", capturedIX.ToolInput)
	}

	allow := true
	if _, err := capturedOp.Apply(context.Background(), proto.Resolution{Allow: &allow}); err != nil {
		t.Fatalf("approved media send must apply, got %v", err)
	}
	if len(larkx.doArgs) != 1 {
		t.Fatalf("Do calls = %d, want 1", len(larkx.doArgs))
	}
	var sent struct {
		ReplyTo string `json:"reply_to"`
		Image   string `json:"image"`
	}
	if err := json.Unmarshal(larkx.doArgs[0], &sent); err != nil {
		t.Fatal(err)
	}
	if sent.ReplyTo != "msg-1" || sent.Image != "/tmp/a.png" {
		t.Fatalf("connector received %s", larkx.doArgs[0])
	}
}

func TestMediaRelayTextIsLocalizedForEveryCode(t *testing.T) {
	codes := []string{
		"invalid_path", "system_dir", "secret", "not_found", "symlink", "unreadable",
		"not_regular", "empty", "too_large", "bad_image", "relay_unavailable",
		"commitment_missing", "file_changed", "staged_missing", "staged_changed",
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, code := range codes {
			text := mediaRelayText(lang, code)
			if text == "connector-gate.media_"+code || text == "" {
				t.Fatalf("%s: missing localized text for %s", lang, code)
			}
		}
		if text := mediaRelayText(lang, "unknown-code"); text == "" ||
			text == "connector-gate.media_unknown-code" {
			t.Fatalf("%s: unknown code must fall back to generic text", lang)
		}
	}
}

func TestRelayCommitmentSurvivesDurableApprovalRoundTrip(t *testing.T) {
	dataDir := t.TempDir()
	source := filepath.Join(t.TempDir(), "does-not-exist.png")
	id := strings.Repeat("a", 24)
	args, _ := json.Marshal(map[string]any{
		"chat":  "c",
		"image": filepath.Join(dataDir, ".persona-media-relay", id, "shot.png"),
		"__persona_media_relay": map[string]any{
			"image": map[string]any{
				"source": source, "sha256": "deadbeef", "size": 108, "kind": "image",
				"data_dir": dataDir, "dir": filepath.Join(dataDir, ".persona-media-relay", id),
			},
		},
	})
	d, err := approval.NewDurable(approval.FamilyExtConnector, "larkx_send", args)
	if err != nil {
		t.Fatalf("relay args must pass the credential scan and persist: %v", err)
	}
	canonical := d.CanonicalArgs()
	var fields map[string]any
	if err := json.Unmarshal(canonical, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["__persona_media_relay"]; !ok {
		t.Fatalf("commitment lost after durable canonicalization: %s", canonical)
	}
	// Verification must still accept the structurally valid commitment; the
	// host source does not exist here, so expect a refusal code (not a parse or
	// commitment error), proving the field decoded intact.
	err = verifyMediaRelay(i18n.En, canonical)
	if err == nil || !strings.Contains(err.Error(), "hub machine") {
		t.Fatalf("expected host-not-found refusal for missing source, got %v", err)
	}
}
