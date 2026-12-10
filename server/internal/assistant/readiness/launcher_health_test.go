package readiness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A managed provider whose setting cannot be read is not a launcher that was deleted: a message must not be refused as
// launcher_missing on a failed read (#4437).
func TestUnreadableProviderListIsNotALauncherDeletion(t *testing.T) {
	st := &memStore{}
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "work"}}
	s := newServiceOn(t, f, st)
	ctx := context.Background()
	if err := s.models().PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{{Name: "gw", BaseURL: "http://127.0.0.1:1", Model: "m"}}); err != nil {
		t.Fatal(err)
	}
	if _, state := s.readiness().FindLauncher(ctx, "server", "gw"); state != readiness.LauncherThere {
		t.Fatalf("a configured managed launcher is not seen: %d", state)
	}
	st.FailKey(models.LaunchersManagedKey, errors.New("database is restarting"))
	if _, state := s.readiness().FindLauncher(ctx, "server", "gw"); state != readiness.LauncherUnknownHere {
		t.Fatalf("an unreadable provider list was read as a deletion: %d", state)
	}
}
