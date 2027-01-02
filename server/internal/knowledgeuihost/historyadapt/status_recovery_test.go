package historyadapt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestHistoryImportRecoversMalformedStatusTimes(t *testing.T) {
	for _, value := range []string{`""`, `"invalid timestamp"`, `12`} {
		t.Run(value, func(t *testing.T) {
			p, h := directHistory(t, 4, "a")
			fields := map[string]json.RawMessage{
				"slow_until": json.RawMessage(value),
				"pace":       json.RawMessage(`{"watch_until":` + value + `,"mult":1}`),
				"local_pace": json.RawMessage(`{"paused_since":` + value + `,"mult":1}`),
				"unknown":    json.RawMessage(`{"keep":true}`),
			}
			if err := saveStatus(p.dir, map[string]map[string]json.RawMessage{"source0": fields}); err != nil {
				t.Fatal(err)
			}
			_, dispatch := New(h)
			if err := dispatch(t.Context(), runProgram(t), nil); err != nil {
				t.Fatal("import froze:", err)
			}
			if h.pages == 0 {
				t.Fatal("import made no progress")
			}
			p.done(t, "a")
			st := readStatus(p.dir)["source0"]
			if st.State != "done" || st.Calls == 0 || !st.SlowUntil.IsZero() {
				t.Fatalf("status did not advance: %+v", st)
			}
			all, err := sourceStatus(p.dir)
			if err != nil || string(all["source0"]["unknown"]) != `{"keep":true}` {
				t.Fatal("unknown status fields lost", err)
			}
			// A second engine with no remaining work must keep the first recovery point.
			before, err := os.ReadDir(historyBackupDir(p.dir))
			if err != nil {
				t.Fatal(err)
			}
			_, dispatch = New(h)
			if err := dispatch(t.Context(), runProgram(t), nil); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadDir(historyBackupDir(p.dir))
			if err != nil || len(before) != len(after) {
				t.Fatal("restart created an unnecessary backup", err)
			}
			if _, err := os.Stat(filepath.Join(p.dir, "history", "status.json")); err != nil {
				t.Fatal(err)
			}
		})
	}
}
