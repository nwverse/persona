package approval

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/secgate/inboxpolicy"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

type previewTestSessions struct{}

func (previewTestSessions) Origin(string) string { return "" }
func (previewTestSessions) AssistantOriginCwd(string) (string, string) {
	return "", ""
}
func (previewTestSessions) CommandContext(string, bool) (string, string, string) {
	return "", "", ""
}
func (previewTestSessions) CommandPivot(string) (*proto.ContentTaint, string) { return nil, "" }
func (previewTestSessions) CommandRole(string) (bool, bool)                   { return true, false }
func (previewTestSessions) DirectSession(string) bool                         { return false }

type previewTestBoundaries struct{}

func (previewTestBoundaries) FileBoundaryDecision(context.Context, string, string, string, json.RawMessage, []string) writeboundary.Decision {
	return writeboundary.Decision{}
}
func (previewTestBoundaries) ResolveWriteBoundary(context.Context, proto.Interaction, writeboundary.Decision) (proto.Resolution, bool, error) {
	return proto.Resolution{}, false, nil
}

type previewTestTools struct{}

func (previewTestTools) DocPreparePermAllowed(context.Context, string, string) bool { return false }
func (previewTestTools) InboxCommandRead(context.Context, string, string, string, proto.AssistantLark, larkgate.LarkVerdict) bool {
	return false
}

type previewGuestRuntime struct{}

func (previewGuestRuntime) GuestLocation(string, bool) (string, bool, bool) { return "", false, false }
func (previewGuestRuntime) TranscriptOf(string) string                      { return "" }

func newOutboundPreviewGate(t *testing.T, cfg proto.AssistantLark, captured *[]proto.Interaction) Gate {
	t.Helper()
	var g larkgate.Connection
	g.Policy().Publish(g.Policy().Snapshot(), cfg, time.Now())
	logger := log.New(io.Discard, "", 0)
	link := g.Bind(localSessions{}, localSessions{}, nil, true, logger)
	t.Cleanup(link.Proxy().Close)
	home := t.TempDir()
	dir := filepath.Join(home, ".persona")
	deny := false
	ask := func(_ context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
		*captured = append(*captured, ix)
		return proto.Resolution{Allow: &deny}, true, nil
	}
	store := record.New(nil, nil)
	idPath := func(p string) string { return p }
	paths := guest.NewPaths(home, dir, func() ([]string, execassistant.ProjectMarkers) { return nil, execassistant.ProjectMarkers{} }, execassistant.PathResolver{DiskCase: idPath, RealPath: idPath}, &execassistant.GuestDirMemo{})
	guests := guest.NewSessions(paths, store, previewGuestRuntime{}, func(string, bool) string { return "" }, ":")
	secrets := inboxpolicy.NewEngine(
		inboxpolicy.WithHome(home),
		inboxpolicy.WithResolver(func(p string) (string, error) { return p, nil }),
		inboxpolicy.WithOffLimits(func(string) error { return nil }),
	)
	return New(link, g.Lookup(nil), ask).
		WithSessions(previewTestSessions{}, guests, store).
		WithFiles(home, dir, &machineops.WorkRoots{}, secrets).
		WithTools(previewTestBoundaries{}, previewTestTools{})
}

