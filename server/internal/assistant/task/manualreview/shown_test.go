package manualreview

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
)

type countedSeats struct {
	reads  int
	failed error
}

func (s *countedSeats) Identities(context.Context, []string) (supervisionstore.Identities, error) {
	s.reads++
	return supervisionstore.Identities{}, s.failed
}

// However many directions it names, the configuration is shown, prepared and applied with one read of the seats, and
// with seats that cannot be read, not at all.
func TestConfigurationReadsTheSeatsOnce(t *testing.T) {
	ctx, st := t.Context(), &platformtest.MemStore{}
	var named []string
	for i := range 30 {
		named = append(named, fmt.Sprintf(`"team-%d":"off"`, i))
	}
	raw := `{"mode":"enforce","directions":{` + strings.Join(named, ",") + `}}`
	if _, err := Save(ctx, st, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	tasks := []Task{NewTask("review", "", "", "team-1"), NewTask("review", "", "", "team-2")}
	for name, use := range map[string]func(Seats) error{
		"shown":    func(s Seats) error { _, err := Shown(ctx, st, s); return err },
		"prepared": func(s Seats) error { _, err := Prepare(ctx, st, s, []byte(raw)); return err },
		"applied": func(s Seats) error {
			_, err := NewGate(st, s, nil, t.Logf).Enforce(ctx, "team-3", tasks, false)
			return err
		},
	} {
		seats := &countedSeats{}
		if err := use(seats); err != nil || seats.reads != 1 {
			t.Errorf("%s: read the seats %d times (%v), want once", name, seats.reads, err)
		}
		unread := errors.New("seats unread")
		if err := use(&countedSeats{failed: unread}); !errors.Is(err, unread) {
			t.Errorf("%s without the seats: %v", name, err)
		}
	}
}

// Nothing changed hands: what is stored is what the owner wrote, and it is shown as stored, to the byte. One that does
// not parse is shown too, so that it can be replaced.
func TestConfigurationKeepsItsBytes(t *testing.T) {
	ctx, st := t.Context(), &platformtest.MemStore{}
	const raw = `{ "directions": {"team":"enforce"},  "mode":"off" }`
	change, err := Prepare(ctx, st, &countedSeats{}, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if before, after := change.Preview(); before != `"off"` || after != raw || change.Stored() != raw {
		t.Errorf("%s to %s, stored as %s", before, after, change.Stored())
	}
	if _, err := Save(ctx, st, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	kept, err := Document(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Shown(ctx, st, &countedSeats{}); err != nil || got != kept {
		t.Errorf("%s shown as %s (%v)", kept, got, err)
	}
	if err := st.PutSetting(ctx, Key, "sometimes"); err != nil {
		t.Fatal(err)
	}
	if got, err := Shown(ctx, st, &countedSeats{}); err != nil || got != `"sometimes"` {
		t.Errorf("shown as %s (%v)", got, err)
	}
	if _, err := Prepare(ctx, st, &countedSeats{}, []byte(raw)); err != nil {
		t.Errorf("not replaced: %v", err)
	}
}
