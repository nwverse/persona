package taskapp

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

func independentOwnerSource(source string) bool {
	return source == db.DecisionManual || source == db.DecisionCard || source == db.DecisionThread
}

func independentUnscopedExecution(row db.TodoDecisionRow) bool {
	if row.ExecutionMode != "" {
		return false
	}
	if row.ExecutionSource != "" {
		return false
	}
	if row.ExecutionRole != "" {
		return false
	}
	if row.ExecutionLauncher != "" {
		return false
	}
	if row.ExecutionHost != "" {
		return false
	}
	if row.ExecutionAgent != "" {
		return false
	}
	return row.ExecutionWorkspace == ""
}

func independentOwnerReadonlyApprovalEligible(row db.TodoDecisionRow, readonlyAt time.Time) bool {
	if readonlyAt.IsZero() || !row.GrantsExecute || row.SupersededBy != "" {
		return false
	}
	if !row.CreatedAt.UTC().After(readonlyAt) {
		return false
	}
	return independentOwnerSource(row.Source) && independentUnscopedExecution(row)
}

// Only a live explicit unscoped owner execute grant recorded after the read-only dispatch authorizes writable work.
// Non-owner sources (agent, outcome, unknown) and any execution target or provenance field stay fail-closed; the
// provenance fields that record where an owner answer was shown remain allowed.
func TestRapidOwnerReadonlyApprovalGate(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := time.Unix(1_700_000_000, 0).UTC()
		readonlyAt := base
		if rapid.Bool().Draw(t, "zero_readonly_at") {
			readonlyAt = time.Time{}
		}
		n := rapid.IntRange(0, 4).Draw(t, "rows")
		rows := make([]db.TodoDecisionRow, n)
		for i := range rows {
			created := base.Add(time.Duration(rapid.SampledFrom([]int{-120, -1, 0, 1, 120}).Draw(t, "offset")) * time.Second)
			rows[i] = db.TodoDecisionRow{
				ID:                 rapid.SampledFrom([]string{"dec_a", "dec_b"}).Draw(t, "id"),
				Source:             rapid.SampledFrom([]string{"", db.DecisionManual, db.DecisionCard, db.DecisionThread, db.DecisionAgent, db.DecisionOutcome, "unknown"}).Draw(t, "source"),
				Choice:             rapid.SampledFrom([]string{"Approve", "Keep reading"}).Draw(t, "choice"),
				GrantsExecute:      rapid.Bool().Draw(t, "grants"),
				ExecutionMode:      rapid.SampledFrom([]string{"", "", "default", "bypassPermissions"}).Draw(t, "mode"),
				ExecutionSource:    rapid.SampledFrom([]string{"", "", "verified", "card"}).Draw(t, "exec_source"),
				ExecutionRole:      rapid.SampledFrom([]string{"", "", "review", "dev"}).Draw(t, "role"),
				ExecutionLauncher:  rapid.SampledFrom([]string{"", "", "claude", "codex"}).Draw(t, "launcher"),
				ExecutionHost:      rapid.SampledFrom([]string{"", "", "herdr"}).Draw(t, "host"),
				ExecutionAgent:     rapid.SampledFrom([]string{"", "", "claude"}).Draw(t, "agent"),
				ExecutionWorkspace: rapid.SampledFrom([]string{"", "", "/code/app", "relative"}).Draw(t, "workspace"),
				SourceMachine:      rapid.SampledFrom([]string{"", "box", "mac"}).Draw(t, "source_machine"),
				SourceSession:      rapid.SampledFrom([]string{"", "s1"}).Draw(t, "source_session"),
				SourceMessage:      rapid.SampledFrom([]string{"", "m1"}).Draw(t, "source_message"),
				SupersededBy:       rapid.SampledFrom([]string{"", "", "dec_next"}).Draw(t, "superseded"),
				CreatedAt:          created,
			}
		}

		var wantTime time.Time
		wantOK := false
		for _, row := range rows {
			if independentOwnerReadonlyApprovalEligible(row, readonlyAt) {
				wantTime, wantOK = row.CreatedAt, true
				break
			}
		}
		got, ok := OwnerReadonlyApproval(rows, readonlyAt)
		if ok != wantOK || ok && !got.Equal(wantTime) {
			t.Fatalf("OwnerReadonlyApproval(rows=%+v, readonlyAt=%v) = (%v, %v), want (%v, %v)",
				rows, readonlyAt, got, ok, wantTime, wantOK)
		}
		for _, row := range rows {
			want := independentOwnerReadonlyApprovalEligible(row, readonlyAt)
			singletonTime, singletonOK := OwnerReadonlyApproval([]db.TodoDecisionRow{row}, readonlyAt)
			if singletonOK != want || singletonOK && !singletonTime.Equal(row.CreatedAt) {
				t.Fatalf("OwnerReadonlyApproval(singleton=%+v, readonlyAt=%v) = (%v, %v), want (%v, %v)",
					row, readonlyAt, singletonTime, singletonOK, row.CreatedAt, want)
			}
			if singletonOK && (!independentOwnerSource(row.Source) || !independentUnscopedExecution(row) || row.SupersededBy != "" || !row.CreatedAt.UTC().After(readonlyAt)) {
				t.Fatalf("accepted row violates owner unscoped grant invariant: %+v", row)
			}
			if ok && got.Equal(row.CreatedAt) && !want {
				// Another row may share the timestamp; only require that the first matching row is eligible.
				found := false
				for _, candidate := range rows {
					if independentOwnerReadonlyApprovalEligible(candidate, readonlyAt) && candidate.CreatedAt.Equal(got) {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("accepted timestamp %v without any eligible row in %+v", got, rows)
				}
			}
		}
	})
}
