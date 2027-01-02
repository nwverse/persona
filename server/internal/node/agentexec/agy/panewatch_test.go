package agy

import (
	"fmt"
	"slices"
	"testing"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
)

func watchedHistory(token string, steps int, changed ...int) agytranscript.AgyHistory {
	items, sums := []proto.Item{}, map[int][32]byte{}
	for seq := 1; seq <= steps; seq++ {
		sum := [32]byte{byte(seq), byte(seq >> 8)}
		if slices.Contains(changed, seq) {
			sum[2] = 1
		}
		role := "assistant"
		if seq%100 == 1 {
			role = "user"
		}
		items, sums[seq] = append(items, proto.Item{ID: fmt.Sprint(seq), Seq: seq, Role: role, Kind: proto.KindText, Text: "x"}), sum
	}
	return *agytranscript.NewAgyHistory().SetToken(token).SetSeq(steps).SetItems(items).SetStepHashes(sums)
}

func sentAt(h agytranscript.AgyHistory, since int) PaneWatchState {
	return PaneWatchState{Since: since, History: h.Token(), Conversation: "c", StepHashes: PaneCopyStepHashes(h.StepHashes(), since)}
}

// Each tick sends what the watch has not: a reset at the tip, steps changed in place, then the steps since, page by page.
func TestPlanWatchTick(t *testing.T) {
	h := watchedHistory("h", 3)
	baseline := WatchBaseline{History: "h", StepHashes: h.StepHashes()}
	type push struct{ items, from, to int }
	for name, tc := range map[string]struct {
		h            agytranscript.AgyHistory
		conversation string
		state        PaneWatchState
		baseline     *WatchBaseline
		want         []push
	}{
		"the subscriber has the first page":          {h, "c", PaneWatchState{}, nil, nil},
		"nothing new":                                {h, "c", sentAt(h, 3), nil, nil},
		"a step since":                               {h, "c", sentAt(h, 2), nil, []push{{1, 2, 3}}},
		"a step changed in place, and one since":     {watchedHistory("h", 4, 2), "c", sentAt(h, 3), nil, []push{{1, 3, 3}, {1, 3, 4}}},
		"another history":                            {watchedHistory("h2", 3), "c", sentAt(h, 3), nil, []push{{0, 3, 3}}},
		"a shorter history":                          {watchedHistory("h", 2), "c", sentAt(h, 3), nil, []push{{0, 2, 2}}},
		"the first conversation of a pane":           {h, "c", PaneWatchState{History: "notice", Since: 1}, nil, []push{{3, 0, 3}}},
		"a first conversation too long to send":      {watchedHistory("h", 600), "c", PaneWatchState{History: "notice", Since: 1}, nil, []push{{0, 600, 600}}},
		"a client of another history":                {h, "c", PaneWatchState{ClientHistory: "old", Since: 2}, nil, []push{{0, 3, 3}}},
		"a client gone on from, with a baseline":     {watchedHistory("h", 3, 1), "c", PaneWatchState{Since: 3}, &baseline, []push{{1, 3, 3}}},
		"a client gone on from, without one":         {h, "c", PaneWatchState{Since: 3}, nil, []push{{3, 3, 3}}},
		"a client gone on from, another baseline":    {h, "c", PaneWatchState{Since: 3}, &WatchBaseline{History: "older"}, []push{{0, 3, 3}}},
		"more than a page since":                     {watchedHistory("h", 1203), "c", sentAt(watchedHistory("h", 1203), 3), nil, []push{{500, 3, 503}, {500, 503, 1003}, {200, 1003, 1203}}},
		"a baseline does not matter once under way":  {h, "c", sentAt(h, 3), &WatchBaseline{History: "older"}, nil},
		"the placeholder of a pane with no history":  {PaneNotice("p"), "", PaneWatchState{}, nil, nil},
		"a conversation closed into the placeholder": {PaneNotice("p"), "", sentAt(h, 3), nil, []push{{0, 1, 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			var b WatchBaseline
			if tc.baseline != nil {
				b = *tc.baseline
			}
			plan := PlanWatchTick(tc.h, tc.conversation, tc.state, b, tc.baseline != nil)
			sent, got := plan.Start(), []push(nil)
			for batch := range plan.Batches() {
				if batch.Span().History != tc.h.Token() {
					t.Errorf("span of %q", batch.Span().History)
				}
				got, sent = append(got, push{len(batch.Items()), batch.Span().From, batch.Span().To}), batch.Next()
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("pushed %v, want %v", got, tc.want)
			}
			sent = plan.Done(sent, tc.conversation, nil)
			if sent.Since != tc.h.Seq() || sent.History != tc.h.Token() || sent.Conversation != tc.conversation || len(sent.StepHashes) != len(tc.h.StepHashes()) {
				t.Fatalf("after the tick: %+v", sent)
			}
			for batch := range PlanWatchTick(tc.h, tc.conversation, sent, b, tc.baseline != nil).Batches() {
				t.Fatalf("the next tick sends %+v again", batch.Span())
			}
		})
	}
}

// A push that fails leaves the watch where the last one that went through had it; the next tick goes on from there.
func TestPlanWatchTickGoesOnFromTheLastPush(t *testing.T) {
	h := watchedHistory("h", 1203)
	plan := PlanWatchTick(h, "c", sentAt(h, 3), WatchBaseline{}, false)
	sent := plan.Start()
	for batch := range plan.Batches() {
		sent = batch.Next()
		break // the second page is not delivered
	}
	if sent.Since != 503 {
		t.Fatalf("kept %d, want 503", sent.Since)
	}
	for batch := range PlanWatchTick(h, "c", sent, WatchBaseline{}, false).Batches() {
		if batch.Span().From != 503 {
			t.Fatalf("went on from %d, want 503", batch.Span().From)
		}
		break
	}

	// A reset not delivered is sent again, and the hashes of the history left behind are not compared with.
	reset := PlanWatchTick(watchedHistory("h2", 3), "c", sentAt(h, 3), WatchBaseline{}, false).Start()
	if reset.History != "h" || reset.StepHashes != nil {
		t.Fatalf("before the reset is sent: %+v", reset)
	}
}
