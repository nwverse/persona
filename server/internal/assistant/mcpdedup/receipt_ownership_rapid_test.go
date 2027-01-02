package mcpdedup

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Property tests of who a receipt answers: a stored result or a running call reaches only a caller that made the same
// request in the same attested context, and a receipt of another release is matched on the request alone. The reference
// model below decides that in words of its own, without Digest, authzDigest or owns.

const (
	propMachine = "node-a"
	propSession = "sess-prop"
	propOpID    = "op-prop"
)

// callContext is everything about a call that decides which receipts are its own.
type callContext struct {
	name, args string
	assistant  bool
	origin     string // "user" is the empty origin
	secret     bool   // an attestation that counts: a secret_store call outside the assistant
}

func contextOf(req Request) callContext {
	c := callContext{name: req.name, args: string(req.args), assistant: req.assistant, origin: req.origin,
		secret: req.verifiedSecretStoreCaller && req.name == "secret_store" && !req.assistant}
	if c.origin == "user" {
		c.origin = ""
	}
	return c
}

// sameRequest leaves out the attested context, which is all another release's receipt can be matched on.
func (c callContext) sameRequest(other callContext) bool {
	return c.name == other.name && c.args == other.args && c.assistant == other.assistant
}

func drawOrigin(t *rapid.T) string {
	return rapid.OneOf(
		rapid.SampledFrom([]string{"", "user", "inbox", "aside", "task", "channel", "User", " user"}),
		rapid.String(),
	).Draw(t, "origin")
}

func drawRequest(t *rapid.T) Request {
	req := NewRequest(propSession, propOpID, rapid.SampledFrom([]string{"meeting_list", "secret_store"}).Draw(t, "name"),
		json.RawMessage(rapid.SampledFrom([]string{`{"n":1}`, `{"n":2}`}).Draw(t, "args")))
	req.assistant = rapid.Bool().Draw(t, "assistant")
	req.origin = drawOrigin(t)
	req.verifiedSecretStoreCaller = rapid.Bool().Draw(t, "verified")
	return req
}

// drawRetry is a later try of the call like: the same one over a new connection, or one that differs in a single field.
func drawRetry(t *rapid.T, like Request) Request {
	req := like
	req.external = new(atomic.Bool)
	req.callID = json.RawMessage(fmt.Sprint(rapid.IntRange(0, 9).Draw(t, "callID")))
	req.callerCwd = rapid.SampledFrom([]string{"", "/work"}).Draw(t, "cwd")
	if rapid.Bool().Draw(t, "router") {
		req.sessionProfile = "router"
	}
	switch rapid.SampledFrom([]string{"same", "userOrEmpty", "origin", "verified", "args", "name", "assistant"}).Draw(t, "change") {
	case "userOrEmpty":
		switch req.origin {
		case "user":
			req.origin = ""
		case "":
			req.origin = "user"
		}
	case "origin":
		req.origin = drawOrigin(t)
	case "verified":
		req.verifiedSecretStoreCaller = !req.verifiedSecretStoreCaller
	case "args":
		req.args = json.RawMessage(`{"n":3}`)
	case "name":
		req.name = "other_tool"
	case "assistant":
		req.assistant = !req.assistant
	}
	return req
}

// modelReceipt is the receipt the store should hold.
type modelReceipt struct {
	req     Request
	authz   string // what another slot recorded; "" for none
	bound   bool   // claimed by this release, which records req's context
	state   string
	text    string // the result of a done or failed call
	created time.Time
}

func (r *modelReceipt) owns(req Request) bool {
	own, caller := contextOf(r.req), contextOf(req)
	switch {
	case !own.sameRequest(caller):
		return false
	case r.bound:
		return own == caller
	default: // no context this release can read, unless it claims to be of this version and is nobody's
		return !strings.HasPrefix(r.authz, "v1:")
	}
}

// receiptMachine drives one op_id through the calls of this release's slots and the receipts of other slots.
type receiptMachine struct {
	clock   *fakeClock
	store   *MemStore
	slot    *Deduper
	receipt *modelReceipt
	runs    int
}

func (m *receiptMachine) newSlot() *Deduper {
	return New(WithClock(m.clock.Now), WithPollInterval(20*time.Microsecond), WithWaitTimeout(10*time.Second))
}

