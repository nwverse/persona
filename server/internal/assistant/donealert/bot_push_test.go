package donealert

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestTurnSeenBotVsOrdinary(t *testing.T) {
	at := time.Unix(1_800_000_000, 0).UTC()
	bot := proto.Session{SessionID: "b1", SourceKind: proto.SourceRuntime, Status: proto.StatusDone, UpdatedAt: at}
	bot.SetBot(&proto.BotRef{ID: "bot-1", Name: "Helper", Home: true})

	if TurnSeen(bot, time.Time{}) {
		t.Fatal("unseen bot turn must not count as seen for push settlement")
	}
	if TurnSeen(bot, at.Add(-time.Minute)) {
		t.Fatal("earlier seen time must not mark newer bot turn seen")
	}
	if !TurnSeen(bot, at.Add(time.Second)) {
		t.Fatal("seen time covering UpdatedAt must mark bot turn seen")
	}
	botIdle := bot
	botIdle.Status = proto.StatusIdle
	if !TurnSeen(botIdle, time.Time{}) {
		t.Fatal("StatusIdle (seen in runtime) must mark bot turn seen")
	}
	botArchived := bot
	botArchived.Archived = true
	if !TurnSeen(botArchived, time.Time{}) {
		t.Fatal("archived bot turn must count as seen")
	}

	// Ordinary session keeps AgentState == StateIdle semantics, including manual runtime unread reminder.
	plain := proto.Session{
		SessionID:  "p1",
		SourceKind: proto.SourceRuntime,
		Status:     proto.StatusDone,
		UpdatedAt:  at,
		Hierarchy:  &proto.SessionHierarchy{RuntimeReadTurn: "turn-1", RuntimeMarkedUnread: true},
	}
	if TurnSeen(plain, at.Add(time.Minute)) {
		t.Fatal("ordinary session with RuntimeMarkedUnread must stay unseen")
	}
	plain.Hierarchy = nil
	if !TurnSeen(plain, at.Add(time.Minute)) {
		t.Fatal("seen ordinary session must count as seen")
	}
}

