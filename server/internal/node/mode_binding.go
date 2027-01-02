package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

type modeStore struct{ n *Node }

func (n *Node) terminalModes() codexterminal.Modes {
	return codexterminal.Modes{
		Discovery: launchDiscovery{n},
		Identity:  n.identityReader(),
		Composer:  n.composer(),
		Rows:      terminalPaneHost{n},
		Panes:     &n.panes,
		Exec:      n.execution(),
		Managed:   &n.managed,
		UserHome:  n.home,
		HasHost:   n.hosts != nil,
		Meta:      modeStore{n},
		Edits:     terminalPaneHost{n},
	}
}

func terminalFacts(meta metadata.Meta) codexterminal.ModeFacts {
	m := meta.Tail()
	return codexterminal.ModeFacts{
		Model:         m.Model,
		Effort:        m.Effort,
		ServiceTier:   m.ServiceTier,
		ModelAt:       m.ModelAt,
		ServiceTierAt: m.ServiceTierAt,
		Start:         m.Start,
		Speed:         m.Speed,
	}
}

func (p modeStore) Forget(id string) { p.n.forgetMeta(p.n.TranscriptPath(id)) }
func (p modeStore) Read(id string) codexterminal.ModeFacts {
	return terminalFacts(p.n.metaOf(id))
}
func (p modeStore) NoteModel(id, model, effort string)   { p.n.noteModel(id, model, effort) }
func (p modeStore) SpeedAvailable(s *proto.Session) bool { return p.n.terminalSpeedAvailable(s) }
func (p terminalPaneHost) Prompt(ctx context.Context, pane, cmd string) error {
	return p.n.terminalInput().Prompt(ctx, pane, cmd)
}

func (p terminalPaneHost) DeliveryRefusal(err error) error {
	return termflow.Botmux(botmuxRejection).Refusal(err)
}
func (p terminalPaneHost) PaneProcesses(ctx context.Context, pane string) ([]int, error) {
	return p.n.paneProcesses(ctx, pane)
}

func (p terminalPaneHost) Program(argv0 string) string { return progName(argv0) }
func (n *Node) ScanRolloutFiles(ps []codexdiscovery.Process) (map[int][]string, bool) {
	return scanOpenRolloutsOS(ps)
}

func (terminalPaneHost) ProcessArgv(pid int) ([]string, error) { return processArgv(pid) }
