package node

import (
	"context"
	"iter"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/node/engineport"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/node/subagentlife/agentusage"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tmux"
	"github.com/nwverse/persona/server/internal/transcript"
)

// This file is the thin node-root side of the BotMux optional host (W8-2b-2, tracking #33387). The host implementation
// moved whole to server/internal/modules/engines-extra/botmuxhost behind the strongly typed engineport.Botmux seam.
// Only *Node wiring stays here: when the engines-extra module is built out or switched off, engineport.GetBotmux is
// absent, no BotMux host is registered and botmux.owner_candidates answers an empty list; the core node runs unchanged.

// botmuxPaneEnv is the variable botmux sets in the processes of a session: its id. It is the same wire literal the
// module's botmuxhost.PaneEnv reports; the node root keeps it for environment matching (claudebg.go).
const botmuxPaneEnv = "BOTMUX_SESSION_ID"

// botmuxServiceFor resolves the active engines-extra BotMux port. It is a package variable so node tests can substitute
// a fake without importing the optional module (the core never imports internal/modules).
var botmuxServiceFor = func() (engineport.Botmux, bool) {
	return engineport.GetBotmux(nodeModules())
}

// botmuxBin resolves the installed botmux CLI ("" when absent). Production backs it with the module's FindBin through
// the port; tests replace the variable to simulate an installed or absent CLI.
var botmuxBin = func() string {
	if b, ok := botmuxServiceFor(); ok {
		return b.FindBin()
	}
	return ""
}

// newBotmux builds a BotMux host through the port.
func newBotmux(bin string, logf func(format string, args ...any)) host.Host {
	b, ok := botmuxServiceFor()
	if !ok {
		return nil
	}
	return b.OpenHost(bin, logf)
}

// nodeHosts are the hosts a node drives: its engine's, and botmux's when botmux is installed and wanted (useBotmux).
func nodeHosts(engine string, botmux bool, logf func(format string, args ...any)) []host.Host {
	return nodeHostsFor(proto.EngineHostsOf(engine), botmux, logf)
}

// nodeHostsFor are a set's hosts, and botmux's as for nodeHosts.
func nodeHostsFor(c proto.EngineChoice, botmux bool, logf func(format string, args ...any)) []host.Host {
	hs := engineDrivers.hosts(c, logf)
	// tmux is not an engine to choose: it lists nothing and opens nothing. It is how a pane a Claude Code waits in is
	// read and answered (#2562), so it is always there, next to whichever engine the machine chose.
	hs = append(hs, termhost.NewTmuxHost(tmux.Client{}))
	if !botmux {
		return hs
	}
	if bin := botmuxBin(); bin != "" {
		if h := newBotmux(bin, logf); h != nil {
			hs = append(hs, h)
		}
	}
	return hs
}

// useBotmux lists this machine's botmux sessions, or stops (hub.json machines[].botmux): the hub's word in
// node.configure, or on as before when the hub lists sessions without having said (fallback: a hub older than the
// setting). Until one of them, botmux is not a host, so a machine turned off never runs botmux at all, not even while
// the node starts (and no list goes to the hub meanwhile: botmuxPending). Off, botmux is no host: no new `botmux
// observe`, no `botmux dashboard current` (one observe under way finishes, its answer dropped), and its sessions are
// out of the next list pushed, within a second; on, they come with the next refresh. The hub's word beats a fallback.
func (n *Node) useBotmux(on, fallback bool) {
	n.eng.mu.Lock()
	if !n.eng.botmux.Choose(on, fallback) {
		n.eng.mu.Unlock()
		return
	}
	removed := n.eng.botmux.Reconcile(n.hosts, botmuxBin(), func(bin string) host.Host { return newBotmux(bin, n.logf) })
	n.eng.mu.Unlock()
	if !removed {
		return
	}
	// Its sessions go now, not when the hosts next answer: a refresh nobody answers (herdr not running) keeps the
	// agents as they were. A refresh still asking botmux drops its answer (refreshHosts), so they do not come back.
	resolved := n.reports().ResolveCodexRows(nil)
	n.panes.RemoveBotmux(n.reports().SweepingGrants(resolved))
	n.inventory.BumpGeneration(&n.outsideListGen)
}

// botmuxPending: botmux is installed and the hub has not said yet whether its sessions are listed. No list goes to
// the hub until it has (publish): one without botmux's sessions would take them off the hub's list for the seconds
// before the word (node.info comes first), and their coming back would read as new turns. The hub lists the sessions
// right after its word.
func (n *Node) botmuxPending() bool {
	return n.eng.botmux.Pending() && botmuxBin() != ""
}

// setBotmuxOwner keeps the id the hub handed and gives it to the botmux host. Anything that is not a union_id clears
// it: a send never speaks for an id the node cannot vouch for.
func (n *Node) setBotmuxOwner(raw string) {
	id, ok := proto.ParseBotmuxOwnerUnionID(raw)
	if !ok {
		n.logf("botmux: ignoring a BotMux Owner Union ID that is not a union_id")
	}
	n.eng.mu.Lock()
	n.eng.botmux.SetOwner(n.hosts, id)
	n.eng.mu.Unlock()
}

// Settings' suggestions for the BotMux Owner Union ID, read-only (proto.MethodBotmuxOwnerCandidates).
func init() { nodeRPC(proto.MethodBotmuxOwnerCandidates, (*Node).botmuxOwnerSuggestions) }

