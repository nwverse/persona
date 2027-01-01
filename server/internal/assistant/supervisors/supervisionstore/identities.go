package supervisionstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/directionid"
	"github.com/nwverse/persona/server/internal/directionid/directionidadapt"
)

// Identities tells directions from the conversations that lead them, as of one read. It is the only way from one to
// the other: a direction keeps its id while its lead changes, so the same text can name a direction one conversation
// leads and, as a conversation, lead another (#52733).
type Identities struct {
	led  map[string][]directionid.ID // what each conversation has led, latest last
	lead map[directionid.ID]string   // who leads each, or led it last
	term map[int64]directionid.ID    // what each seat is a term of
}

func newIdentities() Identities {
	return Identities{led: map[string][]directionid.ID{}, lead: map[directionid.ID]string{}, term: map[int64]directionid.ID{}}
}

// errSuccession is a takeover that does not agree with the seats. What it breaks is who leads what, so nothing is
// answered from such a read: falling back to the conversation's own id would name another direction.
var errSuccession = errors.New("a direction's succession names a seat that is missing or a term of another direction")

// seat is one term of a direction as stored: from is the seat of another conversation it took over, and taken the
// direction that was (0 and "": it took over none).
type seat struct {
	id, from            int64
	conversation, taken string
}

// add names the direction of the next seat, seats being added in the order they began. Older managers add seats too
// and know nothing of ids, so the rule needs only what every seat has:
//   - a takeover goes on with the direction it names;
//   - a conversation back in office goes on with the latest direction it was the last to lead;
//   - any other seat begins a direction, named after the conversation, or after the seat once a direction that the
//     conversation handed over has that name.
func (i Identities) add(s seat) error {
	d := direction(s.taken)
	if s.from == 0 {
		d = i.held(s.conversation)
	} else if before, known := i.term[s.from]; !known || before != d {
		return fmt.Errorf("%w: seat %d, from %d", errSuccession, s.id, s.from)
	}
	if d == direction("") {
		d = direction(s.conversation)
		if _, named := i.lead[d]; named {
			d = direction("dir_seat_" + strconv.FormatInt(s.id, 10))
		}
	}
	i.led[s.conversation], i.lead[d], i.term[s.id] = append(i.led[s.conversation], d), s.conversation, d
	return nil
}

// held is the latest direction conversation leads or was the last to lead; no direction when it is none's last lead.
func (i Identities) held(conversation string) directionid.ID {
	for _, d := range slices.Backward(i.led[conversation]) {
		if i.lead[d] == conversation {
			return d
		}
	}
	return direction("")
}

// Of is the direction id names where a caller may mean either: the one the conversation id leads or led last, else the
// one that id is fixed to, else no direction. A caller that kept a fixed id must not ask here with it: once its
// direction has changed hands, a conversation spelled the same can lead another.
func (i Identities) Of(id string) directionid.ID {
	if d := i.held(id); d != direction("") {
		return d
	}
	if _, known := i.lead[direction(id)]; known {
		return direction(id)
	}
	return direction("")
}

// Lead is the conversation that leads d, or led it last. It is false for no direction, for one unknown, and for an
// ended one whose last lead has led another since: Of its answer is always d again, so no write through it can reach
// another direction.
func (i Identities) Lead(d directionid.ID) (conversation string, ok bool) {
	conversation, ok = i.lead[d]
	return conversation, ok && i.held(conversation) == d
}

func direction(id string) directionid.ID {
	return directionidadapt.Restore(directionidadapt.Record{ID: id})
}

// Identities reads them from the seats, whole or not at all: an error when they, or a takeover among them, cannot be
// read. Only a store that has no seats, which no manager runs on, keeps every direction under the conversation that
// leads it: known are those.
func (d Directory) Identities(ctx context.Context, known []string) (Identities, error) {
	ids := newIdentities()
	if d.repo == nil {
		for i, id := range known {
			if err := ids.add(seat{id: int64(i) + 1, conversation: id}); err != nil {
				return Identities{}, err
			}
		}
		return ids, nil
	}
	err := d.repo.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT s.seat_id,s.conversation_id,coalesce(t.from_seat_id,0),coalesce(t.direction_id,'')
 FROM assistant_supervisors s LEFT JOIN assistant_direction_successions t USING (seat_id)
 WHERE s.scope='direction' ORDER BY s.seat_id`)
		if err != nil {
			return err
		}
		var s seat
		_, err = pgx.ForEachRow(rows, []any{&s.id, &s.conversation, &s.from, &s.taken}, func() error { return ids.add(s) })
		return err
	})
	if err != nil {
		return Identities{}, err
	}
	return ids, nil
}

// FindDirection is the one of list, the directions by the conversation that leads each, that id names; missing when none
// is.
func FindDirection[V any](ctx context.Context, d Directory, list []V, conversation func(V) string, id string, missing error) (found V, err error) {
	known := make([]string, len(list))
	for i, v := range list {
		known[i] = conversation(v)
	}
	ids, err := d.Identities(ctx, known)
	if err != nil {
		return found, err
	}
	if lead, ok := ids.Lead(ids.Of(id)); ok {
		if i := slices.Index(known, lead); i >= 0 {
			return list[i], nil
		}
	}
	return found, missing
}
