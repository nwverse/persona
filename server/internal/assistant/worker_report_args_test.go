package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestWorkerReportDeadLetterArguments(t *testing.T) {
	// Reduced from anonymized dead-letter payloads; queue IDs and unrelated report data are omitted.
	const handoffShell = `,"handoff_receipt":{"todo_id":"","id":"","head":"","artifact_ref":"","check":""}`
	const watchShell = `,"watch":{"condition":{"machine":"","command":"","interval_s":300,"timeout_s":30,"trigger":"changed","exit_code":0,"match_any":[]},"target":"","wake":"","until":"0001-01-01T00:00:00Z"}`
	const watchEmptyUntil = `,"watch":{"condition":{"interval_s":60,"timeout_s":30,"trigger":"exit_code"},"until":""}`
	const waitShell = `,"wait_state":{"waiting_on":"external","wait_target":{"kind":"time","ref":"","summary":""},"reason":"","until":"2030-01-01T00:00:00Z"}`
	const waitEmptyUntil = `,"wait_state":{"waiting_on":"dependency","wait_target":{"kind":"todo"},"reason":"","until":""}`
	const realWait = `,"wait_state":{"waiting_on":"dependency","wait_target":{"kind":"todo","ref":"todo_example"},"reason":"Waiting for the dependency","until":""}`
	const finding = `,"findings":[{"id":"finding-1","summary":"A missing log","next":"Check the next run","source":"Example run"}]`
	const emptyFindings = `,"findings":[]`
	const working = `"kind":"progress","phase":"working"`
	const done = `"kind":"done","phase":"done"`
	const blocked = `"kind":"blocked","phase":"waiting"`
	for _, tc := range []struct {
		name, fields, wantErr string
		wantWait, wantFinding bool
	}{
		{"blocked with empty handoff and findings", blocked + strings.Replace(realWait, `"until":""`, `"until":"0001-01-01T00:00:00Z"`, 1) + handoffShell + emptyFindings + watchShell, "", true, false},
		{"blocked with empty handoff and real finding", blocked + strings.Replace(realWait, `"until":""`, `"until":"0001-01-01T00:00:00Z"`, 1) + handoffShell + finding + watchShell, "", true, true},
		{"done with placeholder deadlines", done + waitShell + handoffShell + emptyFindings + strings.Replace(watchShell, "0001-01-01T00:00:00Z", "2030-01-01T00:00:00Z", 1), "", false, false},
		{"done with empty timestamps", done + waitEmptyUntil + watchEmptyUntil + handoffShell + emptyFindings + `,"quiet_until":""`, "", false, false},
		{"real wait with optional empty timestamp", blocked + realWait, "", true, false},
		{"progress with only empty findings", working + emptyFindings, "", false, false},
		{"question with empty findings and handoff", `"kind":"question","urgent":false` + emptyFindings + handoffShell, "", false, false},
		{"done with only a watch shell", done + watchShell, "", false, false},
		{"progress with fallback watch defaults", working + waitShell + strings.Replace(watchEmptyUntil, `"timeout_s":30`, `"timeout_s":5`, 1), "", false, false},
		{"progress with meaningful wait", working + strings.Replace(realWait, `"until":""`, `"until":null`, 1), "wait_state requires phase waiting", false, false},
		{"explicit waiting with incomplete wait", blocked + waitShell, "wait_target.ref and wait_state.reason are required", false, false},
		{"wait shell with invalid timestamp", done + strings.Replace(waitShell, "2030-01-01T00:00:00Z", "not-a-time", 1), "invalid JSON", false, false},
		{"wait shell with unknown actor", done + strings.Replace(waitShell, `"external"`, `"unknown"`, 1), "wait_state.waiting_on", false, false},
		{"real watch on done", done + `,"watch":{"condition":{"machine":"box","command":"git status","trigger":"changed"},"target":"Repository","wake":"Changes detected","until":"90m"}`, "watch is allowed only on a blocked report", false, false},
		{"watch shell with invalid timestamp", done + strings.Replace(watchShell, "0001-01-01T00:00:00Z", "not-a-time", 1), "watch is allowed only on a blocked report", false, false},
		{"nondefault watch option", done + strings.Replace(watchShell, `"exit_code":0`, `"exit_code":1`, 1), "watch is allowed only on a blocked report", false, false},
		{"progress with actual finding", working + handoffShell + finding, "investigation findings are for", false, false},
		{"partial handoff", `"kind":"blocked","handoff_receipt":{"id":"example"}`, "a handoff receipt requires the originating to-do and handoff ID", false, false},
		{"invalid criterion", working + `,"criteria":[{"number":0,"state":"met","evidence":"Example"}]`, "criteria: number must be", false, false},
		{"invalid report receipt time", working + `,"report_id":"00000000-0000-4000-8000-000000000001","reported_at":""`, "invalid report receipt identity", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, task, worker, now := runtimeWaitFixture(t)
			if tc.wantFinding {
				if _, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
					v.Investigation = &investigationFindings{Required: true}
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			raw := json.RawMessage(`{"text":"Example report"` + "," + tc.fields + "}")
			_, err := s.reportToSupervisor(t.Context(), worker.MachineID, worker.SessionID, raw, now)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("report error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := todoNow(s, task.ID)
			if (got.WaitState != nil) != tc.wantWait {
				t.Fatalf("wait = %+v, want present: %t", got.WaitState, tc.wantWait)
			}
			if tc.wantFinding && (got.Supervision.Investigation == nil || len(got.Supervision.Investigation.Items) != 1) {
				t.Fatalf("finding not recorded: %+v", got.Supervision.Investigation)
			}
		})
	}
}

func TestWorkerReportExplicitEmptyFindings(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		wantReport   bool
	}{
		{"omitted", "", false},
		{"null", `,"findings":null`, false},
		{"declared", `,"findings":[],"handoff_receipt":{}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, task, worker, now := runtimeWaitFixture(t)
			if _, _, err := s.updateSupervision(t.Context(), task.ID, func(v *Supervision) bool {
				v.Investigation = &investigationFindings{Required: true}
				return true
			}); err != nil {
				t.Fatal(err)
			}
			raw := json.RawMessage(`{"kind":"done","phase":"done","text":"No issues found"` + tc.fields + `}`)
			_, err := s.reportToSupervisor(t.Context(), worker.MachineID, worker.SessionID, raw, now)
			if !tc.wantReport {
				if err == nil || !strings.Contains(err.Error(), "with findings") {
					t.Fatalf("report error = %v, want findings requirement", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := todoNow(s, task.ID)
			if got.Phase != assistantwire.TaskPhaseDone || got.Supervision.Investigation.Version == 0 || len(got.Supervision.Investigation.Items) != 0 {
				t.Fatalf("clean report was not recorded: %+v", got.Supervision.Investigation)
			}
		})
	}
}

func TestWorkerReportQuietWindowWithPlaceholder(t *testing.T) {
	s, _, task, worker, now := runtimeWaitFixture(t)
	send := func(fields string) {
		t.Helper()
		raw := json.RawMessage(`{"kind":"progress","text":"Build running","quiet_until":` + fields + `}`)
		if _, err := s.reportToSupervisor(t.Context(), worker.MachineID, worker.SessionID, raw, now); err != nil {
			t.Fatal(err)
		}
	}
	until := now.Add(time.Hour).UTC().Truncate(time.Second)
	send(`"` + until.Format(time.RFC3339) + `"`)
	send(`"","wait_state":{"waiting_on":"external","wait_target":{"kind":"time"},"reason":"","until":""}`)
	if got := todoNow(s, task.ID).Supervision.QuietUntil; got == nil || !got.Equal(until) {
		t.Fatalf("placeholder cleared the active window: %v", got)
	}
	send(`""`)
	if got := todoNow(s, task.ID).Supervision.QuietUntil; got != nil {
		t.Fatalf("explicit clear left the active window: %v", got)
	}
}
