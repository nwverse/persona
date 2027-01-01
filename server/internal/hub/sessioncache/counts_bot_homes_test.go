package sessioncache

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

func TestCountsWithHeldTracksBotHomes(t *testing.T) {
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	encodeRows := func(rows []proto.Session) []SentRow {
		out := make([]SentRow, len(rows))
		for i, r := range rows {
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			out[i] = SentRow{ID: r.SessionID, Raw: b}
		}
		return out
	}

	botHeld := proto.Session{MachineID: "m1", SessionID: "bot-held", Title: "Research bot", State: proto.StateNeedsYou, Cwd: "/bots/research", SpaceID: "sp-bot", UpdatedAt: at}
	botHeld.SetBot(&proto.BotRef{ID: "b1", Name: "Research bot", Home: true})

	botSup := proto.Session{MachineID: "m1", SessionID: "bot-sup", Title: "Release bot", State: proto.StateNeedsYou, Cwd: "/bots/release", SpaceID: "sp-bot", UpdatedAt: at}
	botSup.SetBot(&proto.BotRef{ID: "b2", Name: "Release bot", Home: true})

	botWorking := proto.Session{MachineID: "m2", SessionID: "bot-work", Title: "Helper bot", State: proto.StateWorking, Cwd: "/bots/helper", SpaceID: "sp-m2", UpdatedAt: at}
	botWorking.SetBot(&proto.BotRef{ID: "b3", Name: "Helper bot", Home: true})

	botSide := proto.Session{MachineID: "m1", SessionID: "bot-side", Title: "Side run", State: proto.StateNeedsYou, Cwd: "/bots/research", SpaceID: "sp-bot", UpdatedAt: at}
	botSide.SetBot(&proto.BotRef{ID: "b1", Name: "Research bot", Home: false})

	ordHeld := proto.Session{MachineID: "m1", SessionID: "ord-held", Title: "Ordinary", State: proto.StateNeedsYou, Cwd: "/work/app", SpaceID: "sp-work", UpdatedAt: at}
	ordIdle := proto.Session{MachineID: "m2", SessionID: "ord-idle", Title: "Idle", State: proto.StateIdle, Cwd: "/work/app", SpaceID: "sp-m2", UpdatedAt: at}

	var idx sessionlist.Index
	m1Rows := []proto.Session{botHeld, botSup, botSide, ordHeld}
	m2Rows := []proto.Session{botWorking, ordIdle}
	p1 := PlanIndexPass(IndexPass{Mid: "m1", List: m1Rows, Encoded: encodeRows(m1Rows)})
	p2 := PlanIndexPass(IndexPass{Mid: "m2", List: m2Rows, Encoded: encodeRows(m2Rows)})
	idx.Replace("m1", p1.Items)
	idx.Replace("m2", p2.Items)

	interactions := []proto.Interaction{
		{ID: "ix-bh", MachineID: "m1", SessionID: "bot-held", Kind: proto.IxPermission, PushLevel: "P2"},
		{ID: "ix-bs", MachineID: "m1", SessionID: "bot-sup", Kind: proto.IxPermission, Delegating: true},
		{ID: "ix-side", MachineID: "m1", SessionID: "bot-side", Kind: proto.IxPermission, PushLevel: "P2"},
		{ID: "ix-oh", MachineID: "m1", SessionID: "ord-held", Kind: proto.IxPermission, PushLevel: "P1"},
	}

	got, err := CountsWithHeld(&idx, sessionlist.Options{Roots: true}, nil, false, func() []proto.Interaction { return interactions })
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != 6 || got.HeldNeeds != 3 || got.SupervisorHeld != 1 {
		t.Fatalf("unexpected totals: %+v", got)
	}
	if got.BotHomes == nil {
		t.Fatal("expected non-nil BotHomes")
	}
	if got.BotHomes.Total != 3 || got.BotHomes.State[proto.StateNeedsYou] != 2 || got.BotHomes.State[proto.StateWorking] != 1 ||
		got.BotHomes.Machine["m1"] != 2 || got.BotHomes.Machine["m2"] != 1 ||
		got.BotHomes.Group["sp-bot"] != 2 || got.BotHomes.Group["sp-m2"] != 1 ||
		got.BotHomes.HeldNeeds != 1 || got.BotHomes.SupervisorHeld != 1 {
		t.Fatalf("unexpected BotHomes: %+v", got.BotHomes)
	}

	// Limited scope (extension token owning only m1) preserves BotHomes held/supervised totals too.
	lim, err := CountsWithHeld(&idx, sessionlist.Options{Roots: true}, []string{"m1"}, true, func() []proto.Interaction { return interactions })
	if err != nil {
		t.Fatal(err)
	}
	if lim.Total != 4 || lim.BotHomes == nil || lim.BotHomes.Total != 2 ||
		lim.BotHomes.HeldNeeds != 1 || lim.BotHomes.SupervisorHeld != 1 {
		t.Fatalf("unexpected limited counts: %+v (botHomes=%+v)", lim, lim.BotHomes)
	}

	// Filtering to a project with no bot Home Chats omits BotHomes.
	workOnly, err := CountsWithHeld(&idx, sessionlist.Options{Roots: true, Project: "/work/app"}, nil, false, func() []proto.Interaction { return interactions })
	if err != nil {
		t.Fatal(err)
	}
	if workOnly.Total != 2 || workOnly.BotHomes != nil {
		t.Fatalf("expected nil BotHomes for ordinary project, got %+v", workOnly.BotHomes)
	}
}