// botmuxOwnerSuggestions answers botmux.owner_candidates: what this computer's bots.json names, none without botmux or
// the optional module.
func (n *Node) botmuxOwnerSuggestions(context.Context, struct{}) (proto.BotmuxOwnerCandidates, error) {
	empty := proto.BotmuxOwnerCandidates{Candidates: []proto.BotmuxOwnerCandidate{}}
	if botmuxBin() == "" {
		return empty, nil
	}
	b, ok := botmuxServiceFor()
	if !ok {
		return empty, nil
	}
	return b.OwnerCandidates(), nil
}

// botmuxRollouts reads only homes the CLI list owner can use this round.
func (n *Node) botmuxRollouts(kind string) iter.Seq[scan.Rollout] {
	return func(yield func(scan.Rollout) bool) {
		homes := []string{n.traexHome()}
		if kind == "codex" {
			homes = n.botmuxCodexHomes()
		}
		var pass *rolloutRound
		var deadline time.Time
		if kind == "codex" && n.codexPool != nil {
			pass = newListRound().rollouts
			pass.readHomesOf(n)
			deadline = time.Now().Add(n.CodexHomeListBudget())
		}
		for _, home := range homes {
			var list []codexhistory.Rollout
			if kind == "codex" && n.codexPool != nil {
				ok, absent, failure := n.codexHomeStatusWithFailure(home, deadline)
				if !ok || absent {
					if absent {
						failure = failure.WithReason(codexhome.ReasonAbsent)
					}
					pass.reads().MarkHomeUnavailable(home, failure)
					continue
				}
				list, ok = codexhistory.RolloutsIn(home, pass.reads())
				// The newest matching rollout determines pane identity. A refresh
				// may still discover a newer match for the same botmux session.
				if !ok || pass.reads().RefreshingRollouts(home) {
					continue
				}
			} else {
				list = codexhistory.Rollouts(home)
			}
			for _, r := range list {
				if !yield(scan.NewRollout(home, r.ID, r.Path, r.Cwd, r.Mtime, r.Sub)) {
					return
				}
			}
		}
	}
}

// botmuxCodexHomes are the Codex homes this node reads (codex_registry.go), ~/.codex among them.
func (n *Node) botmuxCodexHomes() []string {
	if n.codexPool == nil {
		return []string{n.codexHome()}
	}
	var homes []string
	for _, h := range append(n.codexPool.Inventory().Homes, n.codexHome()) {
		if h = canonicalCodexHome(h, n.home); h != "" && !slices.Contains(homes, h) {
			homes = append(homes, h)
		}
	}
	return homes
}

func (n *Node) botmuxHost() engineport.BotmuxHost {
	h, _ := n.hosts.Get(host.Botmux).(engineport.BotmuxHost)
	return h
}

func (n *Node) botmux() scan.Botmux { return scan.New(n.hosts, &n.panes).Botmux(n.codexPool) }

func (n *Node) RefreshWatchedBotmux(w *stream.Watch[watchCLI]) {
	if w == nil || w.Context() == nil || w.Context().Err() != nil || n.peer == nil {
		return
	}
	bmxSID, live := n.botmux().SessionID(w.ID())
	if !live || bmxSID == "" {
		return
	}
	h := n.botmuxHost()
	if h == nil {
		return
	}
	h.RefreshSessionTurnsAsync(w.Context(), bmxSID, func(previous []transcript.BotmuxTurn) {
		mu := n.output().Lock(w.ID())
		mu.Lock()
		defer mu.Unlock()
		n.mu.Lock()
		watched := n.watchBook.ActiveValue(w.ID()) == w
		n.mu.Unlock()
		current, live := n.botmux().SessionID(w.ID())
		if !watched || w.Context().Err() != nil || !live || current != bmxSID {
			return
		}
		items, history := w.File().LoadedItems()
		transcriptID := n.botmux().TranscriptID(w.ID())
		before := scan.DecorateTurns(items, previous, transcriptID)
		after := scan.DecorateTurns(items, h.CachedSessionTurns(bmxSID), transcriptID)
		changed := scan.ChangedItems(before, after)
		if len(changed) > 0 {
			agentusage.AgentUsage(w.File(), changed)
			changed = n.messages().Tag(w.ID(), w.File(), w.File().WithImages(changed))
			_ = n.peer.Notify("session.items", map[string]any{
				"session_id": w.ID(), "items": changed, "history": history,
			})
		}
	})
}

// botmuxRejection decodes the optional host's daemon and owner failures.
func botmuxRejection(err error) (app, why, reason string, down bool) {
	service, installed := botmuxServiceFor()
	if !installed {
		return "", "", "", false
	}
	if app, why, ok := service.DaemonDown(err); ok {
		return app, why, "", true
	}
	code, ok := service.OwnerRefusalKind(err)
	if !ok {
		return "", "", "", false
	}
	switch code {
	case engineport.BotmuxCodeOwnerUnresolved:
		reason = termflow.BotmuxOwnerUnresolvedReason
	case engineport.BotmuxCodeOwnerMismatch:
		reason = termflow.BotmuxOwnerMismatchReason
	default:
		reason = termflow.BotmuxOwnerRefusedReason
	}
	return "", "", reason, false
}

// ParkedPane recognizes an engine-owned session even when its row has expired.
func (n *Node) ParkedPane(ctx context.Context, id string) (string, bool) {
	if h := n.botmuxHost(); h != nil {
		if a, err := h.Agent(ctx, host.PaneRef{Kind: host.Botmux, ID: id}); err == nil && a != nil {
			return a.PaneID, true
		}
	}
	return "", false
}
