package agentwait

import (
	"strings"
	"testing"
)

func TestResolveDefaultReplyWake(t *testing.T) {
	for _, tc := range []struct {
		name     string
		facts    DefaultReplyWakeFacts
		wantMode string
		applied  bool
	}{
		{
			name:     "explicit reply_wake never uses the default",
			facts:    DefaultReplyWakeFacts{Omitted: false, Supervised: true, Setting: "none", Mode: "all"},
			wantMode: "immediate", applied: false,
		},
		{
			name:     "handoff never uses the default",
			facts:    DefaultReplyWakeFacts{Omitted: true, Handoff: true, Supervised: true, Setting: "none", Mode: "all"},
			wantMode: "immediate", applied: false,
		},
		{
			name:     "unsupervised task stays immediate",
			facts:    DefaultReplyWakeFacts{Omitted: true, Supervised: false, Setting: "none", Mode: "all"},
			wantMode: "immediate", applied: false,
		},
		{
			name:     "empty setting is immediate",
			facts:    DefaultReplyWakeFacts{Omitted: true, Supervised: true, Mode: "all"},
			wantMode: "immediate", applied: true,
		},
		{
			name:     "explicit immediate setting",
			facts:    DefaultReplyWakeFacts{Omitted: true, Supervised: true, Setting: "immediate", Mode: "all"},
			wantMode: "immediate", applied: true,
		},
		{
			name:     "deferred setting",
			facts:    DefaultReplyWakeFacts{Omitted: true, Supervised: true, Setting: "deferred", Mode: "all"},
			wantMode: "deferred", applied: true,
		},
		{
			name:     "none setting with all supervision has review/idle fallback",
			facts:    DefaultReplyWakeFacts{Omitted: true, Supervised: true, Setting: "none", Mode: "all"},
			wantMode: "none", applied: true,
		},
		{
			name:     "outcomes keeps none because terminal review/report still signal",
			facts:    DefaultReplyWakeFacts{Omitted: true, Supervised: true, Setting: "none", Mode: "outcomes"},
			wantMode: "none", applied: true,
		},
		{
			name:     "unknown setting falls back to immediate",
			facts:    DefaultReplyWakeFacts{Omitted: true, Supervised: true, Setting: "bogus", Mode: "all"},
			wantMode: "immediate", applied: true,
		},
		{
			name:     "off supervision has no terminal fallback so default is immediate",
			facts:    DefaultReplyWakeFacts{Omitted: true, Supervised: true, Setting: "none", Mode: "off"},
			wantMode: "immediate", applied: true,
		},
		{
			name:     "off wins over deferred too",
			facts:    DefaultReplyWakeFacts{Omitted: true, Supervised: true, Setting: "deferred", Mode: "off"},
			wantMode: "immediate", applied: true,
		},
		{
			name:     "parked native loop may keep the park so default is immediate",
			facts:    DefaultReplyWakeFacts{Omitted: true, Supervised: true, Setting: "none", Mode: "all", Parked: true, NativeLoop: true},
			wantMode: "immediate", applied: true,
		},
		{
			name:     "parked agent without native loop is reopened by the send, so none stands",
			facts:    DefaultReplyWakeFacts{Omitted: true, Supervised: true, Setting: "none", Mode: "all", Parked: true, NativeLoop: false},
			wantMode: "none", applied: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy, applied := ResolveDefaultReplyWake(tc.facts)
			if applied != tc.applied {
				t.Fatalf("applied = %v, want %v", applied, tc.applied)
			}
			if got := policy.Mode().String(); got != tc.wantMode {
				t.Fatalf("mode = %q, want %q", got, tc.wantMode)
			}
		})
	}
}

func TestReplyWakeOmitted(t *testing.T) {
	for _, raw := range []string{"", "   ", "null", "\nnull\t"} {
		if !ReplyWakeOmitted([]byte(raw)) {
			t.Fatalf("raw %q not treated as omitted", raw)
		}
	}
	for _, raw := range []string{`{"mode":"none"}`, `{"mode":""}`, "{}"} {
		if ReplyWakeOmitted([]byte(raw)) {
			t.Fatalf("raw %q treated as omitted", raw)
		}
	}
}

func TestReceiptNote(t *testing.T) {
	immediate := NewReplyWakePolicy(ReplyWakeImmediate)
	if got := ReceiptNote(immediate, true); got != "" {
		t.Fatalf("immediate receipt grew a note: %q", got)
	}
	deferred := NewReplyWakePolicy(ReplyWakeDeferred)
	if got := ReceiptNote(deferred, false); got == "" || !strings.Contains(got, "merge window") || strings.Contains(got, "agent_send_advanced") {
		t.Fatalf("explicit deferred note = %q", got)
	}
	if got := ReceiptNote(deferred, true); !strings.Contains(got, "agent_send_advanced") {
		t.Fatalf("omitted deferred note must name advanced send: %q", got)
	}
	none := NewReplyWakePolicy(ReplyWakeNone)
	if got := ReceiptNote(none, false); !strings.Contains(got, "agent_read") || strings.Contains(got, "agent_send_advanced") {
		t.Fatalf("explicit none note = %q", got)
	}
	if got := ReceiptNote(none, true); !strings.Contains(got, "agent_read") || !strings.Contains(got, "agent_send_advanced") {
		t.Fatalf("omitted none note = %q", got)
	}
}
