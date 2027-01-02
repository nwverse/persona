package sessionlist

import (
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

type reportedIDs struct{}

func (reportedIDs) RuntimePaneSession(a host.Agent) string { return a.SessionID() }

// An earlier source wins even when its pane was the last in the survey. An
// offline BotMux reference cannot overwrite a live row on the retry either.
func TestClaimUsesSourcePriorityAcrossSurveys(t *testing.T) {
	const id = "ab000000-0000-4000-8000-000000000001"
	row := func(name, pane string) host.Agent {
		return host.Agent{Agent: name, PaneID: pane, AgentStatus: proto.StatusWorking,
			AgentSession: &host.AgentSession{Kind: "id", Value: id}}
	}
	native, family, plugin := row("claude", "w1:p1"), row("pi", "w1:p2"), row("opencode", "w1:p3")
	for _, tc := range []struct {
		agents []host.Agent
		want   string
	}{
		{[]host.Agent{plugin, family, native}, native.PaneID},
		{[]host.Agent{native, family, plugin}, native.PaneID},
		{[]host.Agent{plugin, family}, family.PaneID},
		{[]host.Agent{family, plugin}, family.PaneID},
	} {
		var policy Book
		var book panes.PaneBook
		bot := host.Agent{Agent: "codex", PaneID: host.Botmux + ":chat", AgentStatus: proto.StatusOffline}
		claims := policy.Claim(&sync.Mutex{}, &book, &scan.Processes{}, &Ownership{}, nil,
			append(tc.agents, bot), nil, nil, nil, nil, map[string]string{bot.PaneID: id}, nil, reportedIDs{}, nil, "", nil)
		resolve := func() Decision {
			return claims.Resolve(book.View(), &codexhome.PaneTracker{}, codexhome.PaneUpdate{}, nil, nil, time.Time{}, codexterminal.WaitDriver{}, codexterminal.Identity{})
		}
		first := resolve().Rows()
		if len(first) != 1 || first[id].PaneID != tc.want {
			t.Fatalf("claim = %v, want only pane %s", first, tc.want)
		}
		delete(first, id)
		if retry := resolve().Rows(); len(retry) != 1 || retry[id].PaneID != tc.want {
			t.Fatalf("retried claim = %v, want only pane %s", retry, tc.want)
		}
	}
}
