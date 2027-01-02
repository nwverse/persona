// Package suggestion owns the action on a current Inbox suggestion: validation already happened at the HTTP edge,
// and here the confirmation preview, reply policy authorization, ledger response and the kind-specific execution
// (Agent, handoff or to-do) run in one order. The root performs the actual Agent/handoff/to-do side effects through
// Host and owns the request DTO decoding.
//
//persona:layer application
package suggestion

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/confirm"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/senders"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/replyflow"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Actions on a suggestion.
const (
	Confirm  = "confirm"
	Reject   = "reject"
	Instruct = "instruct"
)

// Request is the action's fields the flow reads. NewRequest builds it from the root's HTTP DTO.
type Request struct {
	version           int
	action            string
	text              *string
	changes           *[]assistantwire.DocChange
	due               *string
	section           *string
	startNew          *bool
	readonly          *bool
	clientID          string
	selectedSender    proto.SenderKey
	acknowledgeTarget string
}

// NewRequest builds one suggestion action.
func NewRequest(version int, action string, text *string, changes *[]assistantwire.DocChange, due, section *string,
	startNew, readonly *bool, clientID string, sender proto.SenderKey, ack string) Request {
	return Request{version: version, action: action, text: text, changes: changes, due: due, section: section,
		startNew: startNew, readonly: readonly, clientID: clientID, selectedSender: sender, acknowledgeTarget: ack}
}

// Host supplies the configuration and the kind-specific execution the root owns.
type Host interface {
	Config(ctx context.Context) assistantwire.InboxConfig
	FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error)
	TellSoon(ctx context.Context, r ledger.Ref)
	TellHandoff(ctx context.Context, id, title string, to assistantwire.SessionRef, note record.InboxNote)
	SettleArchived(ctx context.Context, id string)
	ConfirmHandedAgent(ctx context.Context, r ledger.Ref, g *record.InboxSuggestion, text string, edited bool,
		startNew, readonly *bool, to assistantwire.SessionRef, title string) (record.InboxItem, error)
	StartAgent(ctx context.Context, r ledger.Ref, g *record.InboxSuggestion, text string, edited, auto bool,
		startNew, readonly *bool) (record.InboxItem, error)
	ConfirmHandoff(ctx context.Context, r ledger.Ref, g *record.InboxSuggestion, text string, edited bool, clientID string) (record.InboxItem, error)
	ConfirmTodo(ctx context.Context, r ledger.Ref, text, due string, fields db.PersonalTodoFieldsEdit, note *string) (record.InboxItem, error)
	TodoFields(section *string) (db.PersonalTodoFieldsEdit, error)
}

// Suggestions executes actions over the ledger and reply flow.
type Suggestions struct {
	book  *ledger.Book
	gates *assist.ReplyGates
	reply *replyflow.Flow
	host  Host
}

// New binds the action flow to the ledger, policy gates, reply send flow and root execution ports.
func New(book *ledger.Book, gates *assist.ReplyGates, reply *replyflow.Flow, host Host) *Suggestions {
	return &Suggestions{book: book, gates: gates, reply: reply, host: host}
}

// Act confirms, rejects or answers the item's current suggestion at the version the user saw. An instruction at
// version 0 is also accepted when no suggestion is current. full is false for an answer-only device (the watch).
func (s *Suggestions) Act(ctx context.Context, id string, in Request, full bool) (record.InboxItem, error) {
	ackTarget, err := inboxcontext.ValidateSuggestionActionFields(in.action, Confirm, in.acknowledgeTarget, in.selectedSender != "", full,
		func() bool { return senders.ValidKey(in.selectedSender) }, requestrole.ErrAnswerOnly, record.ErrInvalidSender, record.ErrSuggestionStale)
	if err != nil {
		return record.InboxItem{}, err
	}
	inboxCfg := s.host.Config(ctx)
	haveFreshCfg := false
	var preVeto *record.InboxReplyPolicySnapshot
	var vetoErr error
	b := s.book
	if in.action == Confirm {
		p, out, err := b.PreviewConfirm(id, in.version, in.text, in.selectedSender, in.changes)
		if err != nil {
			return out, err
		}
		if p.Covered() {
			if inboxCfg, preVeto, vetoErr, out, err = confirm.Authorize(ctx, b, s.gates, s.host.FreshConfig,
				id, in.version, in.action, in.text, full, p); err != nil {
				return out, err
			}
			haveFreshCfg = true
		} else if p.Found() {
			// Local to-do/conclusion operations need fresh configuration only when a visibility boundary is configured.
			// With no such boundary, retain upstream's behavior during a reply-policy configuration outage.
			freshCfg, err := s.host.FreshConfig(ctx)
			if err == nil {
				inboxCfg, haveFreshCfg = freshCfg, true
			} else if inboxCfg.Visibility != nil {
				return record.InboxItem{}, record.ErrCannotReply
			}
		}
	}
	answer := ledger.NewResponse(in.version, in.text, ledger.NewReplyRules(inboxCfg.ReplyPolicy, inboxCfg.Visibility)).AcknowledgeTarget(ackTarget)
	if !full {
		answer = answer.AnswerOnly(haveFreshCfg && !inboxCfg.AgentPrefixesUnreadable, inboxCfg.AgentPrefixes)
	}
	var todoFields db.PersonalTodoFieldsEdit
	var fieldsErr error
	if in.action == Confirm {
		replyReq := replyflow.NewConfirmRequest(in.version, in.clientID, in.selectedSender, in.changes, in.acknowledgeTarget)
		if out, reply, err := s.reply.ConfirmReply(ctx, id, answer, replyReq, preVeto, vetoErr); reply {
			return out, err
		}
		if in.selectedSender != "" {
			out, _ := b.SnapshotItemListed(id)
			return out, record.ErrInvalidSender
		}
		todoFields, fieldsErr = s.host.TodoFields(in.section)
	}
	a, out, err := b.Respond(ctx, id, in.action, answer, inboxCfg.Agent.Enabled, fieldsErr)
	if err != nil {
		return out, err
	}
	r := a.Ref()
	g := a.Suggestion()
	to, note, title := a.Handed()
	if !a.Execute() {
		if a.Tell() {
			s.host.TellSoon(ctx, r)
		}
		if note != nil {
			s.host.TellHandoff(ctx, id, title, *to, *note)
		}
		if a.Archived() {
			s.host.SettleArchived(ctx, id)
		}
		return out, nil
	}
	text, edited := a.Text()
	switch {
	case g.Kind == record.SuggestAgent && to != nil:
		return s.host.ConfirmHandedAgent(ctx, r, g, text, edited, in.startNew, in.readonly, *to, title)
	case g.Kind == record.SuggestAgent:
		return s.host.StartAgent(ctx, r, g, text, edited, false, in.startNew, in.readonly)
	case g.Kind == record.SuggestHandoff:
		return s.host.ConfirmHandoff(ctx, r, g, text, edited, in.clientID)
	case g.Kind == record.SuggestTodo:
		due := g.Due
		if in.due != nil {
			due = strings.TrimSpace(*in.due)
		}
		out, err := s.host.ConfirmTodo(ctx, r, text, due, todoFields, a.Note())
		if err != nil {
			b.GiveBack(r, g)
		}
		return out, err
	}
	return record.InboxItem{}, record.ErrSuggestionStale
}
