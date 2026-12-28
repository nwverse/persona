package travel

import (
	"errors"
	"maps"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

var (
	ErrDates  = errors.New("Choose a different start date and check the dates on this trip.")
	ErrUnsafe = errors.New("Resolve the invalid times before moving the trip. No dates were changed.")
)

type Shift struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Days      int    `json:"days"`
	NewEnd    string `json:"new_end,omitempty"`
	Moved     int    `json:"dated_plans"`
	Unchanged int    `json:"undated_plans"`
	Before    Totals `json:"before"`
	After     Totals `json:"after"`
	CanApply  bool   `json:"can_apply"`
	Token     string `json:"preview,omitempty"`
	Plans     []Plan `json:"-"`
}

type Receipt struct {
	ID        string `json:"trip_id"`
	Start     string `json:"start"`
	End       string `json:"end,omitempty"`
	Moved     int    `json:"dated_plans"`
	UndoStart string `json:"undo_start"`
	UndoToken string `json:"undo_preview"`
}

func (t *Trip) token(to string) string {
	if rev := t.Revision(); rev != "" {
		return digest("shift-v1", rev, to)
	}
	return ""
}

// Preview shifts only stored local dates. Keeping wall clocks fixed can
// change actual durations and connections, so resolve every instant again.
func (t *Trip) Preview(to string) (Shift, error) {
	s, _, err := t.propose(to, time.Time{})
	return s, err
}

func (t *Trip) propose(to string, now time.Time) (Shift, *kernel.Space, error) {
	if !t.Enabled() {
		return Shift{}, nil, ErrDisabled
	}
	from := text(t.record, "start")
	a, aOK := civil(from)
	b, bOK := civil(to)
	if !aOK || !bOK || from == to || (text(t.record, "end") != "" && text(t.record, "end") < from) {
		return Shift{}, nil, ErrDates
	}
	days := int((b.Unix() - a.Unix()) / 86400)
	next, err := t.moveDates(days, now)
	if err != nil {
		return Shift{}, nil, err
	}
	after, err := Open(next, t.record.ID)
	if err != nil {
		return Shift{}, nil, err
	}
	before, result := t.Report(), after.Report()
	s := Shift{From: from, To: to, Days: days, NewEnd: result.End,
		Moved: result.Totals.Plans - result.Totals.Undated, Unchanged: result.Totals.Undated,
		Before: before.Totals, After: result.Totals, Plans: result.Plans}
	// Both directions must be representable. In particular the newly chosen
	// time must exist on a spring-forward day, and undo must also be valid.
	if s.Before.InvalidTimes == 0 && s.After.InvalidTimes == 0 && len(result.Warnings) == 0 {
		s.Token = t.token(to)
		s.CanApply = s.Token != ""
	}
	return s, next, nil
}

// Only four date properties can change here. Copy each values map before
// validation because Base.Check canonicalizes every entry in place. Checking
// the whole batch once avoids rechecking a large space for every stop.
func (t *Trip) moveDates(days int, now time.Time) (*kernel.Space, error) {
	fields := map[string][]string{t.record.ID: {"start", "end"}}
	for _, p := range t.plans {
		if text(p, "date") != "" {
			fields[p.ID] = []string{"date", "end_date"}
		}
	}
	next := *t.space
	next.Entities = make([]*kernel.Entity, len(t.space.Entities))
	for i, src := range t.space.Entities {
		e := *src
		e.Values = maps.Clone(src.Values)
		next.Entities[i] = &e
		for _, key := range fields[e.ID] {
			value := text(src, key)
			if value == "" {
				continue
			}
			day, err := shiftDay(value, days)
			if err != nil {
				return nil, err
			}
			e.Values[key] = day
			if !now.IsZero() {
				e.Updated = now
			}
		}
	}
	check := kernel.Base{Format: 1, Spaces: []*kernel.Space{&next}}
	if err := check.Check(); err != nil {
		return nil, err
	}
	return &next, nil
}

// Apply must run under Storage.Update. The only client-controlled inputs are
// the requested day and guard. Never accept dates or record lists from a
// preview response as the mutation. Undo is another guarded move.
func (t *Trip) Apply(now time.Time, to, token string) (Receipt, error) {
	if !t.Enabled() {
		return Receipt{}, ErrDisabled
	}
	if token == "" || token != t.token(to) {
		return Receipt{}, ErrStale
	}
	proposal, next, err := t.propose(to, now)
	if err != nil {
		return Receipt{}, err
	}
	if !proposal.CanApply {
		return Receipt{}, ErrUnsafe
	}
	after, err := Open(next, t.record.ID)
	if err != nil {
		return Receipt{}, err
	}
	receipt := Receipt{ID: t.record.ID, Start: to, End: proposal.NewEnd, Moved: proposal.Moved,
		UndoStart: proposal.From, UndoToken: after.token(proposal.From)}
	if receipt.UndoToken == "" {
		return Receipt{}, ErrUnsafe
	}
	*t.space = *next
	return receipt, nil
}
