package approvaldurable

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable/approvalstore"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/proto"
)

func ownApproval(t *testing.T, family string) (*flowPort, *lifecycleMemStore, proto.Interaction, *approval.Durable) {
	t.Helper()
	h := newFakeHost(t)
	store := newLifecycleMemStore()
	h.SetStore(store)
	p := &flowPort{Base: h, durable: newTestComponent(h)}
	ix := flowCard("ix_local", false)
	ix.CreatedAt = ix.CreatedAt.Truncate(time.Microsecond)
	ix.ToolName = "example_change"
	if family == approval.FamilyMessageSend {
		ix.ToolName = "message_send"
	}
	d, err := approval.NewDurable(family, ix.ToolName, json.RawMessage(`{"item":"example"}`))
	if err != nil {
		t.Fatal(err)
	}
	d = d.WithOrigin(ix.MachineID, ix.SessionID).WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).WithIdempotencyToken("request")
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	store.rows[ix.ID] = approvalstore.PreparedApprovalLifecycle{InteractionID: ix.ID, Family: family, ToolName: ix.ToolName, CreatedAt: ix.CreatedAt, ExpiresAt: ix.ExpiresAt, MachineID: ix.MachineID, SessionID: ix.SessionID, State: approvalstore.PreparedApprovalPending, Envelope: raw}
	return p, store, ix, &d
}

func TestOwnPreparedFamiliesLiveAndDetached(t *testing.T) {
	for _, family := range []string{approval.FamilyExtConnector, approval.FamilyExtSetting, approval.FamilyAssistantSetting, approval.FamilyHubSetting, approval.FamilyExtSubscription, approval.FamilyExternalSources, approval.FamilyRepositoryAdd, approval.FamilyMessageSend} {
		for _, mode := range []string{"live", "waiting", "restored"} {
			t.Run(family+"/"+mode, func(t *testing.T) {
				p, store, ix, d := ownApproval(t, family)
				var discarded atomic.Int32
				var live *proto.Interaction
				var card *cardbook.Card
				if mode != "restored" {
					op := approval.Operation{Durable: d, Discard: func(_ context.Context, reason string) {
						if reason != "withdrawn" {
							t.Errorf("discard reason=%q", reason)
						}
						discarded.Add(1)
					}}
					a := cardbook.NewPrepared(t.Context(), op, false)
					a.Persisted(d)
					if mode == "waiting" {
						a = cardbook.NewRetained(t.Context(), op, d, ix.ExpiresAt)
					}
					card = p.register(ix, a)
					live = &ix
				}
				var dismissed atomic.Int32
				withdraw := func(machine, session string) (string, error) {
					return p.durable.WithdrawOwnCard(t.Context(), ix.ID, machine, session, "obsolete", nil, live, nil, p, func(got proto.Interaction, r proto.Resolution) {
						if got.ID != ix.ID || !r.Dismiss || r.Reason != proto.DismissedWithdrawn {
							t.Errorf("invalid dismissal: %+v", r)
						}
						dismissed.Add(1)
					})
				}
				for _, other := range [][2]string{{"m1", "other"}, {"other", "s1"}, {"m1", ""}, {"", "s1"}} {
					if _, err := withdraw(other[0], other[1]); err == nil || store.rows[ix.ID].State != approvalstore.PreparedApprovalPending {
						t.Fatalf("cross-origin withdrawal %v, err=%v", other, err)
					}
				}
				out, err := withdraw("m1", "s1")
				if err != nil || !strings.Contains(out, `"withdrawn":true`) || store.rows[ix.ID].State != approvalstore.PreparedApprovalWithdrawn {
					t.Fatalf("out=%s err=%v", out, err)
				}
				if mode == "restored" {
					if dismissed.Load() != 1 {
						t.Fatal("missing occurrence dismissal")
					}
				} else if r := p.cards.PreparedResult(card); !r.Dismiss || r.Reason != proto.DismissedWithdrawn || discarded.Load() != 1 || p.count("channels") != 1 || p.cards.Has(ix.ID) {
					t.Fatalf("withdrawal did not finish synchronously: %+v", r)
				}
				if err := p.durable.Claim(t.Context(), ix, d); err == nil {
					t.Fatal("withdrawn approval executed")
				}
			})
		}
	}
}