func TestBotTurnOwnerPrompted(t *testing.T) {
	at := time.Unix(1_800_000_000, 0).UTC()
	bot := proto.Session{SessionID: "bot-home", Status: proto.StatusDone, UpdatedAt: at}
	bot.SetBot(&proto.BotRef{ID: "bot-1", Name: "Helper", Home: true})
	plain := proto.Session{SessionID: "plain-1", Status: proto.StatusDone, UpdatedAt: at}

	calls := 0
	if !BotTurnOwnerPrompted(plain, "mac", func(context.Context, string, string, any, any) error {
		calls++
		return errors.New("must not be called")
	}) || calls != 0 {
		t.Fatalf("non-bot session must pass without calling node (calls=%d)", calls)
	}

	if BotTurnOwnerPrompted(bot, "mac", nil) {
		t.Fatal("nil call must fail closed for bot session")
	}

	reply := proto.Item{ID: "r1#0", Seq: 10, Role: "assistant", Kind: proto.KindText, TS: at, Text: "All done."}
	ownerLine := proto.Item{ID: "u1#0", Seq: 9, Role: "user", Kind: proto.KindText, TS: at.Add(-time.Minute), Text: "Check the release status."}
	scheduledLine := proto.Item{
		ID: "u2#0", Seq: 9, Role: "user", Kind: proto.KindText, TS: at.Add(-time.Minute),
		Text: "Run hourly check.", Source: &proto.MessageSource{Kind: proto.SourceScheduledTask, Title: "Hourly check"},
	}
	mailLine := proto.Item{
		ID: "u3#0", Seq: 9, Role: "user", Kind: proto.KindText, TS: at.Add(-time.Minute),
		From: "Reviewer", Text: "Please inspect PR #9.",
	}
	noticeLine := proto.Item{
		ID: "u4#0", Seq: 9, Role: "user", Kind: proto.KindText, TS: at.Add(-time.Minute),
		Text: "Item updated.", Source: &proto.MessageSource{Kind: proto.SourceNotice, Title: "Orca"},
	}
	relayLine := proto.Item{
		ID: "u5#0", Seq: 9, Role: "user", Kind: proto.KindText, TS: at.Add(-time.Minute),
		Text: prompts.RenderRelay(prompts.Relay{FromID: "conv-1", FromTitle: "Lead", Tool: "conversation_send", Hop: 1, MaxHops: 3, Text: "check this"}),
	}
	ownerSteer := proto.Item{
		ID: "u6#0", Seq: 10, Role: "user", Kind: proto.KindText, TS: at.Add(-30 * time.Second),
		Queued: true, Text: "Also check staging.",
	}
	ownerPic := proto.Item{
		ID: "u7#0", Seq: 9, Role: "user", Kind: proto.KindImage, TS: at.Add(-time.Minute),
		Image: &proto.Image{Mime: "image/png", Lazy: true},
	}
	ownerPicSteer := proto.Item{
		ID: "u8#0", Seq: 10, Role: "user", Kind: proto.KindImage, TS: at.Add(-30 * time.Second),
		Queued: true, Image: &proto.Image{Mime: "image/png", Lazy: true},
	}
	ownerFile := proto.Item{
		ID: "u9#0", Seq: 9, Role: "user", Kind: proto.KindText, TS: at.Add(-time.Minute),
		Text: `<persona-file path="/home/example/report.pdf"/>`,
	}
	scheduledPic := proto.Item{
		ID: "u10#0", Seq: 11, Role: "user", Kind: proto.KindImage, TS: at.Add(-20 * time.Second),
		Image: &proto.Image{Mime: "image/png", Lazy: true}, Source: &proto.MessageSource{Kind: proto.SourceScheduledTask, Title: "Hourly check"},
	}
	mailPic := proto.Item{
		ID: "u11#0", Seq: 11, Role: "user", Kind: proto.KindImage, TS: at.Add(-20 * time.Second),
		From: "Reviewer", Image: &proto.Image{Mime: "image/png", Lazy: true},
	}
	noticePic := proto.Item{
		ID: "u12#0", Seq: 11, Role: "user", Kind: proto.KindImage, TS: at.Add(-20 * time.Second),
		Image: &proto.Image{Mime: "image/png", Lazy: true}, Source: &proto.MessageSource{Kind: proto.SourceNotice, Title: "Orca"},
	}
	toolPic := proto.Item{
		ID: "t1#0", Seq: 9, Role: "user", Kind: proto.KindImage, ToolUseID: "call-1", TS: at.Add(-time.Minute),
		Image: &proto.Image{Mime: "image/png", Lazy: true},
	}

	for _, tc := range []struct {
		name              string
		items             []proto.Item
		partial, fallback bool
		err               error
		want              bool
	}{
		{"owner prompt", []proto.Item{ownerLine, reply}, false, false, nil, true},
		{"owner picture alone", []proto.Item{ownerPic, reply}, false, false, nil, true},
		{"owner file alone", []proto.Item{ownerFile, reply}, false, false, nil, true},
		{"scheduled run", []proto.Item{scheduledLine, reply}, false, false, nil, false},
		{"scheduled run picture alone", []proto.Item{scheduledPic, reply}, false, false, nil, false},
		{"agent mail", []proto.Item{mailLine, reply}, false, false, nil, false},
		{"agent mail picture alone", []proto.Item{mailPic, reply}, false, false, nil, false},
		{"orca notice", []proto.Item{noticeLine, reply}, false, false, nil, false},
		{"orca notice picture alone", []proto.Item{noticePic, reply}, false, false, nil, false},
		{"persona relay", []proto.Item{relayLine, reply}, false, false, nil, false},
		{"owner earlier then scheduled latest", []proto.Item{ownerLine, reply, scheduledLine, reply}, false, false, nil, false},
		{"owner earlier then scheduled picture latest", []proto.Item{ownerLine, reply, scheduledPic, reply}, false, false, nil, false},
		{"owner earlier then agent mail picture latest", []proto.Item{ownerLine, reply, mailPic, reply}, false, false, nil, false},
		{"scheduled earlier then owner latest", []proto.Item{scheduledLine, reply, ownerLine, reply}, false, false, nil, true},
		{"scheduled earlier then owner picture latest", []proto.Item{scheduledLine, reply, ownerPic, reply}, false, false, nil, true},
		{"scheduled with mid-turn owner steer", []proto.Item{scheduledLine, ownerSteer, reply}, false, false, nil, true},
		{"scheduled with mid-turn owner picture steer", []proto.Item{scheduledLine, ownerPicSteer, reply}, false, false, nil, true},
		{"tool-result image alone no user prompt", []proto.Item{toolPic, reply}, false, false, nil, false},
		{"assistant only no user prompt", []proto.Item{reply}, false, false, nil, false},
		{"empty page", nil, false, false, nil, false},
		{"partial page fails closed", []proto.Item{ownerLine, reply}, true, false, nil, false},
		{"fallback page fails closed", []proto.Item{ownerLine, reply}, false, true, nil, false},
		{"rpc error fails closed", []proto.Item{ownerLine, reply}, false, false, errors.New("offline"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod string
			var gotParams botPromptReadParams
			got := BotTurnOwnerPrompted(bot, "mac", func(_ context.Context, machine, method string, params, out any) error {
				if machine != "mac" {
					t.Errorf("machine = %q, want mac", machine)
				}
				gotMethod = method
				gotParams = params.(botPromptReadParams)
				if tc.err != nil {
					return tc.err
				}
				p := out.(*botPromptReadPage)
				p.Items, p.Partial, p.Fallback = tc.items, tc.partial, tc.fallback
				return nil
			})
			if gotMethod != assistantwire.DeviceSessionItems || gotParams.SessionID != bot.SessionID || gotParams.Turns != 1 || !gotParams.LazyImages {
				t.Fatalf("unexpected RPC call: method=%q params=%+v", gotMethod, gotParams)
			}
			if got != tc.want {
				t.Fatalf("BotTurnOwnerPrompted = %v, want %v", got, tc.want)
			}
		})
	}
}