func TestApprovalOutwardCardsAlwaysCarryReadablePreview(t *testing.T) {
	gateCfg := exampleGate()
	gateCfg.Title = "Example"
	cfg := proto.AssistantLark{
		CLI:                        &proto.LarkCLI{Bin: filepath.Join(t.TempDir(), "lark-cli")},
		Gates:                      []proto.CommandGate{gateCfg},
		OutboundPreviewReviewFloor: true,
	}
	cwd := t.TempDir()

	t.Run("cli_file_send_check_and_approve_cli", func(t *testing.T) {
		var cards []proto.Interaction
		gate := newOutboundPreviewGate(t, cfg, &cards)
		cmd := `lark-cli im +messages-send --chat-id oc_team --file /tmp/release-notes.pdf`
		decision, _, err := gate.Check(t.Context(), "sess-1", cwd, cmd, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"})
		if err != nil || decision != "deny" || len(cards) != 1 {
			t.Fatalf("Check = (%q, %v), cards=%d", decision, err, len(cards))
		}
		ix := cards[0]
		if !ix.OutwardWrite || !ix.RequiresReview || ix.MessagePreview == nil {
			t.Fatalf("file send card = outward:%v review:%v preview:%+v", ix.OutwardWrite, ix.RequiresReview, ix.MessagePreview)
		}
		if !reflect.DeepEqual(ix.MessagePreview.Attachments, []string{"release-notes.pdf"}) {
			t.Errorf("attachments = %v, want [release-notes.pdf]", ix.MessagePreview.Attachments)
		}
		if !strings.Contains(ix.MessagePreview.Body, "release-notes.pdf") || ix.MessagePreview.TargetID != "oc_team" {
			t.Errorf("preview = %+v", ix.MessagePreview)
		}
		if proto.AutonomousApprovalEligible(ix) {
			t.Fatal("file send must never be eligible for autonomous approval")
		}

		// Same check through the pre-exec ApproveCLI shim path.
		cards = nil
		reply := gate.ApproveCLI(t.Context(), "sess-1", false, false, nodeproto.CLIInvocation{
			Cwd:  cwd,
			Args: []string{"im", "+messages-send", "--chat-id", "oc_team", "--image", "/tmp/screenshot.png"},
		}, "")
		if reply.Allow || len(cards) != 1 {
			t.Fatalf("ApproveCLI = %+v, cards=%d", reply, len(cards))
		}
		ix = cards[0]
		if !ix.OutwardWrite || !ix.RequiresReview || ix.MessagePreview == nil {
			t.Fatalf("ApproveCLI image card = outward:%v review:%v preview:%+v", ix.OutwardWrite, ix.RequiresReview, ix.MessagePreview)
		}
		if !reflect.DeepEqual(ix.MessagePreview.Attachments, []string{"screenshot.png"}) || !strings.Contains(ix.MessagePreview.Body, "screenshot.png") {
			t.Errorf("ApproveCLI image preview = %+v", ix.MessagePreview)
		}
		if proto.AutonomousApprovalEligible(ix) {
			t.Fatal("ApproveCLI image send must never be eligible for autonomous approval")
		}
	})

	t.Run("http_gate_file_upload", func(t *testing.T) {
		var cards []proto.Interaction
		gate := newOutboundPreviewGate(t, cfg, &cards)
		cmd := `ex POST /conversations/oc_team/files --upload /tmp/brief.pdf`
		decision, _, err := gate.Check(t.Context(), "sess-2", cwd, cmd, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"})
		if err != nil || decision != "deny" || len(cards) != 1 {
			t.Fatalf("Check = (%q, %v), cards=%d", decision, err, len(cards))
		}
		ix := cards[0]
		if !ix.OutwardWrite || !ix.RequiresReview || ix.MessagePreview == nil {
			t.Fatalf("HTTP upload card = outward:%v review:%v preview:%+v", ix.OutwardWrite, ix.RequiresReview, ix.MessagePreview)
		}
		if !reflect.DeepEqual(ix.MessagePreview.Attachments, []string{"brief.pdf"}) || !strings.Contains(ix.MessagePreview.Body, "brief.pdf") {
			t.Errorf("HTTP upload preview = %+v", ix.MessagePreview)
		}
		if proto.AutonomousApprovalEligible(ix) {
			t.Fatal("HTTP upload must never be eligible for autonomous approval")
		}
	})

	t.Run("multi_call_commands_preserve_all_calls_mentions_and_attachments", func(t *testing.T) {
		var cards []proto.Interaction
		gate := newOutboundPreviewGate(t, cfg, &cards)
		cmd := `lark-cli im +messages-send --chat-id oc_a --text "first update"; lark-cli im +messages-send --chat-id oc_b --text "second @all" --file /tmp/budget.xlsx`
		decision, _, err := gate.Check(t.Context(), "sess-3", cwd, cmd, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"})
		if err != nil || decision != "deny" || len(cards) != 1 {
			t.Fatalf("Check = (%q, %v), cards=%d", decision, err, len(cards))
		}
		ix := cards[0]
		if !ix.OutwardWrite || !ix.RequiresReview || ix.MessagePreview == nil {
			t.Fatalf("multi-call card = outward:%v review:%v preview:%+v", ix.OutwardWrite, ix.RequiresReview, ix.MessagePreview)
		}
		p := ix.MessagePreview
		if !strings.Contains(p.Body, "first update") || !strings.Contains(p.Body, "second @all") {
			t.Errorf("multi-call preview body must include both sends: %q", p.Body)
		}
		if !reflect.DeepEqual(p.Attachments, []string{"budget.xlsx"}) {
			t.Errorf("multi-call attachments = %v, want [budget.xlsx]", p.Attachments)
		}
		if !proto.MessagePreviewMentionsEveryone(p) {
			t.Errorf("multi-call preview must preserve everyone mention: %+v", p)
		}
		if p.TargetID != "" {
			t.Errorf("multi-call across distinct chats must not claim a single TargetID: %q", p.TargetID)
		}
		if proto.AutonomousApprovalEligible(ix) {
			t.Fatal("multi-call command must never be eligible for autonomous approval")
		}
	})

	t.Run("compound_command_marks_incomplete_and_isolates_shell_command_from_body", func(t *testing.T) {
		var cards []proto.Interaction
		gate := newOutboundPreviewGate(t, cfg, &cards)
		cmd := `ex POST /conversations/oc_a/messages '{"text":"shipped"}' && touch /tmp/marker`
		decision, _, err := gate.Check(t.Context(), "sess-4", cwd, cmd, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"})
		if err != nil || decision != "deny" || len(cards) != 1 {
			t.Fatalf("Check = (%q, %v), cards=%d", decision, err, len(cards))
		}
		ix := cards[0]
		if !ix.OutwardWrite || !ix.RequiresReview || ix.MessagePreview == nil {
			t.Fatalf("compound card = outward:%v review:%v preview:%+v", ix.OutwardWrite, ix.RequiresReview, ix.MessagePreview)
		}
		p := ix.MessagePreview
		if !p.Truncated || p.TruncationReason != proto.MessagePreviewTruncationPreview || p.OriginalRunes != 0 {
			t.Errorf("compound command must be marked incomplete with unknown original length: %+v", p)
		}
		if strings.Contains(p.Body, "touch /tmp/marker") || !strings.Contains(p.Body, "shipped") {
			t.Errorf("compound preview must show verified outgoing text without unrelated shell commands: %q", p.Body)
		}
		if proto.AutonomousApprovalEligible(ix) {
			t.Fatal("compound command must never be eligible for autonomous approval")
		}
	})

	t.Run("inline_preview_disabled_still_emits_canonical_preview_with_review_floor", func(t *testing.T) {
		cfgOff := cfg
		cfgOff.ApprovalInlinePreview = proto.ApprovalInlinePreviewOff
		var cards []proto.Interaction
		gate := newOutboundPreviewGate(t, cfgOff, &cards)
		cmd := `lark-cli im +messages-send --chat-id oc_team --text "deploy finished"`
		decision, _, err := gate.Check(t.Context(), "sess-5", cwd, cmd, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"})
		if err != nil || decision != "deny" || len(cards) != 1 {
			t.Fatalf("Check = (%q, %v), cards=%d", decision, err, len(cards))
		}
		ix := cards[0]
		if !ix.OutwardWrite || !ix.RequiresReview || ix.MessagePreview == nil {
			t.Fatalf("inline-off card = outward:%v review:%v preview:%+v", ix.OutwardWrite, ix.RequiresReview, ix.MessagePreview)
		}
		if ix.MessagePreview.Body != "deploy finished" || ix.MessagePreview.TargetID != "oc_team" || ix.MessagePreview.BodySHA256 != proto.DraftSHA256("deploy finished") {
			t.Errorf("inline-off preview = %+v", ix.MessagePreview)
		}
		if proto.AutonomousApprovalEligible(ix) {
			t.Fatal("inline-off send must never be eligible for autonomous approval")
		}

		// ApproveCLI with inline preview off.
		cards = nil
		reply := gate.ApproveCLI(t.Context(), "sess-5", false, false, nodeproto.CLIInvocation{
			Cwd:  cwd,
			Args: []string{"im", "+messages-send", "--chat-id", "oc_team", "--text", "deploy finished"},
		}, "")
		if reply.Allow || len(cards) != 1 {
			t.Fatalf("ApproveCLI inline-off = %+v, cards=%d", reply, len(cards))
		}
		ix = cards[0]
		if !ix.OutwardWrite || !ix.RequiresReview || ix.MessagePreview == nil || ix.MessagePreview.Body != "deploy finished" {
			t.Fatalf("ApproveCLI inline-off card = outward:%v review:%v preview:%+v", ix.OutwardWrite, ix.RequiresReview, ix.MessagePreview)
		}
		if proto.AutonomousApprovalEligible(ix) {
			t.Fatal("ApproveCLI inline-off send must never be eligible for autonomous approval")
		}
	})

	t.Run("over_cap_multi_call_marks_truncation_explicitly", func(t *testing.T) {
		cfgSmall := cfg
		cfgSmall.ApprovalInlinePreviewMaxChars = 200
		var cards []proto.Interaction
		gate := newOutboundPreviewGate(t, cfgSmall, &cards)
		cmd := `lark-cli im +messages-send --chat-id oc_a --text "` + strings.Repeat("x", 150) + `"; lark-cli im +messages-send --chat-id oc_b --text "` + strings.Repeat("y", 150) + `"`
		decision, _, err := gate.Check(t.Context(), "sess-6", cwd, cmd, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"})
		if err != nil || decision != "deny" || len(cards) != 1 {
			t.Fatalf("Check = (%q, %v), cards=%d", decision, err, len(cards))
		}
		ix := cards[0]
		if !ix.RequiresReview || ix.MessagePreview == nil || !ix.MessagePreview.Truncated ||
			ix.MessagePreview.TruncationReason != proto.MessagePreviewTruncationPreview || ix.MessagePreview.OriginalRunes <= 200 {
			t.Fatalf("over-cap multi-call preview = %+v review=%v", ix.MessagePreview, ix.RequiresReview)
		}
	})

	t.Run("dynamic_send_marks_incomplete_without_leaking_command", func(t *testing.T) {
		var cards []proto.Interaction
		gate := newOutboundPreviewGate(t, cfg, &cards)
		cmd := `ex POST /conversations/oc_team/messages '{"text":"$DYNAMIC_MSG"}'`
		decision, _, err := gate.Check(t.Context(), "sess-7", cwd, cmd, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"})
		if err != nil || decision != "deny" || len(cards) != 1 {
			t.Fatalf("Check = (%q, %v), cards=%d", decision, err, len(cards))
		}
		ix := cards[0]
		if !ix.OutwardWrite || !ix.RequiresReview || ix.MessagePreview == nil {
			t.Fatalf("dynamic send card = outward:%v review:%v preview:%+v", ix.OutwardWrite, ix.RequiresReview, ix.MessagePreview)
		}
		p := ix.MessagePreview
		if !p.Truncated || p.TruncationReason != proto.MessagePreviewTruncationPreview || p.OriginalRunes != 0 || p.Body != "" || p.BodySHA256 != "" {
			t.Fatalf("dynamic send must be incomplete with no fabricated body/hash: %+v", p)
		}
		if proto.AutonomousApprovalEligible(ix) {
			t.Fatal("dynamic send must never be eligible for autonomous approval")
		}
	})

	t.Run("old_manager_without_capability_does_not_receive_expanded_preview", func(t *testing.T) {
		oldCfg := cfg
		oldCfg.OutboundPreviewReviewFloor = false
		var cards []proto.Interaction
		gate := newOutboundPreviewGate(t, oldCfg, &cards)
		cmd := `lark-cli im +messages-send --chat-id oc_team --file /tmp/release-notes.pdf`
		decision, _, err := gate.Check(t.Context(), "sess-8", cwd, cmd, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"})
		if err != nil || decision != "deny" || len(cards) != 1 {
			t.Fatalf("Check = (%q, %v), cards=%d", decision, err, len(cards))
		}
		if cards[0].MessagePreview != nil || !cards[0].RequiresReview {
			t.Fatalf("old manager card = preview:%+v review:%v, want nil preview + review floor", cards[0].MessagePreview, cards[0].RequiresReview)
		}
	})

	t.Run("mixed_call_clears_always_keys_and_checks_all_call_targets", func(t *testing.T) {
		mixedCfg := cfg
		mixedCfg.Gates = []proto.CommandGate{{
			Command: "ex",
			BaseEnv: "EX_BASE",
			Title:   "IM",
			Rules: []proto.LarkRule{
				{Method: "POST", Path: "/conversations/oc_allowed/messages", Action: "allow"},
				{Method: "POST", Path: "/notes/*", Action: "confirm"},
			},
		}}
		var cards []proto.Interaction
		gate := newOutboundPreviewGate(t, mixedCfg, &cards)
		// First call is allowed by rule (not in ask) targeting oc_allowed; second call (in ask) uploads to oc_team.
		cmd := `ex POST /conversations/oc_allowed/messages '{"text":"first"}'; ex POST /conversations/oc_team/files --upload /tmp/report.pdf`
		decision, _, err := gate.Check(t.Context(), "sess-9", cwd, cmd, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"})
		if err != nil || decision != "deny" || len(cards) != 1 {
			t.Fatalf("Check = (%q, %v), cards=%d", decision, err, len(cards))
		}
		ix := cards[0]
		if !ix.RequiresReview || len(ix.AlwaysKeys) != 0 || len(ix.FamilyKeys) != 0 {
			t.Fatalf("mixed outbound card must clear AlwaysKeys/FamilyKeys and require review: review=%v always=%v family=%v", ix.RequiresReview, ix.AlwaysKeys, ix.FamilyKeys)
		}
		if ix.MessagePreview == nil || ix.MessagePreview.TargetID != "" {
			t.Fatalf("mixed calls targeting different chats must omit shared TargetID: %+v", ix.MessagePreview)
		}

		// Mixed ordinary write + outbound upload must also clear AlwaysKeys (no partial remembered route).
		cards = nil
		cmd2 := `ex POST /notes/1 '{"title":"ok"}'; ex POST /conversations/oc_team/videos --upload /tmp/demo.mp4`
		decision, _, err = gate.Check(t.Context(), "sess-10", cwd, cmd2, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"})
		if err != nil || decision != "deny" || len(cards) != 1 {
			t.Fatalf("Check(mixed note+video) = (%q, %v), cards=%d", decision, err, len(cards))
		}
		ix2 := cards[0]
		if !ix2.RequiresReview || len(ix2.AlwaysKeys) != 0 || ix2.MessagePreview == nil || !slices.Contains(ix2.MessagePreview.Attachments, "demo.mp4") {
			t.Fatalf("mixed note+video card = review:%v always:%v preview:%+v", ix2.RequiresReview, ix2.AlwaysKeys, ix2.MessagePreview)
		}
	})

	t.Run("bot_attachment_card_preserves_review_floor_and_clears_always_keys", func(t *testing.T) {
		registerBotAttachmentStubOnce.Do(func() {
			larkgateport.Provide("test-bot-gate", botAttachmentStubGate{})
		})
		prev := larkgate.ModuleSet
		larkgate.ModuleSet = func() moduleswitch.Set { return moduleswitch.Set{} }
		t.Cleanup(func() {
			larkgate.ModuleSet = prev
		})
		var cards []proto.Interaction
		gate := newOutboundPreviewGate(t, cfg, &cards)
		cmd := `lark-cli im +messages-send --as bot --chat-id oc_team --file /tmp/bot-report.pdf`
		decision, _, err := gate.Check(t.Context(), "sess-11", cwd, cmd, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"})
		if err != nil || decision != "deny" || len(cards) != 1 {
			t.Fatalf("Check = (%q, %v), cards=%d", decision, err, len(cards))
		}
		ix := cards[0]
		if ix.OutwardWrite || !ix.RequiresReview || len(ix.AlwaysKeys) != 0 || ix.MessagePreview == nil ||
			ix.MessagePreview.Operation != "send" || !slices.Contains(ix.MessagePreview.Attachments, "bot-report.pdf") {
			t.Fatalf("bot attachment card = outward:%v review:%v always:%v preview:%+v", ix.OutwardWrite, ix.RequiresReview, ix.AlwaysKeys, ix.MessagePreview)
		}
	})

	t.Run("similar_prefix_ordinary_conversation_writes_keep_always_keys", func(t *testing.T) {
		for _, route := range []string{
			"/conversations/oc_team/voice-settings",
			"/conversations/oc_team/videos-meta",
			"/conversations/oc_team/image-uploads-config",
			"/conversations/oc_team/files-retention",
		} {
			var cards []proto.Interaction
			gate := newOutboundPreviewGate(t, cfg, &cards)
			cmd := `ex POST ` + route + ` '{"enabled":true}'`
			decision, _, err := gate.Check(t.Context(), "sess-prefix", cwd, cmd, proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"})
			if err != nil || decision != "deny" || len(cards) != 1 {
				t.Fatalf("Check(%s) = (%q, %v), cards=%d", route, decision, err, len(cards))
			}
			if len(cards[0].AlwaysKeys) == 0 {
				t.Fatalf("ordinary write %s must not be misclassified as send or lose AlwaysKeys: %+v", route, cards[0])
			}
		}
	})
}

var registerBotAttachmentStubOnce sync.Once

type botAttachmentStubGate struct{}

func (botAttachmentStubGate) CLIRead(string, string) bool                                { return false }
func (botAttachmentStubGate) ClassifyAction(string, string) (string, int, bool)          { return "", 0, false }
func (botAttachmentStubGate) CLIBypassSafe(string, string, []string) bool                { return false }
func (botAttachmentStubGate) ActorLabel([]string) string                                 { return "" }
func (botAttachmentStubGate) CLISummary(string, string, string, []string, string) string { return "" }
func (botAttachmentStubGate) DefaultTitle() string                                       { return "Lark" }
func (botAttachmentStubGate) CommandFamily(string, string) string                        { return "" }
func (botAttachmentStubGate) IsMessageSend(_ string, path string) bool {
	return path == "/im/+messages-send" || path == "/im/+messages-reply"
}
func (botAttachmentStubGate) IsOutboundEmit(m, path string) bool {
	return botAttachmentStubGate{}.IsMessageSend(m, path)
}
func (botAttachmentStubGate) CLIBotActor(args []string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--as" && args[i+1] == "bot" {
			return true
		}
	}
	return false
}
func (g botAttachmentStubGate) Actor(args []string) (bot bool, label string) {
	return g.CLIBotActor(args), g.ActorLabel(args)
}
func (botAttachmentStubGate) CLIBotOutbound(path string, args []string) bool {
	return botAttachmentStubGate{}.IsMessageSend("CLI", path) && botAttachmentStubGate{}.CLIBotActor(args)
}
