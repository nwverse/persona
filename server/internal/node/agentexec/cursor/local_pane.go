package cursor

import (
	"context"
	"encoding/json"
	"iter"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// ApplyHook records one pane hook event. The caller has already normalized the pane through its terminal host and
// performs the shared watcher/list notifications when changed is true.
func (c *Local) ApplyHook(raw json.RawMessage, requestedPane, home, preCompactPath string, bridge *ACPBridge,
	now time.Time, ownPane func(string) string) (paneOut string, ok, changed bool) {
	h, ok := ParseHookInput(raw)
	if !ok {
		return "", false, false
	}
	if h.IsPreCompact() {
		c.preCompact.Record(preCompactPath, h.Conversation(), h.PreCompactReport(), now, bridge)
		return "", true, false
	}
	if requestedPane == "" {
		return "", false, false
	}
	pane := ownPane(requestedPane)
	tp := SanitizeHookTranscriptPath(home, h.Conversation(), h.TranscriptPath())
	changed, ignore := c.panes.ApplyHook(pane, h, tp, now)
	return pane, true, changed && !ignore
}

// TranscriptOf finds the transcript path for a native conversation id.
func (c *Local) transcriptOf(home, native string) string { return c.panes.TranscriptOf(home, native) }

// LaunchRecord is the read-only slice of a session record Cursor needs to recognize a fresh Persona launch.
type LaunchRecord interface {
	StartedAt() time.Time
	Pane() string
	Cwd() string
}

func (c *Local) startOf(records func(string) (LaunchRecord, bool), id string, a host.Agent) (Launch, bool) {
	// A launch this node just started is fresher and more specific than any persisted session record.
	if l, ok := c.panes.LaunchOf(a.PaneID); ok {
		return l, true
	}
	if records == nil {
		return Launch{}, false
	}
	for _, key := range []string{id, light.OtherSessionID(cursorAgent, a.PaneID)} {
		if key == "" {
			continue
		}
		st, ok := records(key)
		if ok && !st.StartedAt().IsZero() && (st.Pane() == "" || st.Pane() == a.PaneID) {
			return NewLaunch(st.Cwd(), st.StartedAt().Add(-LaunchSlack)), true
		}
	}
	return Launch{}, false
}

// PaneSessionID answers the canonical id of a live Cursor pane. records supplies shared session-record views; all
// ordering between hook report, open files, launch state and title guesses is Cursor's.
func (c *Local) PaneSessionID(home string, a host.Agent, bound string, records func(string) (LaunchRecord, bool)) string {
	if r, ok := c.panes.Report(a.PaneID); ok {
		return IDPrefix + r.Conversation()
	}
	taken := c.panes.ClaimedElsewhere(a.PaneID)
	if native := c.panes.ProcessConversation(home, a.PaneID, a.ForegroundPID); native != "" && !taken[native] {
		return IDPrefix + native
	}
	if native, ok := ECursorNativeID(bound); ok && !c.panes.HasLaunch(a.PaneID) && !taken[native] {
		return IDPrefix + native
	}
	if native := c.guess(home, light.OtherSessionID(cursorAgent, a.PaneID), a, func(id string) (Launch, bool) { return c.startOf(records, id, a) }); native != "" {
		return IDPrefix + native
	}
	return ""
}

// PaneLink resolves the native conversation and transcript behind one listed pane or canonical id.
func (c *Local) PaneLink(home, id string, a host.Agent, records func(string) (LaunchRecord, bool)) (native, path string, ok bool) {
	if r, ok := c.panes.Report(a.PaneID); ok && !IsBotmux(a) {
		path := r.Path()
		if path == "" {
			path = c.transcriptOf(home, r.Conversation())
		}
		return r.Conversation(), path, true
	}
	if native, ok := ECursorNativeID(id); ok {
		return native, c.transcriptOf(home, native), true
	}
	if native := c.panes.ProcessConversation(home, a.PaneID, a.ForegroundPID); native != "" && !c.panes.ClaimedElsewhere(a.PaneID)[native] {
		return native, c.transcriptOf(home, native), true
	}
	if native = c.guess(home, id, a, func(key string) (Launch, bool) { return c.startOf(records, key, a) }); native == "" {
		return "", "", false
	}
	return native, c.transcriptOf(home, native), true
}

func (c *Local) guess(home, id string, a host.Agent, startOf func(string) (Launch, bool)) string {
	return c.panes.Guess(home, a.PaneID, a.Title, a.Cwd, func() (Launch, bool) {
		return startOf(id)
	})
}

// PaneSnapshot reads the conversation linked to a live pane.
func (c *Local) PaneSnapshot(home, id string, a host.Agent, records func(string) (LaunchRecord, bool)) (*Snapshot, error) {
	native, path, ok := c.PaneLink(home, id, a, records)
	if !ok || path == "" {
		return nil, &rpc.Error{Code: codeNotFound, Message: "Cursor CLI conversation not linked yet"}
	}
	return c.history.PaneSnapshot(a.PaneID, id, IDPrefix+native, path)
}

// DecoratePane completes the listed row from its linked conversation and returns the id history lists it under.
func (c *Local) DecoratePane(s *proto.Session, id string, a host.Agent, home string, records func(string) (LaunchRecord, bool)) string {
	native, path, ok := c.PaneLink(home, id, a, records)
	if !ok {
		return ""
	}
	listed := IDPrefix + native
	c.panes.DecoratePane(s, &c.history, a.PaneID, id, listed, path, snippet)
	return listed
}

// PaneStatus applies Cursor's turn and transcript-wait state to a live row.
func (c *Local) PaneStatus(home string, a host.Agent, baseStatus string, now time.Time, linkedPath func() string) string {
	return c.panes.Status(a, baseStatus, now, func(native string) string { return c.transcriptOf(home, native) }, linkedPath)
}

// PaneScreenReader reads a pane's visible screen. The node supplies the terminal-host read; Cursor parses it.
type PaneScreenReader func(ctx context.Context, pane string) (string, error)

// ApprovalCards lists permission cards on Cursor panes that liveStatus reports blocked. Only an unchanged occurrence
// keeps its original createdAt value; disappeared cards are forgotten.
func (c *Local) ApprovalCards(ctx context.Context, agents iter.Seq2[string, host.Agent],
	blocked func(session string, a host.Agent) bool, read PaneScreenReader) []proto.Interaction {
	now := time.Now()
	open := map[string]bool{}
	var out []proto.Interaction
	for id, a := range agents {
		if a.Agent != cursorAgent || !blocked(id, a) {
			continue
		}
		text, err := read(ctx, a.PaneID)
		if err != nil {
			continue
		}
		d := screen.ReadCursorApproval(text)
		if d == nil {
			continue
		}
		cardID := ApprovalID(id, d.Rev())
		createdAt := c.ask.CreatedAt(cardID, now)
		hooked := c.panes.PaneCommand(a.PaneID, now)
		ix := BuildApprovalCard(i18n.From(ctx), cursorAgent, id, a.Title, a.Cwd, cardID, d, hooked, createdAt, now)
		open[ix.ID] = true
		out = append(out, ix)
	}
	c.ask.Keep(open)
	return out
}
