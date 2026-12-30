package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// Failure is what one look at a commit saw: the checks that fail on it at at.
type Failure struct {
	key    string
	at     time.Time
	passed time.Time
	seen   time.Time
	checks []string
	row    string
	detail json.RawMessage
}

// NewFailure is a look at at, kept under key, which names the commit and who is told.
func NewFailure(key string, at time.Time, checks []string) Failure {
	return Failure{key: key, at: at, checks: checks}
}

// PassedAt adds a pass the looking task saw itself. One another task saw is in the ledger.
func (f Failure) PassedAt(at time.Time) Failure { f.passed = at; return f }

// SeenAt is when the task last looked before, if it saw this commit fail then too.
func (f Failure) SeenAt(at time.Time) Failure { f.seen = at; return f }

// Row is the cursor of the Inbox item a notice of this look gets, and detail what its recipient is told of.
func (f Failure) Row(cursor string, detail json.RawMessage) Failure {
	f.row, f.detail = cursor, detail
	return f
}

// Notice is the announcement of a failure. Its time names it: retries, restarts and other looks that go on with it
// keep the time, the checks and the detail it was opened with.
type Notice struct{ record openNotice }

func (n Notice) At() time.Time           { return n.record.At }
func (n Notice) Row() string             { return n.record.Row }
func (n Notice) Detail() json.RawMessage { return n.record.Detail }

type openNotice struct {
	At     time.Time
	Checks []string
	Row    string          `json:",omitempty"`
	Detail json.RawMessage `json:",omitempty"`
	Owner  string          `json:",omitempty"`
	Muted  bool            `json:",omitempty"`
	Filed  bool            `json:",omitempty"`
	Handed bool            `json:",omitempty"`
}

// activityLedger is all that decides whether a failure on one commit is new. A failing check is announced when it has
// not been since the checks last passed. Neither the order of the looks nor what they saw in between matters: a check
// that runs again is not a pass, and a list of failures that shrinks or comes back holds nothing new.
type activityLedger struct {
	Passed time.Time            `json:",omitzero"`
	Unsure bool                 `json:",omitempty"` // that pass was read when a notice was about to go out, by no look
	Told   map[string]time.Time `json:",omitempty"` // check: its last announcement
	Rowed  map[string]time.Time `json:",omitempty"` // check: its last Inbox item
	Open   *openNotice          `json:",omitempty"` // the last announcement, finished or not
	Taken  time.Time            `json:",omitzero"`  // when it took over records of an earlier version

	// A supervisor's record of an earlier version: told at Since of whatever failed.
	Since time.Time `json:",omitzero"`
	Done  bool      `json:",omitempty"`
}

// covers reports whether each of checks is in seen since the last pass. A check that failed covers its cancellation; one
// that was only cancelled says nothing of a real failure.
func (l *activityLedger) covers(seen map[string]time.Time, checks []string) bool {
	return !slices.ContainsFunc(checks, func(c string) bool {
		return !seen[c].After(l.Passed) && !seen[strings.TrimSuffix(c, ":cancelled")].After(l.Passed)
	})
}

func (l *activityLedger) current() bool { return l.Open != nil && l.Open.At.After(l.Passed) }

// observe takes in a look and reports whether the open notice still owes something to it.
func (l *activityLedger) observe(f Failure, owner string, rows bool) bool {
	if f.passed.After(l.Passed) {
		l.Passed, l.Unsure = f.passed, false
	}
	if !f.at.After(l.Passed) {
		return false // read before the checks passed
	}
	if l.covers(l.Told, f.checks) && (!rows || l.covers(l.Rowed, f.checks)) {
		return false
	}
	if l.current() && !l.Open.Handed {
		if l.goesOn(f) {
			return true
		}
		if l.Open.Owner != "" && l.Open.Owner != owner && f.at.Sub(l.Open.At) <= ownerWait {
			return false // its message may be out already. What is new here still fails at the next look
		}
	}
	l.Open = &openNotice{At: f.at, Checks: f.checks, Row: f.row, Detail: f.detail}
	return true
}

// goesOn reports whether the open notice says all that is new in f.
func (l *activityLedger) goesOn(f Failure) bool {
	return !slices.ContainsFunc(f.checks, func(c string) bool {
		return !slices.Contains(l.Open.Checks, c) && !l.covers(l.Told, []string{c})
	})
}

