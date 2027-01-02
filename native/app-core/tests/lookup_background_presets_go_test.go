// Local differential only. Overlay this test into peoplelookup so the production rewrite stays private.
package peoplelookup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/onboardpreset"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type nativeSettings map[string]assistantwire.OnboardPresetValue

func (s nativeSettings) Get(_ context.Context, key string) (assistantwire.OnboardPresetValue, bool, error) {
	value, ok := s[key]
	return value, ok, nil
}

func (nativeSettings) Put(context.Context, []assistantwire.OnboardPresetSetting) error {
	panic("preview wrote settings")
}

// Construct the opening and the tool pairs as in TestStrictMainBackgroundSharedFixtures.
// Strings in the JSON receipts remain verbatim, including duplicate keys.
type nativeEvidence struct {
	Items        bool                 `json:"has_items"`
	Kind         string               `json:"source_kind"`
	Title        string               `json:"source_title"`
	Push         string               `json:"source_push"`
	Subscribed   bool                 `json:"owner_subscribed"`
	Quoted       bool                 `json:"owner_quoted"`
	OwnerContext bool                 `json:"owner_request_context"`
	Queued       bool                 `json:"absorbed_owner_message"`
	Wake         bool                 `json:"wake"`
	Waiting      bool                 `json:"waiting_on_owner"`
	Attention    bool                 `json:"needs_attention"`
	Supervision  bool                 `json:"supervision_user"`
	Ask          bool                 `json:"has_ask_user"`
	Urgent       bool                 `json:"has_urgent_call"`
	Notify       bool                 `json:"has_notify_user"`
	Review       bool                 `json:"has_user_facing_task_review"`
	Escalate     bool                 `json:"has_user_facing_ask_escalate"`
	Failure      bool                 `json:"has_terminal_error_or_refusal"`
	Quiet        bool                 `json:"quiet_scheduled_run"`
	Injected     string               `json:"injected_kind"`
	State        string               `json:"injected_state"`
	Level        string               `json:"supervision_level"`
	Climb        string               `json:"ask_escalate_receipt"`
	Plan         string               `json:"task_plan_receipt"`
	Verdict      string               `json:"task_review_verdict"`
	Receipt      string               `json:"task_review_receipt"`
	Tools        []string             `json:"legacy_fold_tool_names"`
	Alert        proto.FoldOwnerAlert `json:"owner_alert"`
	Unrecovered  proto.FoldErrorState `json:"unrecovered_error"`
	Notice       string               `json:"notice_error_text"`
	Reply        string               `json:"reply_text"`
}

