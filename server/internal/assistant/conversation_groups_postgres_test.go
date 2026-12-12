//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Read from an independent connection in one statement, not from either of the Service's caches.
type postgresGroupRows struct {
	profile, book       string
	profileRev, bookRev int64
}

func readPostgresGroupRows(t *testing.T, observer *pgx.Conn) postgresGroupRows {
	t.Helper()
	var r postgresGroupRows
	err := observer.QueryRow(t.Context(), `SELECT p.value::text, p.revision, b.value::text, b.revision
		FROM settings p, settings b WHERE p.key = $1 AND b.key = $2`, settingsKey, conversationTagsKey).
		Scan(&r.profile, &r.profileRev, &r.book, &r.bookRev)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestConversationGroupsPostgresMoveCreate(t *testing.T) {
	freshDatabases(t) // one subtest installs a constraint that rejects the second row of the move
	for _, rejectBook := range []bool{false, true} {
		name := "both rows commit"
		if rejectBook {
			name = "second row failure rolls back both"
		}
		t.Run(name, func(t *testing.T) {
			database, observer, _ := openObservedTestDB(t)
			store := repositorystore.New(database) // the same store passed to New in the manager
			ft := conversationGroupsAtomicFleet(t, store)
			before := readPostgresGroupRows(t, observer)
			if rejectBook {
				// The existing book is valid. The proposed profile is written first; the following tag update fails.
				_, err := observer.Exec(t.Context(), `ALTER TABLE settings ADD CONSTRAINT reject_trip_tag
					CHECK (key <> 'assistant.conversation_tags' OR NOT ((value #> '{conv-b-0002,tags}') ? 'trip'))`)
				if err != nil {
					t.Fatal(err)
				}
				cache := groupCache(t, ft.s)
				groupRequest(t, ft.s, http.MethodPut, movePath, moveToTrip, http.StatusInternalServerError, false)
				if readPostgresGroupRows(t, observer) != before || !reflect.DeepEqual(groupCache(t, ft.s), cache) {
					t.Fatal("failed tag update changed a durable row, revision or cache")
				}
				if _, err := observer.Exec(t.Context(), `ALTER TABLE settings DROP CONSTRAINT reject_trip_tag`); err != nil {
					t.Fatal(err)
				}
			}

			// The same request succeeds after rollback, from the original precondition.
			groupRequest(t, ft.s, http.MethodPut, movePath, moveToTrip, http.StatusOK, true)
			after := readPostgresGroupRows(t, observer)
			if after.profileRev != before.profileRev+1 || after.bookRev != before.bookRev+1 {
				t.Fatalf("both committed rows must advance once: profile %d -> %d, tags %d -> %d", before.profileRev, after.profileRev, before.bookRev, after.bookRev)
			}
			profile, book := conversationGroupRows(t, store)
			want := []assistantwire.ConversationGroup{{Tag: "planning", Color: "blue"}, {Tag: "trip", Color: "green"}}
			rec := book["conv-b-0002"]
			if !slices.Equal(profile.ConversationGroups, want) || rec == nil || !slices.Equal(rec.Tags, []string{"keep", "trip"}) || rec.MachineID != "mac" || rec.By != titleByUser {
				t.Fatalf("committed group and its member disagree: groups=%v, record=%+v", profile.ConversationGroups, rec)
			}
		})
	}
}

// A writer changes the tag book but holds its commit. The HTTP handler sees the old book until it tries to save;
// observe the actual database wait before allowing the winner to commit. No store method is intercepted.
func TestConversationGroupsPostgresCompetingTagWrite(t *testing.T) {
	freshDatabases(t)
	database, observer, url := openObservedTestDB(t)
	ft := conversationGroupsAtomicFleet(t, repositorystore.New(database))
	before := readPostgresGroupRows(t, observer)
	cache := groupCache(t, ft.s)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	writerConn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer writerConn.Close(context.Background())
	monitor, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer monitor.Close(context.Background())
	writer, err := writerConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	winner := before
	err = writer.QueryRow(ctx, `UPDATE settings SET value = jsonb_set(value, '{conv-a-0001,tags}',
		(value #> '{conv-a-0001,tags}') || '["elsewhere"]'::jsonb) WHERE key = $1 RETURNING value::text, revision`,
		conversationTagsKey).Scan(&winner.book, &winner.bookRev)
	if err != nil {
		t.Fatal(err)
	}

	r := asApp(httptest.NewRequestWithContext(ctx, http.MethodPut, "/api/v1/assistant/"+movePath, strings.NewReader(moveToTrip)))
	r.Header.Set(RoleHeader, roleFull)
	r.Header.Set(assistantwire.ManagerHeader, ft.s.managerIdentity())
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ft.s.ServeHTTP(w, r)
	}()
	defer func() { cancel(); <-done }()
	waitForCondition(t, 5*time.Second, "the move to wait for the uncommitted tag writer", func() bool {
		select {
		case <-done:
			t.Fatalf("request finished before the writer committed: %d %s", w.Code, w.Body)
		default:
		}
		var blocked bool
		// Observe in a separate session; the writer must keep its transaction open until the move is waiting.
		if err := monitor.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname = current_database()
			AND $1 = ANY(pg_blocking_pids(pid)))`, int32(writer.Conn().PgConn().PID())).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("move did not finish after the competing writer committed")
	}
	if w.Code != http.StatusConflict || readPostgresGroupRows(t, observer) != winner || !reflect.DeepEqual(groupCache(t, ft.s), cache) {
		t.Fatalf("stale move must return 409, preserve the winner and leave both caches alone: %d %s", w.Code, w.Body)
	}
}
