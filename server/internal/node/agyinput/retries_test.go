package agyinput

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func retryHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func writeRetryFile(t *testing.T, dir string, entries ...map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"version": 1, "retries": entries})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RetriesFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadRetriesValidationAndSymlinkSafety(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	writeRetryFile(t, dir,
		map[string]any{
			"base": -1, "inputCount": 1, "textHash": retryHash("Retry me."),
			"startedAt": float64(at.UnixMilli()), "retriedAt": float64(at.Add(time.Second).UnixMilli()),
			"endedAt": float64(at.Add(5 * time.Second).UnixMilli()),
		},
		map[string]any{
			"base": 2, "inputCount": 2, "textHash": retryHash("In flight"),
			"startedAt": float64(at.Add(10 * time.Second).UnixMilli()),
			"retriedAt": float64(at.Add(11 * time.Second).UnixMilli()),
		},
		map[string]any{
			"base": -2, "inputCount": 1, "textHash": retryHash("bad base"),
			"startedAt": float64(at.UnixMilli()), "retriedAt": float64(at.UnixMilli()),
		},
		map[string]any{
			"base": 0, "inputCount": 1, "textHash": "not-a-hash",
			"startedAt": float64(at.UnixMilli()), "retriedAt": float64(at.UnixMilli()),
		},
	)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	if StatRetries(root) == nil {
		t.Fatal("StatRetries returned nil for regular file")
	}
	retries := ReadRetries(root)
	if retries == nil || len(retries.entries) != 2 {
		t.Fatalf("ReadRetries() = %+v, want 2 valid entries", retries)
	}
	if !retries.entries[0].hasEndedAt || retries.entries[1].hasEndedAt {
		t.Fatalf("endedAt presence mismatch: %+v", retries.entries)
	}

	// Symlink must be ignored.
	linkDir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, RetriesFileName), filepath.Join(linkDir, RetriesFileName)); err != nil {
		t.Fatal(err)
	}
	linkRoot, err := os.OpenRoot(linkDir)
	if err != nil {
		t.Fatal(err)
	}
	defer linkRoot.Close()
	if StatRetries(linkRoot) != nil || ReadRetries(linkRoot) != nil {
		t.Fatal("symlink retry file was not ignored")
	}

	// Oversized file (>64 KiB) must be ignored.
	bigDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(bigDir, RetriesFileName), []byte(strings.Repeat(" ", maxRetryBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	bigRoot, err := os.OpenRoot(bigDir)
	if err != nil {
		t.Fatal(err)
	}
	defer bigRoot.Close()
	if ReadRetries(bigRoot) != nil {
		t.Fatal("oversized retry file was not ignored")
	}
}

func TestRetriesHiddenMatchesWithoutRetriedInputsSemantics(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) string { return at.Add(d).Format(time.RFC3339) }
	marker := func(text string, start, retried, ended time.Duration) *Retries {
		return &Retries{entries: []retryEntry{{
			base:       -1,
			inputCount: 1,
			textHash:   retryHash(text),
			startedAt:  float64(at.Add(start).UnixMilli()),
			retriedAt:  float64(at.Add(retried).UnixMilli()),
			endedAt:    float64(at.Add(ended).UnixMilli()),
			hasEndedAt: true,
		}}}
	}

	t.Run("hides retry duplicate and pre-retry transient 401 error", func(t *testing.T) {
		r := marker("Retry me.", 0, 2*time.Second, 5*time.Second)
		steps := []RetryStep{
			ClassifyRetryStep(0, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(0), "", "Retry me.", "", false, false, nil),
			ClassifyRetryStep(1, "ERROR_MESSAGE", "MODEL", "ERROR", ts(time.Second), "401 UNAUTHENTICATED: missing auth credentials", "", "", false, false, nil),
			ClassifyRetryStep(2, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(2*time.Second), "", "Retry me.", "", false, false, nil),
			ClassifyRetryStep(3, "PLANNER_RESPONSE", "MODEL", "DONE", ts(3*time.Second), "", "Recovered.", "", false, false, nil),
		}
		got := r.Hidden(steps)
		if len(got) != 4 || got[0] || !got[1] || !got[2] || got[3] {
			t.Fatalf("Hidden() = %v, want [false true true false]", got)
		}
	})

	t.Run("intervening steered input stops matching", func(t *testing.T) {
		r := marker("Retry me.", 0, 1*time.Second, 5*time.Second)
		steered := &Steered{entries: []steeredEntry{{ordinal: 2, text: "Retry me.", clientMsgID: "steer-1"}}}
		steps := []RetryStep{
			ClassifyRetryStep(0, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(0), "", "Retry me.", "", false, false, steered),
			ClassifyRetryStep(1, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(2*time.Second), "", "Retry me.", "steer-1", false, false, steered),
			ClassifyRetryStep(2, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(3*time.Second), "", "Retry me.", "", false, false, steered),
		}
		if got := r.Hidden(steps); got != nil {
			t.Fatalf("Hidden() = %v, want nil when steered input intervenes", got)
		}
	})

	t.Run("intervening non-401 error and failed planner stop matching", func(t *testing.T) {
		r := marker("Retry me.", 0, 2*time.Second, 5*time.Second)
		non401 := []RetryStep{
			ClassifyRetryStep(0, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(0), "", "Retry me.", "", false, false, nil),
			ClassifyRetryStep(1, "ERROR_MESSAGE", "MODEL", "ERROR", ts(time.Second), "500 internal error", "", "", false, false, nil),
			ClassifyRetryStep(2, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(2*time.Second), "", "Retry me.", "", false, false, nil),
		}
		if got := r.Hidden(non401); got != nil {
			t.Fatalf("Hidden(non401) = %v, want nil", got)
		}

		signedOut := []RetryStep{
			ClassifyRetryStep(0, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(0), "", "Retry me.", "", false, false, nil),
			ClassifyRetryStep(1, "ERROR_MESSAGE", "MODEL", "ERROR", ts(time.Second), "401 UNAUTHENTICATED: missing auth credentials, please sign in", "", "", false, false, nil),
			ClassifyRetryStep(2, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(2*time.Second), "", "Retry me.", "", false, false, nil),
		}
		if got := r.Hidden(signedOut); got != nil {
			t.Fatalf("Hidden(signedOut) = %v, want nil", got)
		}

		failedPlanner := []RetryStep{
			ClassifyRetryStep(0, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(0), "", "Retry me.", "", false, false, nil),
			ClassifyRetryStep(1, "PLANNER_RESPONSE", "MODEL", "CORTEX_STEP_STATUS_ERROR", ts(time.Second), "", "", "", false, false, nil),
			ClassifyRetryStep(2, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(2*time.Second), "", "Retry me.", "", false, false, nil),
		}
		if got := r.Hidden(failedPlanner); got != nil {
			t.Fatalf("Hidden(failedPlanner) = %v, want nil", got)
		}
	})

	t.Run("out-of-window duplicate is not hidden", func(t *testing.T) {
		r := marker("Retry me.", 0, 2*time.Second, 5*time.Second)
		tooLate := []RetryStep{
			ClassifyRetryStep(0, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(0), "", "Retry me.", "", false, false, nil),
			ClassifyRetryStep(1, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(6*time.Second), "", "Retry me.", "", false, false, nil),
		}
		if got := r.Hidden(tooLate); got != nil {
			t.Fatalf("Hidden(tooLate) = %v, want nil", got)
		}

		tooEarly := []RetryStep{
			ClassifyRetryStep(0, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(0), "", "Retry me.", "", false, false, nil),
			ClassifyRetryStep(1, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(time.Second), "", "Retry me.", "", false, false, nil),
		}
		if got := r.Hidden(tooEarly); got != nil {
			t.Fatalf("Hidden(tooEarly) = %v, want nil", got)
		}
	})

	t.Run("compaction-recovery context blocks strip to match retry textHash", func(t *testing.T) {
		r := marker("Check", 0, time.Second, 5*time.Second)
		wrapped := `Check<persona-context kind="compaction-recovery" checkpoint="cp-1">Summary</persona-context>`
		steps := []RetryStep{
			ClassifyRetryStep(0, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(0), "", wrapped, "", false, false, nil),
			ClassifyRetryStep(1, "USER_INPUT", "USER_EXPLICIT", "DONE", ts(2*time.Second), "", wrapped, "", false, false, nil),
		}
		got := r.Hidden(steps)
		if len(got) != 2 || got[0] || !got[1] {
			t.Fatalf("Hidden(compaction-recovery) = %v, want [false true]", got)
		}
	})
}