func newReceiptMachine() *receiptMachine {
	m := &receiptMachine{clock: newFakeClock(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC))}
	m.store = NewMemStore(m.clock.Now, 0)
	m.slot = m.newSlot()
	return m
}

func (m *receiptMachine) unfinished() bool {
	return m.receipt != nil && (m.receipt.state == db.MCPCallOpPending || m.receipt.state == "recovered")
}

func (m *receiptMachine) expired() bool {
	return m.receipt.state != db.MCPCallOpPending && m.clock.Now().Sub(m.receipt.created) >= DefaultRetention
}

func (m *receiptMachine) drawCaller(t *rapid.T) Request {
	if m.receipt != nil && rapid.IntRange(0, 4).Draw(t, "retry") > 0 {
		return drawRetry(t, m.receipt.req)
	}
	return drawRequest(t)
}

// drawClaim has another slot claim the op_id: one of this release, of the previous one, which records no context, of a
// later one, or one whose record of this version is no caller's.
func (m *receiptMachine) drawClaim(t *rapid.T, req Request) func() {
	id := identityOf(propMachine, req)
	next := modelReceipt{req: req, state: db.MCPCallOpPending}
	switch rapid.SampledFrom([]string{"this", "previous", "later", "damaged"}).Draw(t, "release") {
	case "this":
		next.authz, next.bound = id.authz, true
	case "later":
		next.authz = rapid.SampledFrom([]string{"v2:", "v10:", "v1", "V1:", "x"}).Draw(t, "prefix")
		if next.authz != "v1" {
			next.authz += rapid.SampledFrom([]string{"", id.authz[3:], "00"}).Draw(t, "sum")
		}
	case "damaged":
		next.authz = "v1:" + rapid.SampledFrom([]string{"", "00", strings.ToUpper(id.authz[3:]) + "0"}).Draw(t, "sum")
	}
	return func() {
		stored, claimed, err := m.store.BeginMCPCallOp(context.Background(), db.MCPCallOp{MachineID: propMachine,
			SessionID: propSession, OpID: propOpID, Digest: id.digest, AuthzDigest: next.authz})
		if err != nil || !claimed || stored == nil {
			t.Fatalf("another slot's claim = %+v, %v, %v", stored, claimed, err)
		}
		next.created = m.clock.Now()
		m.receipt = &next
	}
}

// drawFinish has the slot that runs the call finish it.
func (m *receiptMachine) drawFinish(t *rapid.T) func() {
	state := rapid.SampledFrom([]string{db.MCPCallOpDone, db.MCPCallOpFailed, db.MCPCallOpUnknown}).Draw(t, "finish")
	return func() {
		m.runs++
		text := fmt.Sprintf("run %d", m.runs)
		var raw json.RawMessage
		if state != db.MCPCallOpUnknown {
			raw, _ = json.Marshal(proto.TextResult(text, state == db.MCPCallOpFailed))
		}
		if err := m.store.FinishMCPCallOp(context.Background(), propMachine, propSession, propOpID, state, raw); err != nil {
			t.Fatal(err)
		}
		m.receipt.state, m.receipt.text = state, text
	}
}

func (m *receiptMachine) forget(t *rapid.T) {
	if err := m.store.ForgetMCPCallOp(context.Background(), propMachine, propSession, propOpID); err != nil {
		t.Fatal(err)
	}
	m.receipt = nil
}

// drawSettle is what the executor does while a retry waits: it finishes the call, or lets go of the op_id, which the
// retry or a third caller then claims.
func (m *receiptMachine) drawSettle(t *rapid.T) func() {
	switch rapid.SampledFrom([]string{"finish", "forget", "reclaim"}).Draw(t, "settle") {
	case "finish":
		return m.drawFinish(t)
	case "forget":
		return func() { m.forget(t) }
	default:
		claim, finish := m.drawClaim(t, drawRetry(t, m.receipt.req)), m.drawFinish(t)
		return func() { m.forget(t); claim(); finish() }
	}
}

