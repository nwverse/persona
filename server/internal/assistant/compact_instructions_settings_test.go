//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCompactInstructionsSettingsDefaultsRead(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	ctx := context.Background()
	tool := func(args string) (string, bool) {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args), MachineID: "server", SessionID: "c1"})
		return r.Content[0].Text, r.IsError
	}
	for _, c := range []struct {
		key, want string
	}{
		{"assistant.compact_instructions_mode", "default"},
		{"assistant.compact_instructions_custom", ""},
		{"assistant.compact_summary_max_bytes", "4096"},
	} {
		if got, isErr := tool(`{"action":"get","key":` + jsonQuote(c.key) + `}`); isErr || got != c.want {
			t.Fatalf("default %s: got %q err=%v want %q", c.key, got, isErr, c.want)
		}
	}
}

func TestCompactInstructionsSettingsValidation(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	ctx := context.Background()
	tool := func(args string) (string, bool) {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args), MachineID: "server", SessionID: "c1"})
		return r.Content[0].Text, r.IsError
	}
	for _, bad := range []string{
		`{"action":"set","key":"assistant.compact_instructions_mode","value":"bogus"}`,
		`{"action":"set","key":"assistant.compact_summary_max_bytes","value":100}`,
		`{"action":"set","key":"assistant.compact_summary_max_bytes","value":99999}`,
		`{"action":"set","key":"assistant.compact_summary_max_bytes","value":"x"}`,
	} {
		if out, isErr := tool(bad); !isErr || strings.TrimSpace(out) == "" {
			t.Fatalf("invalid %s must error: %q err=%v", bad, out, isErr)
		}
	}
	if len(s.pendingQuestions()) != 0 {
		t.Fatal("invalid values must not create approval cards")
	}
}

func TestCompactInstructionsSettingsModeWriteAndRender(t *testing.T) {
	f := newFakeHub().withMachine()
	f.hello.Locale = "en"
	s := newTestService(t, f)
	ctx := context.Background()
	tool := func(args string) (string, bool) {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(args), MachineID: "server", SessionID: "main"})
		return r.Content[0].Text, r.IsError
	}
	approve := func() {
		go func() {
			q, ok := awaitCard(s)
			if !ok {
				return
			}
			allowed := true
			answer, _ := json.Marshal(proto.Resolution{Allow: &allowed})
			_, _ = s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer})
		}()
	}

	// none mode persists and Context emits an empty instruction (bare /compact on the node).
	approve()
	if out, isErr := tool(`{"action":"set","key":"assistant.compact_instructions_mode","value":"none"}`); isErr {
		t.Fatalf("set none: %q", out)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.compact_instructions_mode"}`); got != "none" {
		t.Fatalf("mode readback=%q", got)
	}
	if got := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main"}).CompactInstructions; got != "" {
		t.Fatalf("none mode must render no instruction, got %q", got)
	}

	// custom mode returns the owner text verbatim.
	setSettings(t, s, func(v *Settings) {
		v.CompactInstructionsMode = "custom"
		v.CompactInstructionsCustom = "MY_OWN_COMPACT_RULES"
	})
	if got := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main"}).CompactInstructions; got != "MY_OWN_COMPACT_RULES" {
		t.Fatalf("custom mode render=%q", got)
	}

	// default mode with a zero ceiling renders the no-cap clause but keeps the shipped sections.
	setSettings(t, s, func(v *Settings) {
		v.CompactInstructionsMode = "default"
		v.CompactSummaryMaxBytes = ptr(0)
	})
	got := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main"}).CompactInstructions
	for _, want := range []string{"(no cap)", "User decisions", "Waiting for the user"} {
		if !strings.Contains(got, want) {
			t.Fatalf("zero-cap default render missing %q:\n%s", want, got)
		}
	}

	// A non-zero custom ceiling renders its clause.
	setSettings(t, s, func(v *Settings) { v.CompactSummaryMaxBytes = ptr(16384) })
	if got := s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main"}).CompactInstructions; !strings.Contains(got, "(<=16 KB)") {
		t.Fatalf("16 KiB clause missing:\n%s", got)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
