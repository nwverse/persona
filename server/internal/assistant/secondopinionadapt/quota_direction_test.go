package secondopinionadapt

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// quotaHost answers only what the quota asks.
type quotaHost struct {
	Host
	store Settings
}

func (h quotaHost) ReviewSettings() Settings                { return h.store }
func (h quotaHost) Now() time.Time                          { return time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC) }
func (h quotaHost) Location(context.Context) *time.Location { return time.UTC }

// The day's reviews of a direction count for it whoever asks: x handed its direction to y and leads another.
func TestReviewQuotaIsTheDirections(t *testing.T) {
	if os.Getenv(dbtest.Env) == "" {
		t.Skip(dbtest.Env + " not set")
	}
	store, err := db.Open(t.Context(), os.Getenv(dbtest.Env), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if err := store.Transaction(t.Context(), func(tx pgx.Tx) error { _, err := tx.Exec(t.Context(), sql); return err }); err != nil {
			t.Fatal(err)
		}
	}
	p := NewClient(quotaHost{store: store})
	asked := func(lead string, want int) {
		t.Helper()
		got, err := p.reserveReview(t.Context(), assistantwire.SecondOpinionDirectionID(lead), "", nil, func() bool { return true })
		if err != nil || int(got.Used) != want {
			t.Errorf("a review for %s is number %v (%v), want %d", lead, got.Used, err, want)
		}
	}
	exec(`INSERT INTO assistant_supervisors(conversation_id,scope) VALUES('x','direction')`)
	asked("x", 1)
	exec(`UPDATE assistant_supervisors SET ended_at=now() WHERE conversation_id='x'`)
	exec(`INSERT INTO assistant_supervisors(conversation_id,scope) VALUES('y','direction')`)
	exec(`INSERT INTO assistant_direction_successions(seat_id,from_seat_id,direction_id)
		SELECT max(seat_id),min(seat_id),'x' FROM assistant_supervisors`)
	exec(`INSERT INTO assistant_supervisors(conversation_id,scope) VALUES('x','direction')`)
	asked("y", 2)
	asked("x", 1)
	asked("default", 1)
	var stored map[string]int
	if _, err := store.Setting(t.Context(), quotaSettingKey, &stored); err != nil || stored["x|2027-01-02"] != 2 || len(stored) != 3 {
		t.Errorf("stored quotas %v (%v)", stored, err)
	}
	exec(`UPDATE assistant_direction_successions SET direction_id='elsewhere'`)
	if _, err := p.reserveReview(t.Context(), assistantwire.SecondOpinionDirectionID("y"), "", nil, func() bool { return true }); err == nil {
		t.Error("a review was counted without knowing whose")
	}
}
