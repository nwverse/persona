// Loaded by go test -overlay only. The unexported node decoder stays in its own package.
package nodescreen

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/attentiondecay"
	"github.com/nwverse/persona/server/internal/assistant/attentiondecaypolicy"
	"github.com/nwverse/persona/server/internal/assistant/todo/duegroups"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

type dueRequest struct {
	Now   time.Time
	Zone  string
	Items []struct {
		ID           string
		DueAt        *time.Time `json:"due_at"`
		DueDate      string     `json:"due_date"`
		SomedayUntil *time.Time `json:"someday_until"`
		DoneAt       *time.Time `json:"done_at"`
		Open         *bool
	}
}

func (r dueRequest) groups(t *testing.T) (*w.TodoBoardDue, w.TodoBoardDue) {
	loc := time.FixedZone("Local", 0)
	if r.Zone != "Local" {
		var err error
		loc, err = time.LoadLocation(r.Zone)
		if err != nil {
			t.Fatal(err)
		}
	}
	var facts []projection.Facts
	var personal []modapi.PersonalTodo
	for _, row := range r.Items {
		facts = append(facts, projection.Facts{ID: row.ID, Loc: loc, DueAt: row.DueAt, DueDate: row.DueDate})
		done := row.DoneAt
		if row.Open != nil && !*row.Open {
			done = &r.Now
		}
		personal = append(personal, modapi.PersonalTodo{ID: modapi.PersonalTodoID(row.ID), DueDate: row.DueDate,
			DueAt: modapi.PersonalTodoTimeOf(row.DueAt), DoneAt: modapi.PersonalTodoTimeOf(done),
			SomedayUntil: modapi.PersonalTodoTimeOf(row.SomedayUntil)})
	}
	open := func(i int) bool { return personal[i].DoneAt.IsZero() }
	return duegroups.Board(facts, open, r.Now, loc), modapi.PersonalTodoDueGroups(personal, r.Now, loc)
}

type memoryFacts struct {
	facts []w.AttentionDecayEvent
	reads int
}

func (s *memoryFacts) Append(_ context.Context, event w.AttentionDecayEvent) error {
	s.facts = append(s.facts, event)
	return nil
}

func (s *memoryFacts) Events(_ context.Context, since, until time.Time) ([]w.AttentionDecayEvent, error) {
	s.reads++
	return slices.DeleteFunc(slices.Clone(s.facts), func(e w.AttentionDecayEvent) bool {
		return e.At.Before(since) || e.At.After(until)
	}), nil
}

func (s *memoryFacts) DeleteBefore(_ context.Context, before time.Time) (int64, error) {
	n := len(s.facts)
	s.facts = slices.DeleteFunc(s.facts, func(e w.AttentionDecayEvent) bool { return e.At.Before(before) })
	return int64(n - len(s.facts)), nil
}

type replayStats struct {
	Config json.RawMessage
	Now    time.Time
	Events []w.AttentionDecayEvent
}

func (r replayStats) replay(t *testing.T, config string) any {
	if err := os.WriteFile(config, r.Config, 0600); err != nil {
		t.Fatal(err)
	}
	var store memoryFacts
	var clock time.Time
	recorder, err := attentiondecay.Open(config, &store, func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range r.Events {
		clock = e.At
		if err := recorder.Record(t.Context(), e.SourceKey, e.Kind, e.Outcome); err != nil {
			t.Fatal(err)
		}
	}
	clock = r.Now
	writes := len(store.facts)
	stats, err := recorder.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	pruned, err := recorder.Prune(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"stats": stats, "writes": writes, "pruned": pruned, "reads": store.reads}
}

type memoryAudit struct {
	attentiondecaypolicy.AuditStore
	restored      bool
	reads, writes int
}

func (s *memoryAudit) Restored(context.Context, w.AttentionDecaySourceKey, w.NotificationKind) (bool, error) {
	s.reads++
	return s.restored, nil
}

func (s *memoryAudit) Append(context.Context, w.AttentionDecayAudit) error {
	s.writes++
	return nil
}

type replayPolicy struct {
	Config   json.RawMessage
	Notice   w.AttentionDecayNotice
	Stats    []w.AttentionDecayStats
	Restored bool
}

func (r replayPolicy) replay(t *testing.T, config string) any {
	if err := os.WriteFile(config, r.Config, 0600); err != nil {
		t.Fatal(err)
	}
	reads := 0
	stats := attentiondecaypolicy.StatsFunc(func(context.Context) ([]w.AttentionDecayStats, error) {
		reads++
		return r.Stats, nil
	})
	audits := &memoryAudit{restored: r.Restored}
	a, err := attentiondecaypolicy.Open(config, stats, audits, func() time.Time { return time.Unix(1, 0) })
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.Evaluate(t.Context(), r.Notice)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"action": result.Action, "suggestion": result.Suggestion, "reads": reads,
		"restore_reads": audits.reads, "audit_writes": audits.writes}
}

func TestNativeDueDecayScroll(t *testing.T) {
	dir := os.Getenv("PERSONA_REPLAY_DIR")
	raw, err := os.ReadFile(filepath.Join(dir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var batch struct {
		Due    []dueRequest
		Stats  []replayStats
		Policy []replayPolicy
		Hex    []string
	}
	if err := json.Unmarshal(raw, &batch); err != nil {
		t.Fatal(err)
	}
	out := map[string][]any{}
	for _, r := range batch.Due {
		a, b := r.groups(t)
		out["due_board"] = append(out["due_board"], a)
		out["due_personal"] = append(out["due_personal"], b)
	}
	config := filepath.Join(t.TempDir(), "manager.json")
	for _, r := range batch.Stats {
		out["stats"] = append(out["stats"], r.replay(t, config))
	}
	for _, r := range batch.Policy {
		out["policy"] = append(out["policy"], r.replay(t, config))
	}
	for _, text := range batch.Hex {
		b, err := hex.DecodeString(text)
		if err != nil {
			t.Fatal(err)
		}
		r, err := decodeInputRecord(b)
		if err != nil {
			out["decode"] = append(out["decode"], map[string]string{"error": err.(inputRecordError).check})
			continue
		}
		out["decode"] = append(out["decode"], map[string]any{
			"kind": r.kind, "phase": r.phase, "momentum": r.momentum, "dy": float64(r.dy), "dx": float64(r.dx),
			"hex": hex.EncodeToString(record(r.kind, r.phase, r.momentum, r.dy, r.dx)),
		})
	}
	result, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "results.json"), result, 0600); err != nil {
		t.Fatal(err)
	}
}
