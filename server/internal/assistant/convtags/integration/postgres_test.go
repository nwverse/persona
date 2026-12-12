package integration_test

import (
	"net/http"
	"testing"

	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
)

// Exercise the manager's real HTTP and repository wiring on fresh copies of the migrated template.
func TestConversationGroupsPostgresMoveCreate(t *testing.T) {
	for _, test := range []struct {
		name   string
		reject bool
	}{{"both rows commit", false}, {"second row failure rolls back both", true}} {
		t.Run(test.name, func(t *testing.T) {
			database, obs, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
			st := repositorystore.New(database)
			s := atomicManager(t, st)
			before := g.ObservedPair(t, obs)
			if test.reject {
				allow := g.RejectTrip(t, obs)
				new(g.Trace).Edit(t, s, http.MethodPut, g.Move, g.Trip, 500, false)
				if after := g.ObservedPair(t, obs); after != before {
					t.Fatal("second row failure changed a durable value or revision")
				}
				allow()
			}
			new(g.Trace).Edit(t, s, http.MethodPut, g.Move, g.Trip, 200, true)
			after := g.ObservedPair(t, obs)
			if after[0].Rev != before[0].Rev+1 || after[1].Rev != before[1].Rev+1 {
				t.Fatal("move must advance both rows once from its original preconditions")
			}
			g.WantTrip(t, st, "mac")
		})
	}
}

func TestConversationGroupsPostgresCompetingTagWrite(t *testing.T) {
	database, obs, url := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	s := atomicManager(t, repositorystore.New(database))
	before := g.ObservedPair(t, obs)
	winner, answer := g.BlockedMove(t, s, obs, url)
	if answer.Code != http.StatusConflict || winner[0] != before[0] || winner[1].Rev != before[1].Rev+1 || g.ObservedPair(t, obs) != winner {
		t.Fatalf("stale move did not preserve the full winning pair: %d %s", answer.Code, answer.Body)
	}
}
