package node

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/scan"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// screen reads the session's terminal. source "visible" is the screen; "recent" also reaches back into the pane's
// scrollback (the phone pages it: ask for more lines until fewer come back than were asked for). ansi keeps the colors
// (SGR escapes; rows end in \r\n).
func (n *Node) screen(ctx context.Context, id string, lines int, source string, ansi bool) (string, string, error) {
	text, status, _, err := n.readScreen(ctx, id, lines, source, ansi, false)
	return text, status, err
}

// readScreen is screen. card: a newer hub's read for a screen card (session.screen's "dialog"), which reads a
// permission prompt whose command starts above the bottom DialogLines rows from the whole pane when it shows all of it
// (cardScreen, #23323); without it a DialogLines read is the bottom rows, as an older hub's card was made from.
// The boolean marks a card capture whose approval is already handled by Codex's app-server.
func (n *Node) readScreen(ctx context.Context, id string, lines int, source string, ansi, card bool) (string, string, bool, error) {
	if n.isAssistantSession(id) {
		return "", proto.StatusIdle, false, nil // headless: no terminal; live text arrives as session.delta
	}
	source, lines = scan.ScreenRange(source, lines)
	a, ok := n.agent(id)
	if !ok {
		// A claude the user started in tmux has no host agent: its own record names the pane (#2562).
		if pane := n.OutsidePaneOf(id); pane != "" {
			text, status, err := n.readOutsideScreen(ctx, id, pane, source, lines, ansi, card)
			return text, status, false, err
		}
		pane, err := n.terminalPane(ctx, id) // also a "pane:" address (panes.go)
		if err != nil {
			return "", proto.StatusOffline, false, nil
		}
		a, _ = n.agent(id)
		a.PaneID = pane
	}
	if source == "recent" {
		// A host that keeps the output apart from the screen (Orca): its earlier output above the screen, as herdr's
		// "recent" read gives its scrollback.
		if text, ok := scan.New(n.hosts, &n.panes).Recent(ctx, a.PaneID, lines, ansi); ok {
			return text, a.AgentStatus, false, nil
		}
	}
	if ansi && n.plainScreen(a.PaneID) {
		// No colors in this host: the plain rows, ended as colored ones are.
		text, err := n.readPane(ctx, a.PaneID, source, lines)
		if err == nil && text != "" {
			text = strings.ReplaceAll(strings.TrimRight(text, "\n"), "\n", "\r\n") + "\r\n"
		}
		return text, a.AgentStatus, false, err
	}
	if ansi {
		text, err := n.ReadPaneANSI(ctx, a.PaneID, source, lines)
		return text, a.AgentStatus, false, err
	}
	if lines == screen.DialogLines && source == "visible" { // a screen card's read: what the answer will read too (#6318)
		classify := card && codexask.LiveApprovalPane(a)
		var checkpoint uint64
		if classify {
			checkpoint = n.questionBook.ChildApprovalCheckpoint()
		}
		text, err := n.dialogRead(card)(ctx, a.PaneID)
		owned := err == nil && classify && n.codexQuestions().OwnsApprovalScreen(id, a, n.codexQuestions().ApprovalCardView(ctx, a.PaneID, text), checkpoint)
		return text, a.AgentStatus, owned, err
	}
	text, err := n.readPane(ctx, a.PaneID, source, lines)
	return text, a.AgentStatus, false, err
}

// readOutsideScreen reads the pane of a claude no host lists as an agent (a Claude Code the user started in tmux,
// #2562): the same reads a host agent's pane gets, with the status its own record gives it.
func (n *Node) readOutsideScreen(ctx context.Context, id, pane, source string, lines int, ansi, card bool) (string, string, error) {
	status := proto.StatusUnknown
	if c, ok := n.outsideClaude(id); ok {
		if s := claude.MapBgStatus(c.Status); s != "" {
			status = s
		}
	}
	if ansi && n.plainScreen(pane) {
		text, err := n.readPane(ctx, pane, source, lines)
		if err == nil && text != "" {
			text = strings.ReplaceAll(strings.TrimRight(text, "\n"), "\n", "\r\n") + "\r\n"
		}
		return text, status, err
	}
	if ansi {
		text, err := n.ReadPaneANSI(ctx, pane, source, lines)
		return text, status, err
	}
	if lines == screen.DialogLines && source == "visible" { // a screen card's read: what the answer will read too
		text, err := n.dialogRead(card)(ctx, pane)
		return text, status, err
	}
	text, err := n.readPane(ctx, pane, source, lines)
	return text, status, err
}

func (n *Node) screenBefore(ctx context.Context, id string, anchor []string, lines, loaded int, ansi bool) (any, error) {
	a, ok := n.agent(id)
	if !ok {
		pane, err := n.terminalPane(ctx, id) // also a "pane:" address (panes.go)
		if err != nil {
			return nil, err
		}
		a, _ = n.agent(id)
		a.PaneID = pane
	}
	return scan.New(n.hosts, &n.panes).Before(ctx, a.PaneID, anchor, lines, loaded, ansi, n.ReadPaneANSI)
}

// screenRefresh is how often a client watching the session's screen may read it again, in milliseconds (0: the usual
// once a second): the pane's host's own pace (host.QuickScreen) when its screen read is cheap. A client reads this
// often only while the screen changes.
func (n *Node) screenRefresh(id string) int64 {
	pane := ""
	if a, ok := n.agent(id); ok {
		pane = a.PaneID
	} else if p, ok := strings.CutPrefix(id, scan.PanePrefix); ok {
		pane = p
	} else if p, ok := n.reclaimer().KeptPane(id); ok {
		pane = p.PaneID
	}
	return scan.New(n.hosts, &n.panes).ScreenRefresh(pane)
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
