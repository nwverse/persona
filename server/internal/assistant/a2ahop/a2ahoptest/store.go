// Package a2ahoptest provides an in-memory relay store for agent messaging tests.
//
//persona:layer testkit
package a2ahoptest

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/db"
)

var _ a2ahop.Store = (*MemoryStore)(nil)

// MemoryStore keeps the relay rows across service restarts. Install OnReady
// before starting the service to observe or delay the readiness notification.
type MemoryStore struct {
	mu            sync.Mutex
	rows          map[string]db.A2ARow
	submitted     string
	launchQueries int
	OnReady       func(context.Context)
}

func NewMemoryStore(submitted string) *MemoryStore {
	return &MemoryStore{submitted: submitted, rows: make(map[string]db.A2ARow)}
}

// SetCreated simulates an old launch without advancing the row revision.
func (m *MemoryStore) SetCreated(id string, at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row := m.rows[id]
	row.Created = at
	m.rows[id] = row
}

// LaunchQueries returns the number of batch lookups made for target sessions.
func (m *MemoryStore) LaunchQueries() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.launchQueries
}

func (m *MemoryStore) A2ACreate(_ context.Context, r db.A2ARow) (*db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, old := range m.rows {
		if old.Owner == r.Owner && old.Request == r.Request {
			cp := old
			return &cp, nil
		}
	}
	if r.Created.IsZero() {
		r.Created = time.Now().UTC()
	}
	if r.State == m.submitted {
		for _, old := range m.rows {
			if old.TargetMachine == r.TargetMachine && old.TargetSession == r.TargetSession && !relaypriority.A2ATerminal(old.State) {
				r.State = relaypriority.A2AQueued
				break
			}
		}
	}
	r.Revision = 1
	m.rows[r.ID] = r
	cp := r
	return &cp, nil
}

func (m *MemoryStore) A2ARequest(_ context.Context, owner, request string) (*db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.Owner == owner && r.Request == request {
			cp := r
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *MemoryStore) A2AGet(_ context.Context, id string) (*db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok {
		return nil, nil
	}
	cp := r
	return &cp, nil
}

func (m *MemoryStore) A2AList(_ context.Context, owner, machine, session, contextID, state, _ string, participant bool, _ *time.Time, limit int) ([]db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.A2ARow
	for _, r := range m.rows {
		ownerMatch := r.Owner == owner && (participant || machine == "" || (r.TargetMachine == machine && r.TargetSession == session))
		targetMatch := participant && r.TargetMachine == machine && r.TargetSession == session
		if !ownerMatch && !targetMatch {
			continue
		}
		if contextID != "" && r.Context != contextID {
			continue
		}
		if state != "" && r.State != state && !(state == m.submitted && r.State == relaypriority.A2AQueued) {
			continue
		}
		out = append(out, r)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *MemoryStore) A2ACount(ctx context.Context, owner, machine, session, contextID, state string, after *time.Time) (int, error) {
	rows, err := m.A2AList(ctx, owner, machine, session, contextID, state, "", false, after, 0)
	return len(rows), err
}

func (m *MemoryStore) A2AUpdate(_ context.Context, r *db.A2ARow, _ time.Time, _ *time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old, ok := m.rows[r.ID]
	if !ok || old.Revision != r.Revision {
		return false, nil
	}
	r.Revision++
	m.rows[r.ID] = *r
	return true, nil
}

func (m *MemoryStore) A2AClaim(_ context.Context, limit int) ([]db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.A2ARow
	for _, r := range m.rows {
		if !relaypriority.A2ATerminal(r.State) && r.State != relaypriority.A2AQueued {
			out = append(out, r)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *MemoryStore) A2AReady(ctx context.Context, _, _ string) error {
	if m.OnReady != nil {
		m.OnReady(ctx)
	}
	return nil
}

func (m *MemoryStore) A2ADispatches(_ context.Context, owner, machine, session string, since time.Time) ([]db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.A2ARow
	for _, r := range m.rows {
		var body a2ahop.Body
		if json.Unmarshal(r.Body, &body) != nil || body.Launch == nil {
			continue
		}
		isTarget := r.TargetMachine == machine && r.TargetSession == session
		if r.Owner != owner && !isTarget {
			continue
		}
		if isTarget || !r.Created.Before(since) || !relaypriority.A2ATerminal(r.State) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *MemoryStore) A2ALaunchesForTargets(_ context.Context, machine string, sessions []string) ([]db.A2ARow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.launchQueries++
	want := make(map[string]bool, len(sessions))
	for _, sid := range sessions {
		want[sid] = true
	}
	var out []db.A2ARow
	for _, r := range m.rows {
		if r.TargetMachine != machine || !want[r.TargetSession] || r.SourceSession == "" {
			continue
		}
		var body a2ahop.Body
		if json.Unmarshal(r.Body, &body) != nil || body.Launch == nil {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}