func TestWithdrawCannotTakeDecidedOrReplacedApproval(t *testing.T) {
	for _, state := range []string{approvalstore.PreparedApprovalExecuting, approvalstore.PreparedApprovalCompleted, approvalstore.PreparedApprovalDenied, approvalstore.PreparedApprovalExpired, "applying", "applied", "declined"} {
		p, st, ix, _ := ownApproval(t, approval.FamilyExtConnector)
		row := st.rows[ix.ID]
		row.State = state
		st.rows[ix.ID] = row
		if _, err := p.durable.WithdrawOwnCard(t.Context(), ix.ID, "m1", "s1", "", nil, nil, nil, p, nil); !errors.Is(err, ErrDecided) || st.rows[ix.ID].State != state {
			t.Errorf("state %q: %v", state, err)
		}
	}
	p, _, ix, _ := ownApproval(t, approval.FamilyExtConnector)
	ix.CreatedAt = ix.CreatedAt.Add(time.Minute)
	if _, err := p.durable.WithdrawOwnCard(t.Context(), ix.ID, "m1", "s1", "", nil, &ix, nil, p, nil); !errors.Is(err, ErrDecided) {
		t.Fatalf("stale occurrence: %v", err)
	}
}

// Race the actual cardbook answer claim against same-origin withdrawal.
// The winner alone may have an effect, including for a non-persistable operation.
func TestWithdrawVersusApply(t *testing.T) {
	for range 64 {
		p, st, ix, _ := ownApproval(t, approval.FamilyExtSetting)
		delete(st.rows, ix.ID)
		var applied atomic.Int32
		card := p.register(ix, cardbook.NewPrepared(t.Context(), applying(nil, &applied), false))
		start := make(chan struct{})
		var wg sync.WaitGroup
		var withdrawn bool
		wg.Go(func() {
			<-start
			_ = (ResolveFlow{}).AnswerPrepared(p, t.Context(), card, allow(), false, false, cardbook.NewAnswerer("", anyCard))
		})
		wg.Go(func() {
			<-start
			out, err := p.durable.WithdrawOwnCard(t.Context(), ix.ID, "m1", "s1", "", nil, &ix, nil, p, nil)
			withdrawn = err == nil && strings.Contains(out, `"withdrawn":true`)
		})
		close(start)
		wg.Wait()
		if withdrawn == (applied.Load() != 0) || applied.Load() > 1 {
			t.Fatalf("withdrawn=%t applied=%d", withdrawn, applied.Load())
		}
	}
}

func TestWithdrawalDuringClarificationStopsLaterAnswer(t *testing.T) {
	p, _, ix, d := ownApproval(t, approval.FamilyExtConnector)
	p.run = "question"
	var applied atomic.Int32
	a := cardbook.NewPrepared(t.Context(), applying(d, &applied), false)
	a.Persisted(d)
	card := p.register(ix, a)
	p.cards.StartWait(card, p.Windows())
	if err := (ClarifyFlow{}).ClarifyAt(p, t.Context(), ix.ID, "What changes?", "question", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := p.durable.WithdrawOwnCard(t.Context(), ix.ID, "m1", "s1", "obsolete", nil, &ix, nil, p, nil); err != nil {
		t.Fatal(err)
	}
	(ClarifyFlow{}).ChannelEnded(p, ix.ID, "question")
	_ = (ResolveFlow{}).AnswerPrepared(p, t.Context(), card, allow(), false, false, cardbook.NewAnswerer("", anyCard))
	if applied.Load() != 0 || p.cards.Has(ix.ID) || p.count("journal aborted") != 1 {
		t.Fatal("withdrawn clarification resumed")
	}
}
