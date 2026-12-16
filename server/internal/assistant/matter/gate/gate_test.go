package gate_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/matter/gate"
	"github.com/nwverse/persona/server/internal/db"
)

type fixture struct {
	state     string
	decisions []db.TodoDecisionRow
	err       error
}

func (f fixture) MatterContract(context.Context, string) (string, bool, error) {
	return f.state, false, f.err
}
func (f fixture) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return f.decisions, f.err
}

func TestMatterRecovery(t *testing.T) {
	ctx := t.Context()
	for _, raw := range []string{"ok", "violation", "escalated", ""} {
		h := fixture{state: raw}
		if err := gate.Accept(ctx, h, "root", true); err != nil {
			t.Fatal(err)
		}
		err := gate.Accept(ctx, h, "root", false)
		var body struct {
			Status       int
			Code         string
			Recover      bool `json:"can_self_recover"`
			Card         bool `json:"needs_owner_card"`
			Alternatives []string
		}
		if err == nil || json.Unmarshal([]byte(err.Error()), &body) != nil || body.Status != 422 || body.Code != "continuation_required" || !body.Recover || body.Card {
			t.Fatal(err)
		}
		paths := strings.Join(body.Alternatives, " ")
		for _, option := range []string{"follow_up_todo_id", "deferred_scope", "parked", "until", "needs_user"} {
			if !strings.Contains(paths, option) {
				t.Fatal(paths)
			}
		}
		for _, invalid := range []string{"covered_by", "matter_disposition", "next_step"} {
			if strings.Contains(paths, invalid) {
				t.Fatal(paths)
			}
		}
	}
	outage := errors.New("offline")
	if !errors.Is(gate.Accept(ctx, fixture{err: outage}, "root", true), outage) {
		t.Fatal("lost database error")
	}
	if !gate.Linked("step", "root", "root", nil) || !gate.Linked("step", "root", "step", nil) || !gate.Linked("step", "root", "other", []string{"step"}) || gate.Linked("step", "", "", nil) || gate.Linked("step", "root", "other", nil) {
		t.Fatal("invalid linkage")
	}
}

func TestMatterRoot(t *testing.T) {
	graph := map[string]string{"first": "root", "second": "root", "nested": "second", "root": "", "cycle": "cycle", "dangling": "missing"}
	for _, id := range []string{"first", "second", "nested", "root", "cycle", "dangling"} {
		root, ok := gate.Root(id, func(id string) (string, bool) { p, ok := graph[id]; return p, ok })
		if id == "cycle" || id == "dangling" {
			if ok {
				t.Fatal(id)
			}
			continue
		}
		if !ok || root != "root" {
			t.Fatal(id, root)
		}
	}
}

func TestMatterDateScope(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := now.Add(60 * 24 * time.Hour)
	d := db.TodoDecisionRow{TodoID: "root", ID: "date", Source: db.DecisionManual, Choice: until.Format(time.RFC3339)}
	park := func(row db.TodoDecisionRow, kind string, at time.Time) error {
		_, err := gate.Park(t.Context(), fixture{decisions: []db.TodoDecisionRow{row}}, "root", kind, "date", now, at)
		return err
	}
	if park(d, "date", until) != nil || park(d, "external_event", now.Add(14*24*time.Hour)) != nil {
		t.Fatal("valid wait rejected")
	}
	if park(d, "external_event", until) == nil || park(d, "date", until.Add(time.Second)) == nil || park(d, "date", time.Time{}) == nil {
		t.Fatal("unbound wait")
	}
	for _, edit := range []func(*db.TodoDecisionRow){
		func(d *db.TodoDecisionRow) { d.ID = "other" }, func(d *db.TodoDecisionRow) { d.Source = db.DecisionAgent }, func(d *db.TodoDecisionRow) { d.TodoID = "other" }, func(d *db.TodoDecisionRow) { d.SupersededBy = "later" },
	} {
		bad := d
		edit(&bad)
		if park(bad, "date", until) == nil {
			t.Fatal(bad)
		}
	}
}
