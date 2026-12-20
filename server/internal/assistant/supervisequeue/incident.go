package supervisequeue

import (
	"strings"
	"time"
)

// Incident records a single stretch of inactivity and the latest wake receipt.
type Incident struct {
	Repeated             bool      `json:"repeated,omitempty"`
	EscalationKey        string    `json:"escalation_key,omitempty"`
	Key                  string    `json:"key"`
	Cause                string    `json:"cause"`
	Supervisor           string    `json:"supervisor,omitempty"`
	Detail               string    `json:"detail,omitempty"`
	WokeAt               time.Time `json:"woke_at"`
	EscalatedAt          time.Time `json:"escalated_at,omitzero"`
	HandledAt            time.Time `json:"handled_at,omitzero"`
	ReceivedAt           time.Time `json:"received_at,omitzero"`
	QueuedAt             time.Time `json:"queued_at,omitzero"`
	EscalateAfterSeconds int       `json:"escalate_after_seconds,omitempty"` // watch-stall window; 0 = stuckEscalateAfter
}

// OverdueSignal identifies deadline wakes that must stay revalidatable in the outbox.
func OverdueSignal(key string) bool {
	return strings.HasPrefix(strings.TrimPrefix(key, "escalated@"), StuckOverdue+"@")
}

// DeferDeadline keeps the scheduling floor in the durable signal while the
// in-memory hold tracks exponential backoff and turn release.
func (h Hold) DeferDeadline(now, notBefore time.Time, busyTo string) (Hold, time.Time) {
	next := h.Defer(now, time.Time{}, busyTo)
	return next, next.Due(notBefore)
}

// Observation contains only facts collected before entering the ledger.
type Observation struct {
	Task                           string
	Minutes                        int
	Key, Cause, Supervisor, Detail string
	Now, Progress                  time.Time
	EscalateSeconds                int
}

type Action int

const (
	Quiet Action = iota
	Wake
	Escalate
)

// advance updates the ledger in place. Only a future deadline ends an open
// overdue cycle. A changed past timestamp cannot buy a new initial wake.
// Each repeat gets a distinct delivery identity and its own receipt.
func (i *Incident) advance(o Observation, main string, grace time.Duration, budget bool) Action {
	now := o.Now.UTC()
	overdue := o.Cause == StuckOverdue
	same := i.Cause == o.Cause && (i.Key == o.Key || overdue)
	if overdue && o.Supervisor == "" {
		return Quiet
	}
	if same && overdue {
		gap := 2 * time.Hour
		if i.Repeated {
			gap = 6 * time.Hour
		}
		if now.Sub(i.WokeAt) >= gap && budget {
			if !i.EscalatedAt.IsZero() && i.EscalationKey == "" {
				i.EscalationKey = "escalated@" + i.Key
			}
			*i = Incident{Cause: o.Cause, Key: o.Key + "@" + now.Format(time.RFC3339Nano),
				Detail: o.Detail, Supervisor: o.Supervisor, WokeAt: now, Repeated: true,
				EscalatedAt: i.EscalatedAt, EscalationKey: i.EscalationKey}
			return Wake
		}
	}
	if !same {
		if !budget {
			return Quiet
		}
		if overdue {
			o.Key += "@" + now.Format(time.RFC3339Nano)
		}
		*i = Incident{Key: o.Key, Cause: o.Cause, Supervisor: o.Supervisor, Detail: o.Detail,
			WokeAt: now, EscalateAfterSeconds: o.EscalateSeconds}
		return Wake
	}
	if !i.HandledAt.IsZero() || !i.EscalatedAt.IsZero() && !overdue {
		return Quiet
	}
	if o.Progress.After(i.WokeAt) || o.Supervisor != i.Supervisor {
		i.HandledAt = now // its supervisor took it up, or it went to another one
		return Quiet
	}
	if !i.EscalatedAt.IsZero() {
		return Quiet
	}
	if i.EscalateAfterSeconds > 0 {
		grace = time.Duration(i.EscalateAfterSeconds) * time.Second
	}
	if now.Sub(i.WokeAt) < grace || main == "" {
		return Quiet
	}
	if overdue {
		if !budget || main == i.Supervisor {
			return Quiet
		}
		i.Detail = o.Detail
		i.EscalationKey = "escalated@" + i.Key
	}
	i.EscalatedAt = now
	return Escalate
}

func (i Incident) MatchesEscalation(key string) bool {
	if i.EscalationKey != "" {
		return key == i.EscalationKey
	}
	return key == "escalated@"+i.Key
}

// ForgetDeadline invalidates queued wakes even if the new deadline passes
// between sweeps. Other causes have their own resolution conditions.
func (incidents Incidents) ForgetDeadline(id string) bool {
	if i := incidents[id]; i != nil && i.Cause == StuckOverdue {
		delete(incidents, id)
		return true
	}
	return false
}

type Incidents map[string]*Incident

func (m *Incidents) observe(id string, o Observation, main string, grace time.Duration, budget bool) (*Incident, Action, bool) {
	if *m == nil {
		*m = make(Incidents)
	}
	inc := (*m)[id]
	if inc == nil {
		inc = &Incident{}
	}
	before := *inc
	action := inc.advance(o, main, grace, budget)
	if *inc != before {
		(*m)[id] = inc
	}
	return inc, action, *inc != before
}

// Notice is a snapshot so delivery never needs to hold the ledger lock.
type Notice struct {
	Task    string
	Minutes int
	Action  Action
	Incident
}

// Sweep shares one budget across initial wakes, repeats and deadline escalations.
func (m *Incidents) Sweep(cases []Observation, unread map[string]bool, main string, grace time.Duration, budget int) ([]Notice, bool) {
	var notices []Notice
	changed := false
	seen := make(map[string]bool, len(cases))
	for _, o := range cases {
		seen[o.Task] = true
		inc, action, updated := m.observe(o.Task, o, main, grace, budget > 0)
		changed = changed || updated
		if action == Quiet {
			continue // the next pass takes it
		}
		if action == Wake || o.Cause == StuckOverdue {
			budget--
		}
		notices = append(notices, Notice{Task: o.Task, Minutes: o.Minutes, Action: action, Incident: *inc})
	}
	for id := range *m {
		if !seen[id] && !unread[id] {
			delete(*m, id) // moving again, closed, or waiting on purpose: the stretch is over
			changed = true
		}
	}
	return notices, changed
}
