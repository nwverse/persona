package supervisionstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/directionid/directionidadapt"
	"github.com/nwverse/persona/server/internal/modapi"
	"pgregory.net/rapid"
)

// seatStore is a real store with no seats. Its settings writes are those every release makes: who leads, in order, and
// the direction records.
type seatStore struct {
	*testing.T
	*db.DB
}

func seatDB(t *testing.T) seatStore {
	t.Helper()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("database fixture unavailable")
	}
	st, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer st.Close()
		if again, err := db.Open(context.Background(), url, db.ManagerSet); err == nil { // a test may close its own
			defer again.Close()
			_ = again.TruncateForTest(context.Background())
		}
	})
	return seatStore{t, st}
}

func pinned(leaders, book string) map[string]any {
	return map[string]any{"assistant": json.RawMessage(`{"leaders":` + leaders + `}`), "assistant.directions": json.RawMessage(book)}
}

func (s seatStore) pin(leaders, book string) {
	s.Helper()
	if err := s.PutSettings(context.Background(), pinned(leaders, book)); err != nil {
		s.Fatal(err)
	}
}

// takeover is a handoff as the seats record it: the live seat of from ends and to's begins, in one transaction.
func takeover(ctx context.Context, tx pgx.Tx, from, to, direction string) error {
	_, err := tx.Exec(ctx, `SELECT assistant_lock_supervisors()`)
	if err != nil {
		return err
	}
	var old, next int64
	if err := tx.QueryRow(ctx, `SELECT max(seat_id) FROM assistant_supervisors WHERE conversation_id=$1`, from).Scan(&old); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE assistant_supervisors SET ended_at=clock_timestamp() WHERE seat_id=$1 AND ended_at IS NULL`, old); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `INSERT INTO assistant_supervisors(conversation_id,scope) VALUES($1,'direction') RETURNING seat_id`, to).Scan(&next); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO assistant_direction_successions(seat_id,from_seat_id,direction_id) VALUES($1,$2,$3)`, next, old, direction)
	return err
}

func (s seatStore) handOver(from, to, direction string) {
	s.Helper()
	if err := s.Transaction(context.Background(), func(tx pgx.Tx) error { return takeover(context.Background(), tx, from, to, direction) }); err != nil {
		s.Fatal(err)
	}
}

func (s seatStore) ids() Identities {
	s.Helper()
	ids, err := Open(s.DB, "main-1", "", nil).Identities(context.Background(), nil)
	if err != nil {
		s.Fatal(err)
	}
	return ids
}

// reaches checks what an existing entry point does with each id: the fixed id of the direction it means, and who leads
// it. "x:x>y" is id x, the direction fixed to x, led by y.
func (s seatStore) reaches(when string, want ...string) {
	s.Helper()
	ids := s.ids()
	for _, w := range want {
		id, _, _ := strings.Cut(w, ":")
		d := ids.Of(id)
		lead, _ := ids.Lead(d)
		if got := id + ":" + directionidadapt.Store(d).ID + ">" + lead; got != w {
			s.Errorf("%s: got %s, want %s", when, got, w)
		}
	}
}

// x hands its direction to y and then leads another one. Spelled "x", a caller means the one x leads; the direction
// whose fixed id is "x" is reached through y alone. Every step but the handoff is a settings write as released
// managers make it, so this is also what a rolled-back manager leaves behind.
func TestDirectionKeepsItsIDAcrossLeads(t *testing.T) {
	s := seatDB(t)
	s.pin(`["x","o"]`, `{"x":{},"o":{},"past":{"ended_at":"2025-01-01T00:00:00Z"}}`)
	s.reaches("pinned", "x:x>x", "o:o>o", "past:past>past", "nobody:>", ":>")

	s.handOver("x", "y", "x")
	s.reaches("handed over", "y:x>y", "x:x>y", "o:o>o")

	s.pin(`["o","y"]`, `{"y":{"name":"Renamed"},"o":{}}`)
	s.reaches("reordered and renamed by a release without ids", "y:x>y", "o:o>o")

	s.pin(`["o"]`, `{"y":{"ended_at":"2026-01-01T00:00:00Z"},"o":{}}`)
	s.reaches("unpinned", "y:x>y")
	s.pin(`["o","y"]`, `{"y":{},"o":{}}`)
	s.reaches("pinned again", "y:x>y", "x:x>y")

	s.pin(`["o","y","x"]`, `{"y":{},"o":{},"x":{}}`)
	own := directionidadapt.Store(s.ids().Of("x")).ID
	if !strings.HasPrefix(own, "dir_seat_") {
		t.Fatalf("the old lead pinned again leads %q", own)
	}
	s.reaches("the old lead pinned again", "x:"+own+">x", "y:x>y", own+":"+own+">x")
	s.pin(`["o","y"]`, `{"y":{},"o":{},"x":{}}`)
	s.reaches("and unpinned: nothing falls through to what y leads", "x:"+own+">x", "y:x>y")
	s.pin(`["o","y","x"]`, `{"y":{},"o":{},"x":{}}`)
	s.reaches("and pinned once more", "x:"+own+">x", "y:x>y")

	s.pin(`["o","z","x"]`, `{"z":{},"o":{},"x":{}}`)
	s.reaches("handed over by a release without ids: an end and a new direction", "z:z>z", "y:x>y", "x:"+own+">x")
	s.handOver("o", "y", "o")
	s.reaches("y takes over o", "y:o>y", "o:o>y")
	if lead, ok := s.ids().Lead(direction("x")); ok {
		t.Errorf("the ended direction x is answered with %s, which leads another now", lead)
	}
	s.handOver("y", "w", "o")
	s.reaches("and passes it on: y goes back to what it led last", "w:o>w", "o:o>w", "y:x>y")

	list, _, err := Identify(t.Context(), Open(s.DB, "main-1", "", nil), func(context.Context) ([]string, error) { return []string{"w", "x", "y", "z"}, nil }, func(s string) string { return s },
		func(lead string, key modapi.WorkspaceDirectionKey) string { return lead + "=" + string(key) })
	if want := []string{"w=o", "x=" + own, "y=x", "z=z"}; err != nil || !slices.Equal(list, want) {
		t.Errorf("identified %v (%v), want %v", list, err, want)
	}
}

