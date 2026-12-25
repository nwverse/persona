package settings

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type replyWakeHost struct {
	current string
	saved   string
	saveErr error
	saves   int
}

func (h *replyWakeHost) AgentReplyWakeDefault(context.Context) string { return h.current }
func (h *replyWakeHost) SaveAgentReplyWakeDefault(_ context.Context, after string) error {
	h.saves++
	if h.saveErr != nil {
		return h.saveErr
	}
	h.saved = after
	h.current = after
	return nil
}

func TestSetAgentReplyWakeDefault(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		raw     string
		current string
		want    string
		wantErr string
		saves   int
	}{
		{name: "invalid value", raw: `"bogus"`, current: "immediate", wantErr: "immediate, deferred or none"},
		{name: "number", raw: `123`, current: "immediate", wantErr: "immediate, deferred or none"},
		{name: "empty string", raw: `""`, current: "immediate", wantErr: "immediate, deferred or none"},
		{name: "unchanged", raw: `"none"`, current: "none", saves: 0},
		{name: "change", raw: `"deferred"`, current: "immediate", want: "deferred", saves: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &replyWakeHost{current: tc.current}
			after, summary, card, apply, err := SetAgentReplyWakeDefault(ctx, json.RawMessage(tc.raw), h)
			if tc.wantErr != "" {
				if err == nil || !contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if after != tc.want && tc.saves > 0 {
				t.Fatalf("after = %q, want %q", after, tc.want)
			}
			if tc.saves == 0 {
				if summary != "assistant.agent_reply_wake_default is unchanged" || card != nil || apply != nil {
					t.Fatalf("unchanged returned summary=%q card=%v apply=%v", summary, card != nil, apply != nil)
				}
				return
			}
			if card == nil {
				t.Fatal("missing card closure")
			}
			if got, err := apply(ctx); err != nil || got != summary {
				t.Fatalf("apply = %q, %v; summary %q", got, err, summary)
			}
			if h.saves != tc.saves {
				t.Fatalf("saves = %d, want %d", h.saves, tc.saves)
			}
			if h.saved != tc.want {
				t.Fatalf("saved = %q, want %q", h.saved, tc.want)
			}
		})
	}

	t.Run("save failure surfaces", func(t *testing.T) {
		h := &replyWakeHost{current: "immediate", saveErr: errors.New("db down")}
		_, _, _, apply, err := SetAgentReplyWakeDefault(ctx, json.RawMessage(`"none"`), h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := apply(ctx); err == nil || err.Error() != "db down" {
			t.Fatalf("apply err = %v", err)
		}
	})
}

func TestFormatAgentReplyWakeDefault(t *testing.T) {
	for raw, want := range map[string]string{
		"": "immediate", "immediate": "immediate", "deferred": "deferred", "none": "none", "junk": "immediate",
	} {
		if got := FormatAgentReplyWakeDefault(raw); got != want {
			t.Fatalf("Format(%q) = %q, want %q", raw, got, want)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
