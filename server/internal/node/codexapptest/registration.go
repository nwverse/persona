package codexapptest

import (
	"os"
	"path/filepath"
	"testing"
)

// SeedDirectoryScan creates the two history entries and the database that a
// blocked directory must never read, alongside the empty default directory.
func SeedDirectoryScan(t *testing.T, defaultCodex, ephemeral, workCodex, ephemeralThread, workThread string) (string, string) {
	t.Helper()
	for _, dir := range []string{defaultCodex, ephemeral, workCodex} {
		if err := os.MkdirAll(filepath.Join(dir, "sessions", "2026", "12", "08"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Put a rollout and a queue_*.sqlite file inside the ephemeral home so any accidental scan or sqlite3 spawn is caught.
	ephemeralRollout := filepath.Join(ephemeral, "sessions", "2026", "12", "08", "rollout-2026-12-08T00-00-00-"+ephemeralThread+".jsonl")
	if err := os.WriteFile(ephemeralRollout, []byte(`{"type":"session_meta","payload":{"id":"`+ephemeralThread+`","cwd":"/tmp/work"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ephemeral, "queue_1.sqlite"), []byte("not-a-db"), 0o600); err != nil {
		t.Fatal(err)
	}
	workRollout := filepath.Join(workCodex, "sessions", "2026", "12", "08", "rollout-2026-12-08T00-00-00-"+workThread+".jsonl")
	if err := os.WriteFile(workRollout, []byte(`{"type":"session_meta","payload":{"id":"`+workThread+`","cwd":"/tmp/work"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return ephemeralRollout, workRollout
}
