package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatusUpdateRepairsInvalidTimes(t *testing.T) {
	var warnings bytes.Buffer
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&warnings, nil)))
	t.Cleanup(func() { slog.SetDefault(prior) })
	for _, value := range []string{`""`, `"private invalid timestamp"`, `42`, `false`, `{}`} {
		t.Run(value, func(t *testing.T) {
			data := t.TempDir()
			path := historyStatusPath(data)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			raw := `{"example":{"state":"running","calls":7,"slow_pending":true,"slow_until":` + value + `,"pace":{"watch_until":` + value + `,"mult":2},"local_pace":{"not_before":` + value + `},"chats":{"chat":{"state":"running","read":9,"updated_at":` + value + `}}}}`
			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := updateStatus(data, "example", func(st *sourceStatus) { st.Calls++; st.Since = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }); err != nil {
					t.Fatal("status froze:", err)
				}
			}
			st := readStatus(data)["example"]
			if st.Calls != 9 || !st.SlowPending || st.Pace.Mult != 2 || st.Chats["chat"].Read != 9 || !st.SlowUntil.IsZero() || !st.Pace.WatchUntil.IsZero() {
				t.Fatalf("lost state: %+v", st)
			}
			fixed, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var strict map[string]struct {
				SlowUntil time.Time `json:"slow_until"`
				Pace      struct {
					WatchUntil time.Time `json:"watch_until"`
				}
			}
			if err := json.Unmarshal(fixed, &strict); err != nil {
				t.Fatal("bad time survived write:", err)
			}
		})
	}
	if !strings.Contains(warnings.String(), "timestamps repaired") || strings.Contains(warnings.String(), "private invalid") {
		t.Fatal("warning missing or contains source content")
	}
}

func TestStatusUpdateFailureIsLogged(t *testing.T) {
	ht := newHistoryTest(t, &fakeHistory{})
	if err := os.MkdirAll(historyStatusPath(ht.data), 0o700); err != nil {
		t.Fatal(err)
	}
	var logs []string
	ht.d.logf = func(format string, _ ...any) { logs = append(logs, format) }
	ht.d.setStatus(testSource, func(st *sourceStatus) { st.Calls++ })
	if len(logs) == 0 || logs[0] != "history status update failed" {
		t.Fatal("status failure was silent")
	}
}
