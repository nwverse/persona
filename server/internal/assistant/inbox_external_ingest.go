package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type externalInboxStore interface {
	taskapp.ExternalSweepStore
	ConfiguredExternalRefs(context.Context, []assistantwire.ExternalRef) ([]assistantwire.ExternalRef, error)
	taskapp.ExternalRouteReader
	HasExternalWatchHit(context.Context, assistantwire.ExternalWatchID, string) (bool, error)
	ClaimExternalWatchHit(context.Context, assistantwire.ExternalWatchID, string, time.Time) (assistantwire.ExternalWatch, bool, error)
	ReleaseExternalWatchHit(context.Context, assistantwire.ExternalWatchID, string, time.Time) error
	SaveExternalInboxItems(context.Context, []db.InboxRow, []assistantwire.ExternalInboxEvent, time.Time) error
	ClaimLegacyExternalInbox(context.Context, []assistantwire.ExternalInboxEvent, string, time.Time) (bool, error)
	LoadExternalInboxItem(context.Context, assistantwire.ExternalInboxItemID) (json.RawMessage, error)
}

func (s *Service) externalInboxDB() externalInboxStore {
	store, _ := s.store().(externalInboxStore)
	return store
}