func (l *activityLedger) mark(seen *map[string]time.Time, checks []string, at time.Time) {
	if *seen == nil {
		*seen = map[string]time.Time{}
	}
	for _, c := range checks {
		if (*seen)[c].Before(at) {
			(*seen)[c] = at
		}
	}
}

// stands reports whether the notice of at about checks may still go out: the checks have not passed since, and no later
// notice took them over.
func (l *activityLedger) stands(at time.Time, checks []string) bool {
	if l.current() && l.Open.At.Equal(at) {
		return true
	}
	if l.current() && l.Open.Owner != "" && !l.Open.Handed && !slices.ContainsFunc(checks, func(c string) bool { return !slices.Contains(l.Open.Checks, c) }) {
		return false
	}
	return slices.ContainsFunc(checks, func(c string) bool {
		told := l.Told[c]
		return told.After(l.Passed) && (told.Equal(at) || told.Equal(l.Taken))
	})
}

// ownerWait is how long a notice stays with the task that began to hand it over. Its claim retries every pass, so after
// this the task is gone and another takes over.
const ownerWait = 15 * time.Minute

// ErrNotSent is what deliver returns when the recipient can no longer take the notice: another may.
var ErrNotSent = errors.New("the notice was not sent")

// RouteActivity files f in the Inbox and hands it to owner, each once per failure. file and deliver must be idempotent
// for one notice; they run outside transactions, and the observation claim resumes after either fails. Without an owner
// the notice waits for the first task that can take it. filter: a muted item is not handed over. confirm asks the forge
// again: a look that raced the pass found while sending may still show the failure from before it.
func (o Outbox) RouteActivity(ctx context.Context, f Failure, owner string, filter bool, confirm func() (bool, error), takeover func() (Takeover, error), file func(Notice) (bool, error), deliver func(Notice) error) error {
	if owner != "" {
		if err := o.finishBefore(ctx, f, owner, deliver); err != nil {
			return err
		}
	}
	l, due, err := o.openActivity(ctx, f, owner, true, confirm, takeover)
	if err != nil || !due {
		return err
	}
	at, muted := l.Open.At, l.Open.Muted
	if !l.Open.Filed && !l.covers(l.Rowed, l.Open.Checks) {
		if muted, err = file(Notice{*l.Open}); err != nil {
			return err
		}
	}
	l, err = o.updateActivity(ctx, f.key, func(l *activityLedger) {
		if !l.current() || !l.Open.At.Equal(at) || l.Open.Handed {
			return
		}
		l.Open.Filed, l.Open.Muted = true, muted
		l.mark(&l.Rowed, l.Open.Checks, at)
		if l.covers(l.Told, l.Open.Checks) { // announced by an earlier version, which left no item
			l.Open.Handed = true
			return
		}
		if owner != "" && (l.Open.Owner == "" || f.at.Sub(at) > ownerWait) || filter && muted {
			l.Open.Owner = owner
		}
		if filter && muted {
			l.Open.Handed = true
			l.mark(&l.Told, l.Open.Checks, at)
		}
	})
	if err != nil || !l.current() || !l.Open.At.Equal(at) || l.Open.Handed || owner == "" || l.Open.Owner != owner {
		return err
	}
	return o.finishActivity(ctx, f.key, *l.Open, deliver(Notice{*l.Open}))
}

// TellActivity tells the supervisor of one task of f by the same rule. passes is the ledger that keeps the passes of the
// commit. A failure the task saw before there was a record went the usual way.
func (o Outbox) TellActivity(ctx context.Context, f Failure, passes string, tell func(since time.Time) error) error {
	var shared activityLedger
	if _, err := o.settings.Setting(ctx, passes, &shared); err != nil {
		return err
	}
	if shared.Passed.After(f.passed) {
		f.passed = shared.Passed
	}
	var before activityLedger
	if _, err := o.settings.Setting(ctx, f.key, &before); err != nil {
		return err
	}
	known := f.seen.After(f.passed) && before.Open == nil && before.Told == nil && before.Since.IsZero()
	say := func(n Notice) error { return tell(n.At()) }
	if err := o.finishBefore(ctx, f, "", say); err != nil {
		return err
	}
	l, due, err := o.openActivity(ctx, f, "", false, nil, nil)
	if err != nil || !due {
		return err
	}
	var told error
	if !known {
		told = say(Notice{*l.Open})
	}
	return o.finishActivity(ctx, f.key, *l.Open, told)
}

