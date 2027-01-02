package node

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/stream"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A runtime that runs Claude Code through its SDK (Paseo, docs/integrations/paseo.md) has sessions whose conversation is an
// ordinary Claude transcript on this machine. Its row names that transcript (runtime.sessions' transcript: the Claude
// session id), and the node serves the session's content from it as for an agent in a terminal — items, images, the
// watch, the session info, subagents: the same parser and the same rendering as in herdr. The runtime keeps the rest
// (status, sending, interrupting, cards, modes) and pushes the live text (session.delta) while the phone watches. The
// transcript's own row (a Claude session not running in any pane: "Not running") is not listed beside it. A transcript this
// node cannot find (a config directory it does not know) leaves the content to the runtime.

// namesTranscript: a row of session id names Claude session t as its transcript.
func namesTranscript(id, t string) bool {
	return t != "" && validID(t) && runtimeowner.ValidID(id)
}

// backgroundHeldOf is the background tasks the runtime answering for session id still holds for it, as its last list
// said (background_held); ok is false when that row said nothing, and for a session no runtime answers for now.

const backgroundHeldMost = runtimeextras.BackgroundHeldMost

func cleanBackgroundHeld(ids []string) []string { return runtimeextras.CleanBackgroundHeld(ids) }

// endUnheldBackground ends the background commands and Monitors of s, a runtime session whose turn is over, that the
// runtime no longer holds (#31310).
func endUnheldBackground(s *proto.Session, held []string, at time.Time) {
	if gone := runtimeextras.UnheldBackgroundEndTimes(s, held, at, subagentlife.LastOutput); len(gone) > 0 {
		subagentlife.EndGone(s, gone)
	}
}

// earlierOf is the Claude sessions the conversation of session id ran in before its transcript, newest first, as the
// runtime answering for it lists it, or as a runtime that left listed it last (runtimeaway.go); nil for any other.

// FoundTranscripts keeps the transcripts this machine has. One not written yet (a session's first turn just started,
// or a config directory the node does not know) leaves the session's content with the runtime until it is there; the
// next list that names it then moves the session to it (transcriptMoved).
func (port runtimeReports) FoundTranscripts(m map[string]string) map[string]string {
	n := port.n

	for id, t := range m {
		if n.TranscriptPath(t) == "" {
			delete(m, id)
		}
	}
	return m
}

// setTranscriptsLocked replaces the transcripts this runtime's sessions are in and returns the sessions whose
// transcript changed (a new one, another one, or none any more). Callers hold h.mu.

// transcriptOf is the Claude session holding the conversation of session id, as the runtime answering for it lists it,
// or as a runtime that left listed it last (runtimeaway.go); "" for any other session. A subagent of such a session
// ("<session>@<agent>") is not one: callers split it.

// runsTranscript is h's session whose conversation is Claude session t, as h lists it: ok is false when none of its
// rows names t. Of two that do, the one used last.

// t3codeThreadOf is the T3 Code thread live claude c runs (a thread on Claude): the T3 Code bridge's one row naming c's
// Claude session as its transcript, when the running T3 server started c directly or through its launcher.
// Return "" for ambiguous rows or a Claude elsewhere resuming the session, including a nested Claude.
func (n *Node) t3codeThreadOf(c claudeProc, parent func(int) (int, error)) string {
	if c.SessionID == "" {
		return ""
	}
	row, _ := n.runtimes.T3CodeRowOf(c.SessionID, "")
	if row == "" {
		return ""
	}
	st, ok := t3code.ServerOf(t3code.Home())
	if !ok || !st.LaunchedClaude(c.pid, parent, processArgv, processExecutable) {
		return ""
	}
	return row
}

// runtimeTranscript is the transcript the node serves session id's content from: its runtime names one and this
// machine has it. A subagent ("<session>@<agent>") goes with its session.
func (n *Node) runtimeTranscript(id string) string {
	parent := id
	if p, _, ok := strings.Cut(id, stream.SubagentSep); ok {
		parent = p
	}
	t := n.runtimes.TranscriptOf(parent)
	if t == "" || n.TranscriptPath(t) == "" {
		return ""
	}
	return t
}

// transcriptCalls are the calls about a session that its transcript answers when the runtime names one.
var transcriptCalls = map[string]bool{"session.items": true, "session.item": true, "session.image": true, "session.visualization": true,
	proto.MethodSessionInputPreviews: true, proto.MethodSessionItemsWindow: true}

