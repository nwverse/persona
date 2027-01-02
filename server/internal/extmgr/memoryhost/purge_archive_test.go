package memoryhost

import (
	"context"
	"errors"
	"testing"

	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestArchiveMemoryPurgeDocumentsAdaptsRawDB(t *testing.T) {
	chats := []kbwire.RetainPurgeChat{{ChatID: "example-one", SourceID: "source-one", SourceEpoch: "epoch-one"}}

	// An unrelated store without KBRetainPurgeCandidates fails closed with ErrUnavailable.
	a := archiveMemoryPurge{
		manager: &Service{store: struct{}{}},
		grant:   retainGrant{consumer: "writer"},
	}
	if _, err := a.documents(context.Background(), chats); !errors.Is(err, memorypurge.ErrUnavailable) {
		t.Fatalf("unrelated store err = %v, want ErrUnavailable", err)
	}

	// A raw *db.DB (as passed via extmgr.Options.Store in assistant/main.go) is adapted via
	// eventstore.StoreOf rather than silently degrading to memorypurge.ErrUnavailable.
	// With a detached &db.DB{}, the adapted eventstore.Store fails closed with db.ErrNilExecutor.
	a.manager.store = &db.DB{}
	if _, err := a.documents(context.Background(), chats); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("raw *db.DB store err = %v, want db.ErrNilExecutor (adapted via eventstore)", err)
	}
}