// call is one try through this release's Deduper.
func (m *receiptMachine) call(t *rapid.T) {
	req := m.drawCaller(t)
	outcome := rapid.SampledFrom([]string{"done", "failed", "retryable", "uncertain"}).Draw(t, "outcome")
	waits := m.receipt != nil && m.receipt.owns(req) && m.unfinished() && !m.expired()
	polls, settle := 0, func() {}
	if waits {
		settle = m.drawSettle(t)
	}
	polled := &polledStore{Store: m.store, onPoll: func() { polls++; settle() }}

	ran, text := 0, ""
	res, err := m.slot.Do(context.Background(), polled, propMachine, req, func(context.Context) Outcome {
		ran++
		m.runs++
		text = fmt.Sprintf("run %d", m.runs)
		switch outcome {
		case "failed":
			return Done(proto.TextResult(text, true))
		case "retryable":
			return Retryable(proto.TextResult(text, true), nil)
		case "uncertain":
			return Uncertain(proto.TextResult(text, true), nil)
		}
		return Done(proto.TextResult(text, false))
	})
	if err != nil || len(res.Content) != 1 {
		t.Fatalf("call = %+v, %v", res, err)
	}
	if (polls == 1) != waits {
		t.Fatalf("polled = %d, want a wait only for an own unfinished receipt: %v", polls, waits)
	}
	got := res.Content[0].Text

	// The executor has settled by now, so the receipt is what the caller found last.
	found := m.receipt
	switch {
	case found != nil && !found.owns(req):
		if ran != 0 || !res.IsError || !strings.Contains(got, "different request") {
			t.Fatalf("%+v got %q (ran %d) from the receipt of %+v (authz %q), want a conflict", contextOf(req), got, ran, contextOf(found.req), found.authz)
		}
	case found == nil || !waits && m.expired():
		if ran != 1 || got != text || res.IsError != (outcome != "done") {
			t.Fatalf("a free op_id ran %d times and gave %q, want %q", ran, got, text)
		}
		m.receipt = &modelReceipt{req: req, bound: true, state: db.MCPCallOpDone, text: text, created: m.clock.Now()}
		switch outcome {
		case "failed":
			m.receipt.state = db.MCPCallOpFailed
		case "uncertain":
			m.receipt.state = db.MCPCallOpUnknown
		case "retryable":
			m.receipt = nil
		}
	case found.state == db.MCPCallOpUnknown:
		if ran != 0 || !res.IsError || !strings.Contains(got, "outcome is unknown") {
			t.Fatalf("an unknown outcome gave %q (ran %d)", got, ran)
		}
	default:
		if ran != 0 || got != found.text || res.IsError != (found.state == db.MCPCallOpFailed) {
			t.Fatalf("%+v got %q (ran %d), want its own receipt's %q", contextOf(req), got, ran, found.text)
		}
	}
}

// check compares the stored receipt with the model's after each step.
func (m *receiptMachine) check(t *rapid.T) {
	op, err := m.store.MCPCallOp(context.Background(), propMachine, propSession, propOpID)
	if err != nil || (op == nil) != (m.receipt == nil) {
		t.Fatalf("stored %+v, %v; model %+v", op, err, m.receipt)
	}
	if op == nil {
		return
	}
	state := op.State
	if state == db.MCPCallOpUnknown && op.RecoveredAt != nil {
		state = "recovered"
	}
	if state != m.receipt.state {
		t.Fatalf("stored state %q, model %q", state, m.receipt.state)
	}
	if m.receipt.bound != strings.HasPrefix(op.AuthzDigest, "v1:") && !strings.HasPrefix(m.receipt.authz, "v1:") {
		t.Fatalf("stored authz digest %q, recorded by this release: %v", op.AuthzDigest, m.receipt.bound)
	}
}

func TestRapidReceiptAnswersOnlyItsOwnContext(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		m := newReceiptMachine()
		t.Repeat(map[string]func(*rapid.T){
			"":     m.check,
			"call": m.call,
			"restart this slot": func(*rapid.T) {
				m.slot = m.newSlot()
			},
			"another slot claims": func(t *rapid.T) {
				if m.receipt != nil {
					t.Skip("claimed")
				}
				m.drawClaim(t, drawRequest(t))()
			},
			"another slot finishes": func(t *rapid.T) {
				if !m.unfinished() {
					t.Skip("nothing runs")
				}
				m.drawFinish(t)()
			},
			"another slot forgets": func(t *rapid.T) {
				if !m.unfinished() {
					t.Skip("nothing runs")
				}
				m.forget(t)
			},
			"startup recovery": func(t *rapid.T) {
				if err := m.store.RecoverMCPCallOps(context.Background()); err != nil {
					t.Fatal(err)
				}
				if m.receipt != nil && m.receipt.state == db.MCPCallOpPending {
					m.receipt.state = "recovered"
				}
			},
			"retention passes": func(t *rapid.T) {
				m.clock.Advance(DefaultRetention)
				if rapid.Bool().Draw(t, "cleanup") {
					m.slot.Cleanup(context.Background(), m.store)
					if m.receipt != nil && m.expired() {
						m.receipt = nil
					}
				}
			},
		})
	})
}

