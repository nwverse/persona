package updateprogram

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// TestFinishingUpdate tells a confirmed update that only needs finishing from every other adoption record, above all
// from a committed switch that still waits for its confirmation.
func TestFinishingUpdate(t *testing.T) {
	t.Parallel()
	plan := seedCutoverPlan(t)
	development := &update.DevelopmentCandidate{Commit: strings.Repeat("a", 40)}
	for _, tc := range []struct {
		name    string
		phase   string // "" is an update without a journal
		record  string // overrides the record's content
		attempt string // matching, other or "" (an ordinary update)
		dev     *update.DevelopmentCandidate
		partial bool // the confirmation did not claim it
		want    bool
		start   recoveryStep // of the build it installed
	}{
		{name: "ordinary, confirmed", want: true, start: stepContinue},
		{name: "ordinary, after an older controlled update", phase: "resolved_commit", want: true, start: stepContinue},
		{name: "ordinary, incomplete", partial: true, start: stepContinue},
		{name: "ordinary, another attempt is active", phase: "prepared", start: stepHold},
		{name: "committed, waits for confirmation", phase: "committed", attempt: "matching", start: stepConfirm},
		{name: "committed development build", phase: "committed", attempt: "matching", dev: development, start: stepConfirm},
		{name: "commit outcome unknown", phase: "commit_unknown", attempt: "matching", start: stepHold},
		{name: "controlled, confirmed", phase: "resolved_commit", attempt: "matching", want: true, start: stepContinue},
		{name: "controlled, another attempt was confirmed", phase: "resolved_commit", attempt: "other", start: stepHold},
		{name: "development, confirmed", dev: development, want: true, start: stepContinue},
		{name: "development, still installing", dev: development, partial: true, start: stepRecoverInstall},
		{name: "unreadable", record: "{", start: stepContinue},
		{name: "empty", record: "{}", start: stepContinue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "home")
			dir := filepath.Join(root, "update")
			scene := recoveryScene{phase: "absent", record: "missing", binding: "ordinary", adoption: "none"}
			if tc.phase != "" {
				scene.phase, scene.cutover = tc.phase, true
			}
			writeScene(t, root, plan, scene)
			status, err := InstallState(dir).Inspect()
			if err != nil {
				t.Fatal(err)
			}
			p := update.Pending{FromBuild: 1, ToBuild: 2, Started: time.Unix(1, 0), Development: tc.dev, RecoveryReady: true, InstallComplete: !tc.partial}
			switch tc.attempt {
			case "matching":
				p.ControlledAttempt = readAttempt(t, root)
			case "other":
				p.ControlledAttempt = otherAttempt
			}
			raw, _ := json.Marshal(p)
			if tc.record != "" {
				raw = []byte(tc.record)
			}
			path := update.DevelopmentAdoptionPath(dir)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if got, ok := FinishingUpdate(dir, status); ok != tc.want || ok && got.ToBuild != 2 {
				t.Fatalf("finishing = %t (%+v), want %t", ok, got, tc.want)
			}
			f, _ := readRecoveryFacts(dir, status)
			f.event, f.build = hubStarted, 2
			if got := decideRecovery(f).step; got != tc.start {
				t.Fatalf("start %q, want %q", got.name, tc.start.name)
			}
			// Whatever the record says, it owns its files: a direct switch waits and its downloads stay.
			if UnfinishedInstall(dir) == "" {
				t.Fatal("a direct switch was admitted over the record")
			}
			staged := StagedDir(dir, 2)
			if err := os.MkdirAll(staged, 0o700); err != nil {
				t.Fatal(err)
			}
			PruneDownloads(dir, 0, func(path string) { RemoveDownloads(path, t.Logf) }, t.Logf)
			if _, err := os.Stat(staged); err != nil {
				t.Fatalf("downloads of an unfinished update were removed: %v", err)
			}
		})
	}
}

func readAttempt(t *testing.T, root string) string {
	t.Helper()
	var doc struct {
		AttemptID string `json:"attempt_id"`
	}
	raw, err := os.ReadFile(filepath.Join(root, "controlled-upgrade", "attempt.json"))
	if err == nil {
		err = json.Unmarshal(raw, &doc)
	}
	if _, parseErr := installupgrade.ParseAttemptID(doc.AttemptID); err != nil || parseErr != nil {
		t.Fatal(err, parseErr)
	}
	return doc.AttemptID
}

func TestHistoryKeepsOneEntryPerInstallation(t *testing.T) {
	t.Parallel()
	started := time.Unix(100, 5).UTC()
	first := HistoryRecord{ToVersion: "v2", ToBuild: 2, Started: started, Ended: started.Add(time.Minute),
		Result: "updated", Source: "release", Reason: "packages failed"}
	var s Settings
	s.Record(first, "")
	s.Record(HistoryRecord{ToBuild: 3, Result: "held"}, "")
	again := first
	again.Reason, again.Ended = "", started.Add(time.Hour)
	s.Record(again, "proof")
	if len(s.History) != 2 || s.History[0].Reason != "" || !s.History[0].Ended.Equal(first.Ended) || s.EdgeRefreshProof != "proof" {
		t.Fatalf("the finished retry did not replace its own entry: %+v", s)
	}
	later := again
	later.Started = started.Add(24 * time.Hour) // the same build installed again after going back by hand
	s.Record(later, "")
	failed := first
	failed.Result = "failed"
	s.Record(failed, "")
	s.Record(failed, "")
	if len(s.History) != 5 {
		t.Fatalf("separate installations or results were merged: %+v", s.History)
	}
}
