//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type revokeAfterClaimLedger struct {
	turnResumeStore
	d      *db.DB
	stop   bool
	called bool
}

func (l *revokeAfterClaimLedger) ClaimTurnResume(ctx context.Context, f db.TurnResumeFence, token string, ttl time.Duration) (*db.TurnResumeClaim, error) {
	claim, err := l.turnResumeStore.ClaimTurnResume(ctx, f, token, ttl)
	if err == nil && claim != nil && claim.Reason == db.TurnClaimOK && !l.called {
		l.called = true
		if l.stop {
			err = l.d.RecordTurnStop(ctx, f.Machine, f.Session)
		} else {
			hash := func() []byte { h := sha256.Sum256([]byte("new owner input")); return h[:] }()
			err = l.d.RecordOwnerTurnInput(ctx, f.Machine, f.Session, "owner-2", f.Epoch, hash, nil)
		}
		if err != nil {
			return nil, err
		}
	}
	return claim, err
}

func TestTurnResumeRevokedAfterClaimDoesNotDispatch(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(map[bool]string{false: "new input", true: "stop"}[stop], func(t *testing.T) {
			s, f, d, _ := logicalPair(t, "claude")
			activatePair(t, d)
			turn := turnResumeManagerRow(t, d, "owner-1")
			ledger := &revokeAfterClaimLedger{turnResumeStore: d, d: d, stop: stop}
			s.setStore(func() Store {
				return struct {
					*db.DB
					turnResumeStore
				}{d, ledger}
			})
			f.answerNode("assistant.execution", func(string, json.RawMessage) (any, error) {
				return proto.AssistantExecution{State: proto.ExecutionStopped}, nil
			})
			f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) { return turnResumeNodePage(), nil })
			calls := 0
			f.answerNode(assistantwire.DeviceAssistantResumeTurn, func(string, json.RawMessage) (any, error) {
				calls++
				return map[string]any{}, nil
			})
			s.recoverOneTurn(t.Context(), turn)
			if calls != 0 {
				t.Fatalf("revoked after claim dispatched %d calls", calls)
			}
		})
	}
}
