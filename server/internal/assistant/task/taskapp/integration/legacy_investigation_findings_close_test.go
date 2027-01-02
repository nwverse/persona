package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// legacyFindingsStore adds Done handling to dispositionTestStore so todo_complete
// and PATCH /api/v1/todos/{id} persist closure without Postgres.
type legacyFindingsStore struct {
	*dispositionTestStore
}

func (s *legacyFindingsStore) AutoSeeTodo(_ context.Context, id string, _ time.Time, _ *time.Time, at time.Time) (*db.TodoRow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.todos[id]
	if !ok {
		return nil, false, nil
	}
	cur.SeenAt = &at
	s.todos[id] = cur
	cp := cur
	return &cp, true, nil
}

func (s *legacyFindingsStore) EditTodo(ctx context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	row, err := s.dispositionTestStore.EditTodo(ctx, id, e, updatedAt)
	if err != nil {
		return nil, err
	}
	if e.Done != nil {
		s.mu.Lock()
		cur := s.todos[id]
		if *e.Done {
			at := updatedAt
			cur.DoneAt = &at
			cur.DoneBy = ""
		} else {
			cur.DoneAt = nil
			cur.DoneBy = ""
		}
		s.todos[id] = cur
		cp := cur
		s.mu.Unlock()
		return &cp, nil
	}
	return row, nil
}

func (s *legacyFindingsStore) DeleteTodo(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.todos[id]; !ok {
		return db.ErrTodoNotFound
	}
	delete(s.todos, id)
	delete(s.sups, id)
	return nil
}

type legacyFindingsDevices struct {
	*devices.Devices
	hub *readonlyFollowupHub
}

func (d *legacyFindingsDevices) Has(id string) bool         { return id == "box" || id == "server" }
func (d *legacyFindingsDevices) Canonical(id string) string { return id }
func (d *legacyFindingsDevices) Summary(id string) (devices.Summary, bool) {
	if !d.Has(id) {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: id, Name: id, Online: true, Reachable: true}, true
}
func (d *legacyFindingsDevices) List() []devices.Summary {
	return []devices.Summary{
		{ID: "server", Name: "Server", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Online: true, Reachable: true},
	}
}
func (d *legacyFindingsDevices) ConnectedNodeIDs() []string { return []string{"server", "box"} }
func (d *legacyFindingsDevices) Shown(id string) (devices.Shown, bool) {
	return devices.Shown{Listed: d.Has(id)}, d.Has(id)
}
func (d *legacyFindingsDevices) Session(id, sid string) (proto.Session, bool) {
	rows, ok := d.Sessions(id)
	return sessionIn(rows, ok, sid)
}

func (d *legacyFindingsDevices) Sessions(id string) ([]proto.Session, bool) {
	if !d.Has(id) {
		return nil, false
	}
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	return append([]proto.Session(nil), d.hub.sessions[id]...), true
}
func (d *legacyFindingsDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

func newLegacyFindingsFixture(t *testing.T) (*dispositionFixture, *legacyFindingsStore) {
	t.Helper()
	store := &legacyFindingsStore{dispositionTestStore: newDispositionTestStore()}
	fx := newDispositionFixture(t)
	fx.s = newService(assistant.Options{
		Hub:     fx.hub,
		Devices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub},
		Store:   func() assistant.Store { return store },
		Logf:    func(string, ...any) {},
	})
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":   "server",
		"main":         "conv1",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	return fx, store
}
func newServiceWithStore(t *testing.T, fx *dispositionFixture, store *legacyFindingsStore) *assistant.Service {
	t.Helper()
	return newService(assistant.Options{
		Hub:     fx.hub,
		Devices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub},
		Store:   func() assistant.Store { return store },
		Logf:    func(string, ...any) {},
	})
}
