package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/ultracode"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
)

// ultraSwitches acts on the ultracode switches of this connection's sessions.
func (n *Node) ultraSwitches() ultracode.Switches {
	p := ultracodePort{n: n}
	return ultracode.New(&n.ultracodeBook, n.state, p, p, p)
}

// ultracodePort answers what the ultracode switches ask of the node; with a pass, from that pass of the session list.
type ultracodePort struct {
	n    *Node
	pass *listRound
}

func (p ultracodePort) IsAssistant(id string) bool { return p.n.isAssistantSessionIn(id, p.pass) }

func (p ultracodePort) Evidence(id string) ultracode.Evidence {
	var m metadata.Meta
	path := p.n.transcriptPathIn(id, p.pass)
	if path != "" {
		if st, err := p.pass.files().Stat(path); err == nil {
			m = p.n.metadata().Read(path, st)
		}
	}
	return ultracode.NewEvidence(path, m.Tail().Ultracode, m.Tail().UltracodeAt, m.Tail().Version, m.Tail().VersionAt, p.n.shownModel(id, m.Tail().Model), m.Pending())
}

func (p ultracodePort) Agent(id string) (host.Agent, bool) { return p.n.agent(id) }

func (p ultracodePort) IsGuest(ctx context.Context, id string) (bool, error) {
	if err := p.n.awaitStateLoaded(ctx); err != nil {
		return false, err
	}
	guest, _, _, _, _ := p.n.guests(nil).Resolve(id, "")
	return guest, nil
}

func (p ultracodePort) InputTurn(ctx context.Context, id string) (func(), error) {
	return p.n.execution().InputTurn(ctx, id, &p.n.sessionLaunch, p.n.books().Switches())
}

func (p ultracodePort) Pane(ctx context.Context, id string) (string, error) {
	pane, err := p.n.terminalRoutes().PaneFor(ctx, id)
	if err != nil {
		return "", p.n.noPaneForModes(id)
	}
	return pane, nil
}

func (p ultracodePort) Notify(asked bool) {
	if asked {
		p.n.notifySessions()
		return
	}
	list, incomplete := p.n.listing().Snapshot(context.Background(), false)
	p.n.publisher().Publish(list, incomplete)
}

func (p ultracodePort) DrivesScreen(pane string) bool { return p.n.paneIO().TypesInto(pane) }

func (p ultracodePort) CheckBox(ctx context.Context, pane string) error {
	return p.n.terminalInput().Check(ctx, pane, p.n.cli("claude"), inputwire.SendOptions{})
}

func (p ultracodePort) ReadPane(ctx context.Context, pane string) (string, error) {
	return p.n.readPane(ctx, pane, "visible", 60)
}

func (p ultracodePort) Type(ctx context.Context, pane, text string) (refused, err error) {
	if err := p.n.terminalInput().Prompt(ctx, pane, text); err != nil {
		return termflow.Botmux(botmuxRejection).Refusal(err), err
	}
	p.n.execution().Input().Typed(pane, text)
	return nil, nil
}

func (p ultracodePort) StartsIn(ctx context.Context) (version string, onScreen bool) {
	if h := p.n.defaultHost(); h != nil && !termflow.DrivesScreen(h) {
		return "", false
	}
	return p.n.claudeV.get(ctx), true
}

func (p ultracodePort) TakeBigRead() (done func()) {
	return metadata.TakeSlot()
}

// checkUltracodeStart asks the CLI a new session runs whether it can start with ultracode on.
func (n *Node) checkUltracodeStart(ctx context.Context, kind string) error {
	return n.cli(kind).checkUltracodeStart(ctx)
}

func (c claudeCLI) checkUltracodeStart(ctx context.Context) error {
	return c.n.ultraSwitches().CheckStart(ctx)
}
