//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParkWatchPrivatePolicyReadAndRevocation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	s := withKnowledge(&Service{repositoryConfig: file})
	w := parkWatch{Command: "custom-cli jobs get 42", Risk: "low"}
	s.parkWatchApprovedRisk(&w)
	if w.Risk != "high" {
		t.Fatal("missing policy kept stale low risk")
	}
	if err := os.WriteFile(file, []byte(`{"park_watch":{"read_only_commands":[["custom-cli","jobs","get","42"]]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s.parkWatchApprovedRisk(&w)
	if w.Risk != "low" {
		t.Fatal("private entry not read")
	}
	if err := os.WriteFile(file, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	s.parkWatchApprovedRisk(&w)
	if w.Risk != "high" {
		t.Fatal("removed policy did not revoke automatic grant")
	}
	if err := os.WriteFile(file, []byte(`bad`), 0600); err != nil {
		t.Fatal(err)
	}
	s.parkWatchApprovedRisk(&w)
	if w.Risk != "high" {
		t.Fatal("corrupt policy did not fail closed")
	}
	s.repositoryConfig = t.TempDir()
	s.parkWatchApprovedRisk(&w)
	if w.Risk != "high" {
		t.Fatal("unreadable policy did not fail closed")
	}
}
