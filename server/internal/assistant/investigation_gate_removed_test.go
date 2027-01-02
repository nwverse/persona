//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
)

// TestRetiredInvestigationFieldsDoNotBlockLifecycle seeds the physical retired columns with
// old investigation data and proves suspend (park), close, cancel and delete still succeed.
// Report submission and acceptance with legacy payload keys are covered by
// TestReadonlyClaudeReportChannelAndFollowUpStartFailureProjection in the integration suite
// and TestWorkerReportAcceptsOrdinaryAndRetiredFields in assistantwire.
func TestRetiredInvestigationFieldsDoNotBlockLifecycle(t *testing.T) {
	const legacyFindings = `{"version":1,"items":[{"id":"f1","summary":"Legacy finding","next":"Follow up","source":"old report","disposition":{"drop":"dec_legacy"}}]}`

	for _, tc := range []struct {
		name string
		run  func(t *testing.T, s *Service, database *db.DB, id string)
	}{
		{"suspend_park", func(t *testing.T, s *Service, database *db.DB, id string) {
			parkFor(t, s, id, "Waiting for an external event", todobook.ParkExternalEvent, "2h")
			if got := readRetiredFindings(t, database, id); !strings.Contains(got, "Legacy finding") {
				t.Fatalf("park changed the retired column: %s", got)
			}
		}},
		{"close", func(t *testing.T, s *Service, database *db.DB, id string) {
			if _, err := s.editTodo(t.Context(), id, todoDoneEdit(true)); err != nil {
				t.Fatalf("close with retired fields failed: %v", err)
			}
			if todoNow(s, id).DoneAt == nil {
				t.Fatal("todo did not close")
			}
			if got := readRetiredFindings(t, database, id); !strings.Contains(got, "Legacy finding") {
				t.Fatalf("close changed the retired column: %s", got)
			}
		}},
		{"cancel", func(t *testing.T, s *Service, _ *db.DB, id string) {
			if _, err := s.cancelTodo(t.Context(), id, "No longer needed", nil); err != nil {
				t.Fatalf("cancel with retired fields failed: %v", err)
			}
			if todoNow(s, id).DoneAt == nil {
				t.Fatal("cancel did not end the todo")
			}
		}},
		{"delete", func(t *testing.T, s *Service, _ *db.DB, id string) {
			if err := s.deleteTodo(t.Context(), id); err != nil {
				t.Fatalf("delete with retired fields failed: %v", err)
			}
			if _, ok := s.book().Now(id); ok {
				t.Fatal("todo still present after delete")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := todoTestDB(t)
			s, _, todo := newSupervisedServiceOn(t, database)
			seedRetiredColumns(t, s, database, todo.ID, legacyFindings)
			tc.run(t, s, database, todo.ID)
		})
	}
}

func seedRetiredColumns(t *testing.T, s *Service, database *db.DB, id, legacyFindings string) {
	t.Helper()
	ctx := t.Context()
	if err := database.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`UPDATE todo_supervision SET investigation_findings = $1::jsonb WHERE todo_id = $2`,
			legacyFindings, id); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed investigation_findings: %v", err)
	}
	if ok, err := s.insertDecision(ctx, database, db.TodoDecisionRow{
		ID: "dec_legacy", TodoID: id, Question: "Drop this item?", Choice: "Drop",
		Source: db.DecisionManual, CreatedAt: time.Now().UTC(),
	}); err != nil || !ok {
		t.Fatalf("insert legacy decision: ok=%v err=%v", ok, err)
	}
	if err := database.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE todo_decisions SET drops_findings = $1 WHERE id = $2`,
			[]string{"f1"}, "dec_legacy")
		return err
	}); err != nil {
		t.Fatalf("seed drops_findings: %v", err)
	}
}

func readRetiredFindings(t *testing.T, database *db.DB, id string) string {
	t.Helper()
	var raw string
	if err := database.QueryRow(t.Context(),
		`SELECT investigation_findings::text FROM todo_supervision WHERE todo_id = $1`, id).Scan(&raw); err != nil {
		t.Fatalf("read investigation_findings: %v", err)
	}
	return raw
}
