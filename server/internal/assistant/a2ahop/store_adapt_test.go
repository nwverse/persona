package a2ahop

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
)

type rawStoreDeps struct {
	Deps
	raw platform.Store
}

func (d rawStoreDeps) Store() platform.Store { return d.raw }

func TestA2AStoreAndParticipantReaderAdaptRawDB(t *testing.T) {
	eng := New(rawStoreDeps{raw: &db.DB{}}, &a2aWakeBook{}, &inturn.Book[inTurnNote]{})

	st, err := eng.A2AStore()
	if err != nil || st == nil {
		t.Fatalf("A2AStore() on raw *db.DB = (%v, %v), want adapted store", st, err)
	}
	if _, err := st.A2AGet(context.Background(), "task-1"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted raw *db.DB A2AGet err = %v, want db.ErrNilExecutor", err)
	}

	reader, ok := eng.A2AParticipantReader()
	if !ok || reader == nil {
		t.Fatalf("A2AParticipantReader() on raw *db.DB = (%v, %v), want adapted reader", reader, ok)
	}
	if _, err := reader.A2AWaitingParticipants(context.Background(), nil); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted raw *db.DB A2AWaitingParticipants err = %v, want db.ErrNilExecutor", err)
	}

	nilEng := New(rawStoreDeps{raw: (*db.DB)(nil)}, &a2aWakeBook{}, &inturn.Book[inTurnNote]{})
	if st, err := nilEng.A2AStore(); !errors.Is(err, ErrA2AUnavailable) || st != nil {
		t.Fatalf("A2AStore() on nil *db.DB = (%v, %v), want (nil, ErrA2AUnavailable)", st, err)
	}
	if reader, ok := nilEng.A2AParticipantReader(); ok || reader != nil {
		t.Fatalf("A2AParticipantReader() on nil *db.DB = (%v, %v), want (nil, false)", reader, ok)
	}
}
