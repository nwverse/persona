package cursor

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/keyqueue"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

const approvalPollStep = 350 * time.Millisecond

// ApprovalAnswerDeps are the terminal actions around Cursor's approval decision. WriteRelease serializes the answer
// with other writes to the same session; IO presses keys and sends a decline follow-up; Sent records the follow-up.
// ApprovalPaneIO performs only the two terminal actions an answer needs.
type ApprovalPaneIO interface {
	SendKeys(ctx context.Context, pane string, keys ...string) error
	HostPrompt(ctx context.Context, pane, text string) error
}

// ApprovalSent records when a decline follow-up was typed into a pane.
type ApprovalSent interface {
	Mark(pane string, at time.Time)
}

// Answer validates that the approval is still the occurrence and revision shown to the user, presses the selected
// option, waits for the box to close, and sends a decline message when one was supplied.
func (c *Local) Answer(ctx context.Context, session, id string, createdAt time.Time, r proto.Resolution,
	lookupAgent func() (host.Agent, bool), read PaneScreenReader, writes *keyqueue.Queue,
	io ApprovalPaneIO, sent ApprovalSent, hold, dismiss func(session, id string)) error {
	lang := i18n.From(ctx)
	changed := func() error {
		return sessionexec.Refusal(screen.PromptChanged, i18n.T(lang, "node-cursor.approval_changed"), nil)
	}
	if r.Dismiss {
		dismiss(session, id)
		return nil
	}
	if r.Allow == nil {
		return sessionexec.Refusal("answer_invalid", i18n.T(lang, "node-cursor.approval_no_choice"), nil)
	}
	if writes != nil {
		defer writes.Take(session)()
	}
	a, agentOK := lookupAgent()
	if !agentOK || a.Agent != cursorAgent {
		return changed()
	}
	if at, ok := c.ask.Seen(id); !createdAt.IsZero() && (!ok || !at.Equal(createdAt)) {
		return changed()
	}
	text, err := read(ctx, a.PaneID)
	if err != nil {
		return err
	}
	d := screen.ReadCursorApproval(text)
	if d == nil || ApprovalID(session, d.Rev()) != id {
		return changed()
	}
	role, key, label, ok := ResolveApprovalOption(d, *r.Allow, r.Always)
	if !ok {
		return sessionexec.Refusal("answer_invalid", i18n.T(lang, "node-cursor.approval_no_option"), nil)
	}
	if err := io.SendKeys(ctx, a.PaneID, key); err != nil {
		return err
	}
	gone := false
	for deadline := time.Now().Add(ApprovalWaitDuration()); time.Now().Before(deadline); {
		time.Sleep(approvalPollStep)
		text, err := read(ctx, a.PaneID)
		now := screen.ReadCursorApproval(text)
		if err == nil && (now == nil || now.Rev() != d.Rev()) {
			gone = true
			break
		}
	}
	if !gone {
		return sessionexec.Uncertain(sessionexec.Refusal("answer_not_taken", i18n.T(lang, "node-cursor.approval_still_open", i18n.Args{"option": label}), nil))
	}
	hold(session, id)
	if role == screen.CursorDecline && strings.TrimSpace(r.Message) != "" {
		time.Sleep(approvalPollStep)
		if err := io.HostPrompt(ctx, a.PaneID, strings.TrimSpace(r.Message)); err != nil {
			return err
		}
		sent.Mark(a.PaneID, time.Now())
	}
	return nil
}
