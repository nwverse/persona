package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// turnResumeStore is the optional durable ledger used only by authenticated
// owner sends. Test stores and older repository wrappers without it simply keep
// the previous missing-reply behavior.
type turnResumeStore interface {
	RecordOwnerTurnInput(context.Context, string, string, string, int64, []byte, []byte) error
	RecordTurnStop(context.Context, string, string) error
	RecoverableTurns(context.Context, string, string, int) ([]db.TurnExecution, error)
	ConversationTurnControls(context.Context, string, string) (int64, int64, string, error)
	MarkTurnCheckpoint(context.Context, db.TurnExecution, int64, string, string, string) (bool, error)
	ClaimTurnResume(context.Context, db.TurnResumeFence, string, time.Duration) (*db.TurnResumeClaim, error)
	TurnResumeDispatchCurrent(context.Context, db.TurnResumeFence, string) (bool, error)
	TurnResumeCheckByToken(context.Context, string, string, string, string) (bool, error)
	FinishTurnExecution(context.Context, string, string, string, string, string, string) (bool, error)
}

func (s *Service) turnLedger() turnResumeStore {
	st, _ := s.store().(turnResumeStore)
	return st
}