// Two conversations take over one seat at once: one of them leads, and the other's attempt leaves nothing, neither a
// seat nor an ended term. Writers of earlier releases go on meanwhile, and none of them fails.
func TestDirectionHasOneLead(t *testing.T) {
	s := seatDB(t)
	s.pin(`["x"]`, `{"x":{}}`)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	takes := func(to string) error {
		return s.Transaction(ctx, func(tx pgx.Tx) error { return takeover(ctx, tx, "x", to, "x") })
	}
	results := make(chan error, 2)
	writers := make(chan error, 1)
	for _, to := range []string{"y", "z"} {
		go func() { results <- takes(to) }()
	}
	go func() {
		for i := range 40 {
			if err := s.PutSetting(ctx, "assistant.directions", json.RawMessage(fmt.Sprintf(`{"x":{"notes":"%d"}}`, i))); err != nil {
				writers <- err
				return
			}
		}
		writers <- nil
	}()
	var refused *pgconn.PgError
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.As(second, &refused) || refused.Code != "23505" || refused.TableName != "assistant_direction_successions" {
		t.Errorf("two takeovers: %v, %v", first, second)
	}
	if err := <-writers; err != nil {
		t.Errorf("an earlier release's write: %v", err)
	}
	lead, ok := s.ids().Lead(direction("x"))
	if !ok || lead != "y" && lead != "z" {
		t.Errorf("the direction is led by %q", lead)
	}
	var left string
	if err := s.Transaction(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT (SELECT string_agg(conversation_id||CASE WHEN ended_at IS NULL THEN '*' ELSE '' END,' ' ORDER BY seat_id)
			FROM assistant_supervisors)||' '||(SELECT count(*) FROM assistant_direction_successions)||' '||(SELECT value->>'leaders' FROM settings WHERE key='assistant')`).Scan(&left)
	}); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(`x %s* 1 ["%[1]s"]`, lead); left != want {
		t.Errorf("seats, takeovers and leaders: %s, want %s", left, want)
	}
}

// A takeover that cannot be followed is an error, never the conversation's own id: that would be another direction.
func TestIdentitiesRefuseABrokenSuccession(t *testing.T) {
	s := seatDB(t)
	s.pin(`["x","o"]`, `{"x":{},"o":{}}`)
	s.handOver("x", "y", "x")
	exec := func(query string) error {
		return s.Transaction(context.Background(), func(tx pgx.Tx) error { _, err := tx.Exec(context.Background(), query); return err })
	}
	var refused *pgconn.PgError
	for _, query := range []string{
		`INSERT INTO assistant_direction_successions(seat_id,from_seat_id,direction_id) SELECT max(seat_id)+2,max(seat_id),'x' FROM assistant_supervisors`,
		`DELETE FROM assistant_supervisors WHERE conversation_id='x'`,
	} {
		if err := exec(query); !errors.As(err, &refused) || refused.Code != "23503" {
			t.Errorf("a takeover without its seats is stored: %v", err)
		}
	}
	unreadable := func(when string, ctx context.Context) {
		t.Helper()
		d := Open(s.DB, "main-1", "", nil)
		if ids, err := d.Identities(ctx, []string{"o", "y"}); err == nil || ids.Of("y") != direction("") {
			t.Errorf("%s: y leads %v (%v)", when, ids.Of("y"), err)
		}
	}
	if _, ok := Open(s.DB, "main-1", "", nil).ActiveSupervisor(t.Context(), "y"); !ok {
		t.Error("no seat to read")
	}
	if err := exec(`UPDATE assistant_direction_successions SET direction_id='o'`); err != nil {
		t.Fatal(err)
	}
	unreadable("the takeover names another direction", t.Context())
	if err := exec(`UPDATE assistant_direction_successions SET direction_id='x'`); err != nil {
		t.Fatal(err)
	}
	s.reaches("readable again", "y:x>y")
	if err := exec(`UPDATE assistant_supervisors SET scope='space',space_slug='garden' WHERE conversation_id='x'`); err != nil {
		t.Fatal(err)
	}
	unreadable("the seat taken over is no direction's", t.Context())
	s.Close()
	unreadable("the read fails", t.Context())
}

// Without seats every direction is its conversation's.
func TestIdentitiesWithoutSeats(t *testing.T) {
	ids, err := Open(nil, "main-1", "", nil).Identities(t.Context(), []string{"x", "y"})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"x": "x", "y": "y", "z": "", "": ""} {
		if got, _ := ids.Lead(ids.Of(id)); got != want {
			t.Errorf("%q reaches %q, want %q", id, got, want)
		}
	}
}

// x handed its direction to y; c gave up its own for d's. What a caller names and what is stored are two readings of the
// same text, and a key that would come back as another direction's is not shown.
func TestStoredKeysAreNotReadAsNames(t *testing.T) {
	s := seatDB(t)
	s.pin(`["x","d","c"]`, `{}`)
	s.pin(`["x","d"]`, `{}`)
	s.handOver("x", "y", "x")
	s.handOver("d", "c", "d")
	const none = "-"
	shown := func(conversation string, ok bool) string {
		if !ok {
			return none + conversation
		}
		return conversation
	}
	check := func(when string, want map[string][5]string) {
		t.Helper()
		ids := s.ids()
		for id, w := range want {
			if got := [5]string{ids.Fixed(id), ids.Led(id), shown(ids.Current(id)), shown(ids.Shown(id)), shown(ids.Filed(id))}; got != w {
				t.Errorf("%s: %q is fixed, led, current, shown, filed %q, want %q", when, id, got, w)
			}
		}
	}
	check("x leads nothing", map[string][5]string{
		"x": {"x", "", "y", "y", "y"}, "y": {"x", "x", "y", none, "y"},
		"d": {"d", "", "c", "c", "c"}, "c": {"d", "d", "c", none, none},
		"main-1": {"main-1", "main-1", "main-1", "main-1", "main-1"}, "A name": {"A name", "A name", "A name", "A name", "A name"}, "": {},
	})
	s.pin(`["y","c","x"]`, `{}`)
	own := directionidadapt.Store(s.ids().Of("x")).ID
	check("x leads another", map[string][5]string{"x": {own, own, "x", "y", "y"}, own: {own, "", "x", "x", "x"}, "y": {"x", "x", "y", none, "y"}})

	ids, err := ReadIdentities(t.Context(), s.DB)
	if err != nil || ids.Fixed("y") != "x" {
		t.Errorf("read from the store alone, y's direction is %q (%v)", ids.Fixed("y"), err)
	}
	if ids, err := ReadIdentities(t.Context(), struct{}{}); err != nil || ids.Fixed("y") != "y" {
		t.Errorf("without seats, y's direction is %q (%v)", ids.Fixed("y"), err)
	}
}

// Whatever the order of pins and takeovers: an id once given is never given to another direction, a takeover keeps it,
// and the conversation a direction is answered with names that direction again, so a write sent back with it cannot
// reach another one.
func TestIdentitiesProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		names := rapid.SampledFrom([]string{"a", "b", "c", "d"})
		ids := newIdentities()
		active := map[string]int64{} // the seat of each conversation in office
		for id := range rapid.Int64Range(1, 25).Draw(rt, "seats") {
			c := names.Draw(rt, "conversation")
			if active[c] != 0 {
				delete(active, c) // unpinned
				continue
			}
			known := len(ids.lead)
			next := seat{id: id + 1, conversation: c}
			from := names.Draw(rt, "from")
			d := ids.held(from)
			if active[from] != 0 && rapid.Bool().Draw(rt, "takeover") {
				next.from, next.taken = active[from], directionidadapt.Store(d).ID
				delete(active, from)
			}
			again := ids.held(c)
			if err := ids.add(next); err != nil {
				rt.Fatal(err)
			}
			active[c] = next.id
			switch got := ids.Of(c); {
			case next.taken != "" && got != d:
				rt.Fatalf("%s took over %v and leads %v", c, d, got)
			case next.taken == "" && again != direction("") && got != again:
				rt.Fatalf("%s came back to %v and leads %v", c, again, got)
			case next.taken == "" && again == direction("") && len(ids.lead) != known+1:
				rt.Fatalf("%s began a direction under an id already given: %v", c, got)
			}
			for c := range active {
				if lead, ok := ids.Lead(ids.Of(c)); !ok || lead != c {
					rt.Fatalf("active lead %s reaches %q", c, lead)
				}
			}
			shownBy := map[string]string{}
			for d := range ids.lead {
				key := directionidadapt.Store(d).ID
				if lead, ok := ids.Shown(key); ok {
					if ids.Fixed(lead) != key || shownBy[lead] != "" {
						rt.Fatalf("%s is shown as %s, as is %q, and saved as %s", key, lead, shownBy[lead], ids.Fixed(lead))
					}
					shownBy[lead] = key
				}
				if lead, ok := ids.Lead(d); ok && ids.Of(lead) != d {
					rt.Fatalf("%v is answered with %s, which names %v", d, lead, ids.Of(lead))
				}
			}
		}
	})
}
