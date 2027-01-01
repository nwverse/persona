package node

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Codex panes on a shared app-server (docs/integrations/codex.md "Sessions on the daemon"). From 0.163 a plain `codex` runs its thread on
// the shared daemon (<CODEX_HOME>/app-server-control/app-server-control.sock) and its TUI is one client of it; the
// node keeps a connection to every app-server it finds (codex_remote.go). A herdr pane whose thread is loaded on one is
// joined — Persona becomes a second client of that thread, asking it for nothing and changing none of its settings —
// and from then on the thread's questions, approvals and the phone's messages go through the protocol: whoever answers
// first wins, and serverRequest/resolved takes the other side's card away. A pane that is not on one (a launcher with
// -c, a session running in its own process, 0.153 without a daemon, a compatible CLI) keeps the terminal route (codexask.go); so
// does a joined one whose app-server goes away, until it is back.

// CodexExits returns the node's Codex exit-release book, or nil when Codex is uninitialized.
func (n *Node) CodexExits() *codexdaemon.ExitBook {
	if n == nil || n.codexPool == nil {
		return nil
	}
	return n.codexPool.Exits()
}

// codexReplyRemote answers async questions of a joined thread: the same reply envelope as typed into its box
// (codexReply), sent as a message through the app-server — the TUI's box and anything drafted in it stay as they are.
func (n *Node) codexReplyRemote(ctx context.Context, session string, card *codexCard, r proto.Resolution) error {
	var replies []transcript.CodexReply
	for _, q := range card.ask.Questions {
		if a := strings.TrimSpace(r.Answers[q.Question]); a != "" {
			replies = append(replies, transcript.CodexReply{QuestionItemID: transcript.QuestionItemID(card.ask.CallID, q.Index), Question: q.Question, Answer: a})
		}
	}
	if len(replies) == 0 {
		return errors.New("没有回答任何一道题")
	}
	if err := n.codexPool.Send(ctx, session, transcript.CodexReplyMessage(replies), nil); err != nil {
		return err
	}
	return n.codexTaken(ctx, session, card, nil)
}
