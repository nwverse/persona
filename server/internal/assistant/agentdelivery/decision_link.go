package agentdelivery

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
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

// SelectDecisionLink picks the task link represented by c, preferring an active
// exact match for AGY addresses so a released history row never shadows an active alias.
func SelectDecisionLink[T any](links []T, c proto.Session,
	meta func(T) (machine, session string, linkedAt time.Time, active, dismissed bool),
	names func(proto.Session, string) bool) (T, bool) {
	var alias T
	var aliasSession string
	var aliasAt time.Time
	var aliasActive bool
	aliases := 0
	agy := IsAGYDecisionAddress(c.SessionID)
	for _, a := range links {
		machine, session, linkedAt, active, dismissed := meta(a)
		if dismissed || machine != c.MachineID || !names(c, session) {
			continue
		}
		if session == c.SessionID && (!agy || active) {
			return a, true
		}
		if !agy || aliasSession == "" || active && (!aliasActive || linkedAt.After(aliasAt)) {
			alias, aliasSession, aliasAt, aliasActive = a, session, linkedAt, active
		}
		aliases++
	}
	return alias, aliases == 1 || agy && aliases > 0
}

// HasLinkGeneration reports whether any candidate matches the exact link generation at microsecond precision.
func HasLinkGeneration[T any](links []T, want time.Time, match func(T) (time.Time, bool)) bool {
	target := want.Truncate(time.Microsecond)
	for _, item := range links {
		if at, ok := match(item); ok && at.Truncate(time.Microsecond).Equal(target) {
			return true
		}
	}
	return false
}

// SendBook deduplicates concurrent decision-answer deliveries for the same ask round.
type SendBook struct{ running sync.Map }

func (b *SendBook) Begin(key string) bool { _, busy := b.running.LoadOrStore(key, true); return !busy }
func (b *SendBook) End(key string)        { b.running.Delete(key) }

func (b *SendBook) Schedule(key string, timeout time.Duration, run func(context.Context)) {
	if !b.Begin(key) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		defer b.End(key)
		run(ctx)
	}()
}

// ReceiptKey formats the ask-round decision ledger key.
func ReceiptKey(askedAt time.Time, layout string) string {
	return "todo:decision@" + askedAt.UTC().Format(layout)
}

// SendKey formats the per-round delivery deduplication key.
func SendKey(id string, askedAt time.Time) string {
	return id + "@" + askedAt.UTC().Format(time.RFC3339Nano)
}

// OtherRunningAgent finds another linked non-dismissed session on the same machine that can still receive input.
func OtherRunningAgent[T any](links []T, c proto.Session,
	meta func(T) (machine, session string, dismissed bool),
	names func(proto.Session, string) bool,
	resolve func(machine, session string) (proto.Session, bool),
	stopped func(proto.Session) bool) (int, bool) {
	for i, a := range links {
		machine, session, dismissed := meta(a)
		if dismissed || machine != c.MachineID || session == c.SessionID || names(c, session) {
			continue
		}
		row, ok := resolve(machine, session)
		if !ok || stopped(row) || !CanReceiveOwnerAnswer(row) {
			continue
		}
		return i, true
	}
	return -1, false
}

// SelectResumeCandidate picks the latest non-dismissed, non-subagent task link eligible for owner-answer resume.
func SelectResumeCandidate[T any](links []T,
	meta func(T) (machine, session, cwd, agent string, linkedAt time.Time, skip bool),
	resolve func(machine, session string) (proto.Session, bool)) (proto.Session, bool) {
	ordered := slices.Clone(links)
	slices.SortFunc(ordered, func(a, b T) int {
		_, _, _, _, at, _ := meta(a)
		_, _, _, _, bt, _ := meta(b)
		return bt.Compare(at)
	})
	for _, a := range ordered {
		machine, session, cwd, agent, _, skip := meta(a)
		if skip {
			continue
		}
		c, ok := resolve(machine, session)
		if !ok || c.IsSubagent {
			continue
		}
		c.MachineID = machine
		c.Cwd = cmp.Or(c.Cwd, cwd)
		c.Agent = cmp.Or(c.Agent, agent)
		return c, true
	}
	return proto.Session{}, false
}