func nativeRound(input nativeEvidence) string {
	if !input.Items {
		return transcript.StrictMainBackgroundCategory(nil, nil)
	}
	u := proto.Item{ID: "u", Role: "user", Kind: proto.KindText, Text: "Routine update", Queued: input.Queued, Wake: input.Wake}
	if input.Kind != "" {
		u.Source = &proto.MessageSource{Kind: input.Kind, Title: input.Title, Push: input.Push, OwnerSubscribed: input.Subscribed, OwnerQuoted: input.Quoted}
	}
	if input.OwnerContext {
		u.Text = prompts.RenderRelay(prompts.Relay{FromID: "lead-1", FromTitle: "Lead", Tool: "conversation_send", Hop: 1, MaxHops: 3, Text: "Please handle", Quote: &prompts.RelayQuote{ID: "m1", Text: "Owner asked"}})
	}
	if input.Injected != "" || input.State != "" || input.Level != "" {
		if input.Injected == "" {
			input.Injected = proto.InjectedSystem
		}
		if input.State == "" && input.Level != "" {
			input.State = "supervise"
		}
		u.Injected = &proto.Injected{Kind: input.Injected, State: input.State, Level: input.Level, Title: input.Title}
	}
	turn := []proto.Item{u}
	call := func(id, name, args, result string) {
		turn = append(turn,
			proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: "mcp__persona__" + name, ToolInput: json.RawMessage(args)},
			proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: result})
	}
	if input.Supervision {
		turn = append(turn, proto.Item{Role: "assistant", Kind: proto.KindThinking, SupervisionUser: true})
	}
	if input.Ask {
		call("a", "ask_user", "{}", "")
	}
	if input.Urgent {
		call("u", "urgent_call", "{}", "")
	}
	if input.Notify {
		call("n", "notify_user", "{}", "")
	}
	if input.Review {
		call("r", "task_review", `{"verdict":"needs_user"}`, "sent")
	}
	if input.Escalate {
		call("e", "ask_escalate", "{}", "escalated")
	}
	if input.Climb != "" {
		call("climb", "ask_escalate", "{}", input.Climb)
	}
	if input.Plan != "" {
		call("plan", "task_plan", "{}", input.Plan)
	}
	if input.Verdict != "" {
		args, _ := json.Marshal(map[string]string{"verdict": input.Verdict})
		call("review", "task_review", string(args), input.Receipt)
	}
	if len(input.Tools) != 0 || input.Alert != "" || input.Unrecovered != "" {
		fold := &proto.Fold{Items: 2, Tools: len(input.Tools), ToolNames: input.Tools, OwnerAlert: input.Alert, UnrecoveredError: input.Unrecovered}
		if len(input.Tools) != 0 && input.Alert == "" {
			fold.Errors = 1
		}
		turn = append(turn, proto.Item{Role: "assistant", Kind: proto.KindFold, Fold: fold})
	}
	if input.Notice != "" {
		turn = append(turn, proto.Item{Role: "system", Kind: proto.KindNotice, IsError: true, Text: input.Notice})
	}
	if input.Failure {
		turn = append(turn, proto.Item{Role: "assistant", Kind: proto.KindNotice, Text: transcript.InterruptedNotice})
	}
	if input.Quiet {
		call("quiet", "schedule_run_quiet", "{}", `{"quiet":true}`)
	}
	if input.Reply == "" {
		input.Reply = "No response requested."
	}
	turn = append(turn, proto.Item{Role: "assistant", Kind: proto.KindText, Text: input.Reply})
	category := transcript.StrictMainBackgroundCategory(turn[:1], turn)
	// Session-level vetoes are outside the transcript classifier in the production caller.
	if input.Waiting || input.Attention {
		return ""
	}
	return category
}

func TestNativeLookupBackgroundPresets(t *testing.T) {
	dir := os.Getenv("PERSONA_REPLAY_DIR")
	raw, err := os.ReadFile(filepath.Join(dir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var requests struct {
		Providers []struct {
			Prefixes []string
			Query    string
			Source   string `json:"target_source"`
		}
		Rounds  []nativeEvidence
		Presets []struct {
			Preset  assistantwire.OnboardPresetID
			Enabled bool
			Before  []assistantwire.OnboardPresetSetting
			Changes []assistantwire.OnboardPresetSetting `json:"request_changes"`
		}
	}
	if err := json.Unmarshal(raw, &requests); err != nil {
		t.Fatal(err)
	}
	var results struct {
		Providers []map[string]any
		Rounds    []string
		Presets   []map[string]any
	}
	for _, r := range requests.Providers {
		wire, ok := providerWireQuery(Provider{prefixes: r.Prefixes}, r.Query, r.Source)
		results.Providers = append(results.Providers, map[string]any{"ok": ok, "wire_query": wire})
	}
	for _, r := range requests.Rounds {
		results.Rounds = append(results.Rounds, nativeRound(r))
	}
	for _, r := range requests.Presets {
		store := nativeSettings{assistantwire.OnboardPresetsFeatureKey: assistantwire.OnboardPresetBoolean(r.Enabled)}
		for _, s := range r.Before {
			store[string(s.Key)] = s.Value
		}
		preview, err := onboardpreset.Preview(t.Context(), store, assistantwire.OnboardPresetRequest{Preset: r.Preset, Changes: r.Changes})
		result := map[string]any{}
		switch {
		case err == nil:
			result["changes"] = preview.Changes
		case errors.Is(err, onboardpreset.ErrInvalid):
			result["error"] = "invalid"
		case errors.Is(err, onboardpreset.ErrUnavailable):
			result["error"] = "unavailable"
		default:
			t.Fatal(err)
		}
		results.Presets = append(results.Presets, result)
	}
	encoded, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "results.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
}
