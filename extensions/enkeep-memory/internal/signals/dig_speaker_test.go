package signals

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

func TestToEntrySetsSpeakerByItemKind(t *testing.T) {
	st := newState()
	o := Options{Lang: "en", Loc: time.UTC}
	s := &session{Session: sess("s-speaker", false), Ref: "agents/m1/s-speaker", Source: entry.SrcAgent, SessionClass: entry.SessionDirectHuman}
	rec := &entry.Dig{ID: "d-speaker", Signal: entry.SigRetry, Day: day, FromSeq: 1, ThruSeq: 5}
	shown := map[int]hubapi.Item{
		1: {Seq: 1, Kind: kUser, Text: "always verify migrations against a staging backup first"},
		2: {Seq: 2, Kind: kAgent, Text: "deploy-cli requires the staging flag before apply"},
		3: {Seq: 3, Kind: kToolResult, Text: "error: port 22 refused on build-host"},
		4: {Seq: 4, Kind: kToolResult, Text: "error: timeout on tunnel-gateway"},
	}

	cases := []struct {
		name        string
		in          mined
		wantRole    string
		wantWho     string
		wantSpeaker string
	}{
		{
			name: "user_item_sets_norm_me",
			in: mined{
				Facet: "workflow",
				Text:  "always verify migrations against a staging backup before applying changes",
				Seq:   1,
				Quote: "verify migrations against a staging backup",
			},
			wantRole:    "user",
			wantWho:     entry.WhoSelf,
			wantSpeaker: norm.Me,
		},
		{
			name: "agent_item_sets_agent",
			in: mined{
				Facet:  "tools",
				Kind:   "approach",
				Object: "deploy-cli",
				Text:   "deploy-cli requires passing the staging flag before running apply",
				Choice: "pass the staging flag",
				Seq:    2,
				Quote:  "deploy-cli requires the staging flag",
			},
			wantRole:    "agent",
			wantWho:     "",
			wantSpeaker: "Agent",
		},
		{
			name: "tool_item_sets_prefixed_object",
			in: mined{
				Facet:   "tools",
				Kind:    "pitfall",
				Object:  "build-host",
				Text:    "build-host rejects port 22 connections so use the relay port instead",
				Pitfall: "port 22 refused",
				Seq:     3,
				Quote:   "port 22 refused on build-host",
			},
			wantRole:    "tool",
			wantWho:     "",
			wantSpeaker: "tool:build-host",
		},
		{
			name: "tool_item_does_not_double_prefix",
			in: mined{
				Facet:   "tools",
				Kind:    "pitfall",
				Object:  "tool:tunnel-gateway",
				Text:    "tunnel-gateway drops direct requests so retry through the fallback route",
				Pitfall: "timeout on tunnel-gateway",
				Seq:     4,
				Quote:   "timeout on tunnel-gateway",
			},
			wantRole:    "tool",
			wantWho:     "",
			wantSpeaker: "tool:tunnel-gateway",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, why := toEntry(&o, st, s, rec, tc.in, shown)
			if e == nil {
				t.Fatalf("toEntry dropped valid synthetic entry: %s", why)
			}
			if len(e.Evidence) != 1 {
				t.Fatalf("expected 1 evidence row, got %d", len(e.Evidence))
			}
			ev := e.Evidence[0]
			if ev.Role != tc.wantRole || ev.Who != tc.wantWho || ev.Speaker != tc.wantSpeaker {
				t.Fatalf("evidence mismatch: got role=%q who=%q speaker=%q, want role=%q who=%q speaker=%q",
					ev.Role, ev.Who, ev.Speaker, tc.wantRole, tc.wantWho, tc.wantSpeaker)
			}
		})
	}
}
