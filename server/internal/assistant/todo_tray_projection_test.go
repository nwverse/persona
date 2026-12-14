package assistant

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTrayTodoOfMatchesTheListJSONRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	row := listedTodo{
		Todo: Todo{
			ID:           "todo-full",
			Title:        "Fix the full list",
			Notes:        "notes the tray does not read",
			DoneAt:       &at,
			CreatedAt:    at.Add(-time.Hour),
			UpdatedAt:    at.Add(-time.Minute),
			Origin:       "main-chat",
			PlanID:       "plan-1",
			StartError:   "start failed",
			DoneBy:       "review",
			DoneReason:   "accepted",
			ReopenedAt:   &at,
			CancelledAt:  &at,
			SeenAt:       &at,
			RestoredAt:   &at,
			SomedayUntil: &at,
			DueAt:        &at,
			DueDate:      "2026-12-15",
			Kind:         "concern",
			Audience:     "autonomous",
			Quiet:        true,
			PartOf:       "todo-parent",
			After:        []string{"todo-before"},
			Agents: []TodoAgent{{
				MachineID: "machine-1", SessionID: "session-1", ReleasedAt: &at, DismissedAt: &at, StartError: "agent error",
			}},
			Supervision: &Supervision{
				Supervisor: "leader-chat",
				State:      "parked",
				UpdatedAt:  at,
				Parked: &Parked{Evidence: &ParkEvidence{
					Kind: "external_event", InteractionID: "interaction-1",
				}},
				Reviews:  []TaskReview{{At: at, Verdict: "parked", Note: "a note the tray does not read"}},
				Progress: &TaskProgress{At: at},
			},
			Delivery:     &TodoDelivery{State: "pr", Unblock: "user", At: at},
			Check:        &TodoCheck{Verdict: "done"},
			PRURL:        "https://example.com/pull/1",
			PRStatus:     &TodoPRStatus{URL: "https://example.com/pull/1", State: "open", Draft: true, CheckedAt: at},
			OtherPRs:     []TodoPRStatus{{URL: "https://example.com/pull/2", State: "merged", CheckedAt: at}},
			Responsible:  &TodoResponsible{Kind: "person", Name: "owner"},
			Brief:        &TaskBrief{briefRecord: briefRecord{Goal: "ship the fix"}},
			ResultReport: &taskResultReport{State: "waiting"},
		},
		ItemType:             "task",
		PrerequisiteBlockers: []string{"todo-blocked"},
		Ask: &todoAsk{
			TodoDecisionAsk: assistantwire.TodoDecisionAsk{Verdict: "choose", AskedAt: at, Outcome: "decide"},
			Questions:       []proto.Question{{}},
		},
		DecisionReview: &decisionReview{ReviewAt: at, DismissalID: "dismiss-1"},
		DecisionLater:  &assistantwire.TodoDecisionLater{RoundAt: at, LaterUntil: at.Add(time.Hour)},
		Wait:           &assistantwire.TodoWait{},
		PrimaryWait:    &assistantwire.TodoPrimaryWait{},
		ActiveBlockers: []assistantwire.TodoActiveBlocker{{}},
		RepoGate:       &assistantwire.RepoGate{},
		ChildSummary:   &assistantwire.TodoChildSummary{Working: 2},
		View:           &assistantwire.TodoSummary{},
	}
	list := []listedTodo{row, {}}
	for i := range list {
		raw, err := json.Marshal(list[i])
		if err != nil {
			t.Fatal(err)
		}
		var want assistantwire.TrayTodo
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(err)
		}
		got := trayTodoOf(&list[i])
		// Normalize both through JSON so time location/monotonic-clock internals do not dominate the comparison.
		gotRaw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var normalized assistantwire.TrayTodo
		if err := json.Unmarshal(gotRaw, &normalized); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(normalized, want) {
			wantJSON, _ := json.Marshal(want)
			t.Fatalf("row %d: projection differs from the list JSON round trip\nwant %s\ngot  %s", i, wantJSON, gotRaw)
		}
		if i == 0 {
			assertTrayFieldsPopulated(t, got)
		}
	}
}

// assertTrayFieldsPopulated fails when TrayTodo gains a top-level field that the fixture above does not exercise.
func assertTrayFieldsPopulated(t *testing.T, row assistantwire.TrayTodo) {
	t.Helper()
	v := reflect.ValueOf(row)
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).IsZero() {
			t.Errorf("TrayTodo.%s is zero in the full fixture; populate it so the equivalence test covers its projection", v.Type().Field(i).Name)
		}
	}
}

func BenchmarkTrayTodoRows(b *testing.B) {
	list := benchmarkListedTodos(4251)
	b.ReportAllocs()
	b.Run("full_list_json_marshal", func(b *testing.B) {
		var out []byte
		for i := 0; i < b.N; i++ {
			out, _ = json.Marshal(list)
		}
		benchmarkJSONSink = out
	})
	b.Run("tray_projection", func(b *testing.B) {
		var out []assistantwire.TrayTodo
		for i := 0; i < b.N; i++ {
			out = trayTodoRows(list)
		}
		benchmarkTraySink = out
	})
	b.Run("tray_projection_json_marshal", func(b *testing.B) {
		rows := trayTodoRows(list)
		var out []byte
		for i := 0; i < b.N; i++ {
			out, _ = json.Marshal(rows)
		}
		benchmarkJSONSink = out
	})
}

var (
	benchmarkJSONSink []byte
	benchmarkTraySink []assistantwire.TrayTodo
)

func benchmarkListedTodos(n int) []listedTodo {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	notes := strings.Repeat("n", 1100)
	reviewNote := strings.Repeat("r", 300)
	list := make([]listedTodo, n)
	for i := range list {
		done := i%100 != 0
		row := listedTodo{Todo: Todo{
			ID:        fmt.Sprintf("todo_%05d", i),
			Title:     fmt.Sprintf("Task %d: normalize a pull request https://example.com/pull/%d", i, i),
			Notes:     notes,
			CreatedAt: now.Add(-time.Duration(i) * time.Minute),
			UpdatedAt: now.Add(-time.Duration(i) * time.Second),
			Origin:    "main-chat",
			Agents:    []TodoAgent{{MachineID: "machine-1", SessionID: fmt.Sprintf("session-%d", i)}},
			Supervision: &Supervision{
				Supervisor: "leader-chat",
				State:      "accepted",
				UpdatedAt:  now,
				Reviews: []TaskReview{
					{At: now, Verdict: "accepted", Note: reviewNote},
					{At: now.Add(-time.Hour), Verdict: "rework", Reason: reviewNote},
				},
			},
		}}
		if done {
			row.DoneAt = &now
			row.SeenAt = &now
		}
		if i%3 == 0 {
			row.PlanID = fmt.Sprintf("plan-%d", i%500)
		}
		if i%10 == 0 {
			row.PRURL = fmt.Sprintf("https://example.com/pull/%d", i)
		}
		list[i] = row
	}
	return list
}
