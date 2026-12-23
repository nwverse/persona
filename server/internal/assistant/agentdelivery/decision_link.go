package agentdelivery

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type decisionLinkKey struct{}

type decisionLink struct {
	linkedAt time.Time
	current  func() bool
	list     func(context.Context, string) []proto.Session
}

// WithDecisionLink supplies the active membership and authoritative session inventory for a linked address.
func WithDecisionLink(ctx context.Context, at time.Time, current func() bool, list func(context.Context, string) []proto.Session) context.Context {
	return context.WithValue(ctx, decisionLinkKey{}, decisionLink{at.Truncate(time.Microsecond), current, list})
}

func IsAGYDecisionAddress(id string) bool { return strings.HasPrefix(id, "agy-") }

func (r decisionAnswerReceipt) MatchesLink(at time.Time) bool {
	if r.ProbeLinkedAt.IsZero() {
		return !r.BindingPending // old unbound receipts cannot establish ownership of a recycled address
	}
	return r.ProbeLinkedAt.Equal(at.Truncate(time.Microsecond))
}

func (r decisionAnswerReceipt) originalEntity() string {
	return cmp.Or(string(r.Resume.Entity), r.recipientEntity())
}

func (r decisionAnswerReceipt) NeedsLinkCheck() bool {
	return !r.ProbeLinkedAt.IsZero() || r.BindingPending && IsAGYDecisionAddress(r.ProbeSession)
}

func (r decisionAnswerReceipt) checkLink(ctx context.Context) bool {
	if !r.NeedsLinkCheck() {
		return true
	}
	link, ok := ctx.Value(decisionLinkKey{}).(decisionLink)
	return ok && r.MatchesLink(link.linkedAt) && link.current()
}

func (link decisionLink) confirms(ctx context.Context, machine, address, entity string) bool {
	if entity == "" || link.linkedAt.IsZero() || !link.current() {
		return false
	}
	_, ok := OriginalDecisionSession(link.list(ctx, machine), machine, address, entity)
	return ok && link.current()
}

// RetryTarget can present an unbound stopped address to local preflight. It
// conveys no permission to wake or send. That requires corroborated identity.
func (r decisionAnswerReceipt) RetryTarget(agents []proto.Session) (proto.Session, bool) {
	if row, ok := r.OriginalTarget(agents); ok {
		return row, true
	}
	if r.BindingPending && r.Resume.Required && r.Resume.Entity == "" {
		row, ok := proto.UniqueSessionNamed(agents, r.ProbeMachine, r.ProbeSession)
		if ok && !row.IsSubagent && !row.IsDeleted() && !CanReceiveOwnerAnswer(row) {
			return row, true
		}
	}
	return proto.Session{}, false
}

// A claim was written locally, but membership changed before the first RPC.
func (p decisionProbe) dispatchStillCurrent(ctx context.Context, prior decisionAnswerReceipt) error {
	r := p.receipt
	if !r.NeedsLinkCheck() {
		return nil
	}
	link, ok := ctx.Value(decisionLinkKey{}).(decisionLink)
	if ok && r.checkLink(ctx) && link.confirms(ctx, r.ProbeMachine, r.ProbeSession, r.recipientEntity()) {
		return nil
	}
	if err := p.commit(prior); err != nil {
		return err
	}
	return ErrDecisionResumePending
}