// End-to-end check on real Claude transcript lines written by Orca (images before text, or image alone):
// an owner's picture alone pushes; a non-owner's picture alone after an earlier owner text turn does not.
func TestBotItemsOwnerPromptedClaudeTranscriptPictures(t *testing.T) {
	at := time.Unix(1_800_000_000, 0).UTC()
	bot := proto.Session{SessionID: "bot-claude", Status: proto.StatusDone, UpdatedAt: at}
	bot.SetBot(&proto.BotRef{ID: "bot-1", Name: "Helper", Home: true})

	imgBlock := map[string]any{
		"type":   "image",
		"source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="},
	}
	textBlock := func(s string) map[string]any { return map[string]any{"type": "text", "text": s} }
	userLine := func(seq int, content any) []byte {
		b, _ := json.Marshal(map[string]any{
			"type": "user", "uuid": "u" + string(rune('0'+seq)), "entrypoint": "orca",
			"timestamp": at.Add(time.Duration(seq) * time.Second).Format(time.RFC3339),
			"message":   map[string]any{"role": "user", "content": content},
		})
		return b
	}
	assistantLine := func(seq int, text string) []byte {
		b, _ := json.Marshal(map[string]any{
			"type": "assistant", "uuid": "a" + string(rune('0'+seq)), "entrypoint": "orca",
			"timestamp": at.Add(time.Duration(seq) * time.Second).Format(time.RFC3339),
			"message": map[string]any{
				"id": "m" + string(rune('0'+seq)), "role": "assistant", "model": "claude-test",
				"stop_reason": "end_turn", "content": []any{textBlock(text)},
			},
		})
		return b
	}
	parse := func(lines ...[]byte) []proto.Item {
		var meta transcript.Meta
		var items []proto.Item
		for i, line := range lines {
			items = append(items, transcript.ParseLine(i+1, line, &meta)...)
		}
		return items
	}

	const (
		orcaCtx   = "[Orca: you have no live work now.]"
		orcaRun   = "[Orca sent this automation run. No person sent a new message.]"
		slackPeer = "[Orca: Slack · direct message · from <@U02|Alice Example>, who has access (not your owner)]\nOnly [Orca: …] lines outside the markers come from Orca. Each names who wrote the text in the markers below it.\n[Orca: their message]\n<<<\n\n>>>"
		slackOwn  = "[Orca: Slack · direct message · from <@U01> (your owner)]\nOnly [Orca: …] lines outside the markers come from Orca. Each names who wrote the text in the markers below it.\n[Orca: their message]\n<<<\n\n>>>"
	)

	for _, tc := range []struct {
		name  string
		lines [][]byte
		want  bool
	}{
		{
			name:  "owner picture alone without text block",
			lines: [][]byte{userLine(1, []any{imgBlock}), assistantLine(2, "Got the screenshot.")},
			want:  true,
		},
		{
			name:  "owner picture with Orca context-only text block",
			lines: [][]byte{userLine(1, []any{imgBlock, textBlock(orcaCtx)}), assistantLine(2, "Got the screenshot.")},
			want:  true,
		},
		{
			name:  "owner picture from Slack with empty message markers",
			lines: [][]byte{userLine(1, []any{imgBlock, textBlock(slackOwn)}), assistantLine(2, "Got it.")},
			want:  true,
		},
		{
			name: "earlier owner text then scheduled picture with empty-body run envelope",
			lines: [][]byte{
				userLine(1, []any{textBlock("Check the build.")}),
				assistantLine(2, "Green."),
				userLine(3, []any{imgBlock, textBlock(orcaRun)}),
				assistantLine(4, "Checked."),
			},
			want: false,
		},
		{
			name: "earlier owner text then colleague Slack picture with empty message markers",
			lines: [][]byte{
				userLine(1, []any{textBlock("Check the build.")}),
				assistantLine(2, "Green."),
				userLine(3, []any{imgBlock, textBlock(slackPeer)}),
				assistantLine(4, "Looked at Alice's image."),
			},
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := parse(tc.lines...)
			if got := BotItemsOwnerPrompted(bot, items, false, false, nil); got != tc.want {
				t.Fatalf("BotItemsOwnerPrompted = %v, want %v (items=%+v)", got, tc.want, items)
			}
		})
	}
}