// Two slots share a store while one call runs. Callers arrive at either in any order: a caller of another context is
// refused before the running call ends, and one of the same context gets that call's outcome and never runs beside it.
func TestRapidRunningCallIsSharedOnlyWithinItsContext(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		store := NewMemStore(nil, 0)
		slots := [2]*Deduper{}
		for i := range slots {
			slots[i] = New(WithPollInterval(20*time.Microsecond), WithWaitTimeout(20*time.Second))
		}
		key := opKey{machine: propMachine, session: propSession, opID: propOpID}
		leader := drawRequest(t)
		outcome := rapid.SampledFrom([]string{"done", "retryable", "uncertain"}).Draw(t, "outcome")

		type reply struct {
			res proto.ToolResult
			err error
		}
		var running, runs atomic.Int32
		call := func(slot *Deduper, req Request, run func() Outcome) <-chan reply {
			out := make(chan reply, 1)
			go func() {
				res, err := slot.Do(ctx, store, propMachine, req, func(context.Context) Outcome {
					if running.Add(1) != 1 {
						t.Errorf("two calls of one op_id ran at once")
					}
					defer running.Add(-1)
					runs.Add(1)
					return run()
				})
				out <- reply{res, err}
			}()
			return out
		}
		started, release := make(chan struct{}), make(chan struct{})
		replies := []<-chan reply{call(slots[0], leader, func() Outcome {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			switch outcome {
			case "retryable":
				return Retryable(proto.TextResult("leader", true), nil)
			case "uncertain":
				return Uncertain(proto.TextResult("leader", true), nil)
			}
			return Done(proto.TextResult("leader", false))
		})}
		<-started

		joined := [2]int{1, 0}
		at := []int{0}
		for range rapid.IntRange(1, 6).Draw(t, "callers") {
			req, slot := drawRetry(t, leader), rapid.IntRange(0, 1).Draw(t, "slot")
			answer := call(slots[slot], req, func() Outcome { return Done(proto.TextResult("second run", false)) })
			if contextOf(req) != contextOf(leader) {
				select {
				case got := <-answer:
					if got.err != nil || len(got.res.Content) != 1 || !strings.Contains(got.res.Content[0].Text, "different request") {
						t.Fatalf("%+v got %+v from the running call of %+v, want a conflict", contextOf(req), got, contextOf(leader))
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("%+v was made to wait for the running call of %+v", contextOf(req), contextOf(leader))
				}
				continue
			}
			joined[slot]++
			for slots[slot].flightWaiters(key) != joined[slot] {
				select {
				case got := <-answer:
					t.Fatalf("%+v got %+v before the running call ended", contextOf(req), got)
				case <-ctx.Done():
					t.Fatalf("%+v never joined the running call", contextOf(req))
				case <-time.After(20 * time.Microsecond):
				}
			}
			replies, at = append(replies, answer), append(at, slot)
		}
		if runs.Load() != 1 {
			t.Fatalf("%d calls ran before the first ended", runs.Load())
		}
		close(release)

		wantRuns := int32(1)
		for i, answer := range replies {
			got := <-answer
			want := "leader"
			if at[i] == 1 && outcome == "retryable" { // the receipt was let go, so the other slot runs the call once
				want, wantRuns = "second run", 2
			} else if at[i] == 1 && outcome == "uncertain" {
				want = "mcp.call operation outcome is unknown"
			}
			if got.err != nil || len(got.res.Content) != 1 || !strings.HasPrefix(got.res.Content[0].Text, want) {
				t.Fatalf("caller %d at slot %d got %+v, want %q", i, at[i], got, want)
			}
		}
		if runs.Load() != wantRuns {
			t.Fatalf("runs = %d, want %d", runs.Load(), wantRuns)
		}
	})
}