// finishBefore finishes the notice that owner began, whatever the later look f sees. It may have gone out with only the
// answer lost: the outbox knows, and what it said must not be said again.
func (o Outbox) finishBefore(ctx context.Context, f Failure, owner string, deliver func(Notice) error) error {
	var l activityLedger
	if _, err := o.settings.Setting(ctx, f.key, &l); err != nil || !l.current() || l.Open.Handed || l.Open.Owner != owner || !f.at.After(l.Open.At) || f.passed.After(l.Open.At) {
		return err
	}
	return o.finishActivity(ctx, f.key, *l.Open, deliver(Notice{*l.Open}))
}

// openActivity records the look and pins the notice it goes on with, without a write when it owes nothing.
func (o Outbox) openActivity(ctx context.Context, f Failure, owner string, rows bool, confirm func() (bool, error), takeover func() (Takeover, error)) (activityLedger, bool, error) {
	var l activityLedger
	found, err := o.settings.Setting(ctx, f.key, &l)
	if err != nil {
		return l, false, err
	}
	l.upgrade(f)
	if found && !l.observe(f, owner, rows) {
		return l, false, nil
	}
	if l.Unsure && confirm != nil {
		if fails, err := confirm(); err != nil || !fails {
			return l, false, err
		}
	}
	var old Takeover
	if !found && takeover != nil {
		if old, err = takeover(); err != nil {
			return l, false, err
		}
	}
	due := false
	l, err = o.updateActivity(ctx, f.key, func(l *activityLedger) {
		l.upgrade(f)
		if !found {
			old.apply(l, &f)
		}
		l.Unsure = false
		due = l.observe(f, owner, rows)
	})
	return l, due, err
}

func (o Outbox) finishActivity(ctx context.Context, key string, n openNotice, sent error) error {
	if sent != nil && !errors.Is(sent, ErrNotSent) {
		return sent
	}
	_, err := o.updateActivity(ctx, key, func(l *activityLedger) {
		mine := l.Open != nil && l.Open.At.Equal(n.At)
		if sent != nil {
			if mine {
				l.Open.Owner = ""
			}
			return
		}
		if mine {
			l.Open.Handed = true
		}
		l.mark(&l.Told, n.Checks, n.At)
	})
	return err
}

// PassActivity records that every check of the commit was seen passing at at. first: also when no failure of it is known
// yet, because another task may still hold one it saw before. unsure: no look saw it.
func (o Outbox) PassActivity(ctx context.Context, key string, at time.Time, first, unsure bool) error {
	var l activityLedger
	if found, err := o.settings.Setting(ctx, key, &l); err != nil || !found && !first || !at.After(l.Passed) {
		return err
	}
	_, err := o.updateActivity(ctx, key, func(l *activityLedger) {
		if at.After(l.Passed) {
			l.Passed, l.Unsure = at, unsure
		}
	})
	return err
}

// ActivityStands reports whether the notice of at about checks may still go out. known is false for a commit with no
// ledger, whose messages an earlier version sent.
func (o Outbox) ActivityStands(ctx context.Context, key string, at time.Time, checks []string) (stands, known bool, err error) {
	var l activityLedger
	known, err = o.settings.Setting(ctx, key, &l)
	return known && l.stands(at, checks), known, err
}

// HandedActivity is the handed over notice that covers checks, which can absorb a late mirror: its task and its row.
func (o Outbox) HandedActivity(ctx context.Context, key string, checks []string) (owner, row string) {
	var l activityLedger
	if _, err := o.settings.Setting(ctx, key, &l); err != nil || !l.current() || !l.Open.Handed || !l.covers(l.Told, checks) {
		return "", ""
	}
	return l.Open.Owner, l.Open.Row
}

func (o Outbox) updateActivity(ctx context.Context, key string, change func(*activityLedger)) (l activityLedger, err error) {
	raw, err := o.settings.UpdateSetting(ctx, key, func(raw json.RawMessage) (json.RawMessage, error) {
		var cur activityLedger
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &cur); err != nil {
				return nil, err
			}
		}
		change(&cur)
		return json.Marshal(cur)
	})
	if err != nil {
		return l, err
	}
	return l, json.Unmarshal(raw, &l)
}