// runtimeTranscriptCall serves the watch and the session info of a session of h whose conversation is a transcript
// here (runtimeTranscript); handled is false for the calls the runtime answers as for any of its sessions.
func (n *Node) runtimeTranscriptCall(ctx context.Context, h *runtimeowner.Conn, method string, p runtimeCallParams,
	call func(m string, params any) (json.RawMessage, error)) (res any, err error, handled bool) {
	parent, _, sub := strings.Cut(p.SessionID, stream.SubagentSep)
	switch {
	case method == "session.watch":
		// The transcript's lines from the node, the live text from the runtime (it pushes no items for this session).
		connCtx := rpc.ConnContext(ctx)
		if err := n.WatchFor(connCtx, p.SessionID, p.SinceSeq); err != nil {
			return nil, err, true
		}
		if !sub {
			attempt, ok := n.hubWatches().Watch(h.Serial(), p.SessionID, 0, "", connCtx)
			if !ok {
				return nil, sessionexec.ErrStaleGeneration, true
			}
			if _, err := call("session.watch", map[string]any{"session_id": p.SessionID, "since_seq": 0, "transcript": true}); err != nil {
				n.logf("runtime %s: watch %s: %v", h.ID(), p.SessionID, err)
				attempt.Failed()
			}
		}
		return runtimeextras.OKResult(nil), nil, true
	case method == "session.unwatch":
		n.unwatch(p.SessionID)
		if !sub {
			if !n.hubWatches().Unwatch(p.SessionID) {
				return nil, sessionexec.ErrStaleGeneration, true
			}
			_, _ = call("session.unwatch", map[string]any{"session_id": p.SessionID})
		}
		return runtimeextras.OKResult(nil), nil, true
	case method == proto.MethodSessionSwarm:
		return proto.EmptySwarmBoard(p.SessionID), nil, true
	case method == "session.info":
		info, err := n.sessionInfo(ctx, p.SessionID)
		if err != nil || sub {
			return info, err, true
		}
		// What the runtime runs the session with now: a change from the phone shows before the next prompt.
		if s, ok := h.Row(parent); ok {
			for k, v := range map[string]string{"model": s.Model, "permission_mode": s.PermissionMode, "effort": s.Effort} {
				if v != "" {
					info[k] = v
				}
			}
		}
		return info, nil, true
	}
	return nil, nil, false
}

// transcriptMoved follows a session whose transcript the runtime changed (it names one now, another one, or none
// any more: a session created from the phone has none until its first turn): what the node read of the old one goes,
// and while the hub watches the session the watch moves to where its items come from now. The pushes from there carry
// another history, so the apps take the conversation again from the start (docs/protocol/protocol.md "Continuity of items").
//
// attempt is the request h is due for the same list anyway (takeSessionList). It says where the content is now, so h is
// asked once; without one h is asked here, unless the watch's hub connection is gone.
func (n *Node) transcriptMoved(h *runtimeowner.Conn, id string, attempt runtimereg.Attempt) {
	n.forgetFile(id)
	book := n.hubWatches()
	parent, watched := book.Watched(id)
	if !watched {
		return
	}
	n.unwatch(id)
	if parent != nil && n.runtimeTranscript(id) != "" {
		if err := n.WatchFor(parent, id, 0); err != nil {
			n.logf("runtime %s: watch %s's transcript: %v", h.ID(), id, err)
		}
	}
	if attempt == (runtimereg.Attempt{}) {
		attempt, _ = book.Moved(h.Serial(), id)
	}
	go n.runtimeWatch(h, id, attempt)
}

// forgetFile drops what was read of session id's transcript (it moved to another file).
func (n *Node) forgetFile(id string) {
	n.mu.Lock()
	n.localTranscripts.Files().Delete(id)
	n.localTranscripts.Paths().Delete(id)
	n.localTranscripts.Paths().ForgetFresh(id)
	n.mu.Unlock()
}

// mergeRuntimeTranscript completes the row of a runtime session whose conversation is a transcript on this machine
// with what the transcript says, as for an agent in a terminal: the last words, what it is doing, background tasks,
// subagents, the revision the apps pull on. The runtime's status, title, model and modes stay, and so does the
// background work it lists itself, beside the transcript's: what the runtime started for the session outside Claude
// Code (Paseo: the agents this one created, #4494). Returns the Claude session id the transcript is (its own row is
// left out of the list), "" when the row has none here.
func (n *Node) mergeRuntimeTranscript(s *proto.Session) string {
	t := n.runtimes.TranscriptOf(s.SessionID)
	if t == "" {
		return ""
	}
	p := n.TranscriptPath(s.SessionID)
	if p == "" {
		return ""
	}
	st, err := os.Stat(p)
	if err != nil {
		return ""
	}
	m := n.metadata().ForRow(p, st, s)
	if s.Title == "" || s.Title == "Claude Code" {
		s.Title = m.Tail().Title
	}
	if s.Model == "" {
		s.Model = m.Tail().Model
	}
	if s.PermissionMode == "" && s.Effort == "" {
		s.PermissionMode, s.Effort = n.currentModes(s.SessionID, m)
	}
	n.setRuntimeSessionContext(s, m)
	s.ModelFallback = m.Tail().ModelFallback
	if words := metadata.Snippet(m.Tail().LastText); words != "" {
		s.LastText = words
	}
	m.PutQuietEnd(s)
	s.Rev = st.Size()
	if u := metadata.LastUsed(m, st); u.After(s.UpdatedAt) {
		s.UpdatedAt = u.UTC()
	}
	m.PutActivity(s)
	s.WokeByTask = m.Tail().Wake
	runtimeextras.TranscriptQueue(s, m.Tail().Queue, m.Tail().QueuedInternal)
	own := s.Background
	n.setBackground(s, m)                                         // as for a pane's session: its workflows, and the background tasks not shown as them
	if held, ok := n.runtimes.BackgroundHeldOf(s.SessionID); ok { // …less those the runtime ended (#31310)
		endUnheldBackground(s, held, s.UpdatedAt)
	}
	// Paseo's native inventory can name the same Claude task as the transcript. Keep the transcript's richer
	// details (including its local output file), and add only work it does not already describe.
	s.Background = runtimeextras.MergeUniqueBackground(s.Background, own)
	s.Loop, s.Goal, s.Plan = m.Loop(), m.Goal(), m.Plan()
	s.Subagents = n.subagentsInPass(s.SessionID, nil)
	return t
}
