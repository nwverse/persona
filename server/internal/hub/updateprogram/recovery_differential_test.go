package updateprogram

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

const otherAttempt = "0123456789abcdef0123456789abcdef"

// recoveryScene is one on-disk situation that a starting Hub or the Edge can find.
type recoveryScene struct {
	phase    string // the journal: absent, damaged, a phase, or resolved_commit / resolved_rollback
	cutover  bool   // the attempt changes a database generation
	record   string // pending, claimed, missing or corrupt
	binding  string // the attempt the record names: ordinary, matching or other
	shape    string // how far the installation of the record got
	adoption string // none, incomplete or complete
}

func (s recoveryScene) String() string {
	return fmt.Sprintf("%s/cutover=%t/%s/%s/%s/adoption=%s", s.phase, s.cutover, s.record, s.binding, s.shape, s.adoption)
}

func recoveryScenes() []recoveryScene {
	var out []recoveryScene
	for _, phase := range []string{"absent", "damaged", "prepared", "quiesced", "rolling_back", "may_commit", "committed",
		"commit_unknown", "resolved_commit", "resolved_rollback"} {
		for _, cutover := range []bool{false, true} {
			if cutover && (phase == "absent" || phase == "damaged") {
				continue
			}
			for _, adoption := range []string{"none", "incomplete", "complete"} {
				for _, record := range []string{"missing", "corrupt"} {
					out = append(out, recoveryScene{phase, cutover, record, "matching", "installed", adoption})
				}
				for _, record := range []string{"pending", "claimed"} {
					if record == "claimed" && adoption != "none" {
						continue // a claim is put back before anything else is read
					}
					for _, binding := range []string{"ordinary", "matching", "other"} {
						for _, shape := range []string{"legacy", "partial", "installed", "ready", "looping"} {
							out = append(out, recoveryScene{phase, cutover, record, binding, shape, adoption})
						}
					}
				}
			}
		}
	}
	return out
}

func writeScene(t *testing.T, root string, plan installupgrade.CutoverPlan, s recoveryScene) {
	t.Helper()
	dir := filepath.Join(root, "update")
	target := filepath.Join(root, "personad")
	put := func(path string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	image := "candidate"
	if s.phase == "resolved_rollback" {
		image = "previous"
	}
	put(target, []byte(image))
	put(target+".prev", []byte("previous"))

	attempt := otherAttempt[1:] + "0"
	if s.phase == "damaged" {
		put(filepath.Join(root, "controlled-upgrade", "attempt.json"), []byte("{"))
	} else if s.phase != "absent" {
		intent, err := installupgrade.NewSwitchIntent(installupgrade.NewCandidateID(), filepath.Join(root, "backup"),
			[]string{"hub"}, []string{target + ".prev"})
		if err != nil {
			t.Fatal(err)
		}
		if s.cutover {
			intent = intent.WithCutover(plan, 2)
		} else {
			intent = intent.WithCutover(installupgrade.CutoverPlan{}, 2)
		}
		id, err := InstallState(dir).Begin(intent)
		if err != nil {
			t.Fatal(err)
		}
		attempt = id.String()
		path := filepath.Join(root, "controlled-upgrade", "attempt.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		doc["phase"], _, _ = strings.Cut(s.phase, "_commit")
		switch s.phase {
		case "resolved_rollback":
			doc["phase"] = "resolved"
			doc["rollback"] = map[string]any{"attempt_id": attempt, "from_phase": "quiesced", "at": time.Unix(1, 0).UTC()}
		case "may_commit":
			doc["phase"] = s.phase
		}
		if raw, err = json.Marshal(doc); err != nil {
			t.Fatal(err)
		}
		put(path, raw)
	}

	p := update.Pending{FromVersion: "v1", ToVersion: "v2", FromBuild: 1, ToBuild: 2, Target: target, Prev: target + ".prev",
		Started: time.Unix(1, 0).UTC()}
	switch s.binding {
	case "matching":
		p.ControlledAttempt = attempt
	case "other":
		p.ControlledAttempt = otherAttempt
	}
	switch s.shape {
	case "partial":
		p.RecoveryReady = true
	case "installed":
		p.RecoveryReady, p.InstallComplete = true, true
	case "ready":
		p.RecoveryReady, p.InstallComplete, p.ControlledReady = true, true, true
	case "looping":
		p.RecoveryReady, p.InstallComplete, p.Starts = true, true, MaxStarts
	}
	if s.adoption != "none" {
		p.Development = &update.DevelopmentCandidate{Commit: strings.Repeat("b", 40)}
		receipt := p
		receipt.RecoveryReady, receipt.InstallComplete = true, s.adoption == "complete"
		raw, _ := json.Marshal(receipt)
		put(update.DevelopmentAdoptionPath(dir), raw)
	}
	raw, _ := json.Marshal(p)
	switch s.record {
	case "pending":
		put(update.PendingPath(dir), raw)
	case "claimed":
		put(update.PendingPath(dir)+".watch", raw)
	case "corrupt":
		put(update.PendingPath(dir), []byte("{"))
	}
}

var sceneClock = regexp.MustCompile(`"at": ?"[^"]*"`)

func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		rel, _ := filepath.Rel(root, path)
		out[rel] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func resetTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	for rel, body := range files {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// describeRun renders everything a recovery decides: its result, its calls and every file it leaves.
func describeRun(t *testing.T, root, result string) string {
	t.Helper()
	raw, err := json.MarshalIndent(readTree(t, root), "", " ")
	if err != nil {
		t.Fatal(err)
	}
	files := sceneClock.ReplaceAllString(strings.ReplaceAll(string(raw), `\"`, `"`), `"at": "T"`)
	return result + "\n" + files
}

func runBoot(root string, build int64, standby bool, recover func(*Boot) (bool, error)) string {
	var calls []string
	b := NewBoot(BootOptions{Dir: filepath.Join(root, "update"), Build: build, Standby: standby,
		Exec:        func(path string) error { calls = append(calls, "exec "+path); return nil },
		MustConfirm: func() { calls = append(calls, "must confirm") }})
	updating, err := recover(b)
	controlled, _ := json.Marshal(b.ControlledBoot())
	return fmt.Sprintf("updating=%t err=%v calls=%v controlled=%s", updating, err, calls, controlled)
}

// TestRecoveryMatchesLegacy runs the frozen and the current recovery over the same bytes at the same paths, for a
// starting Hub (the previous, the candidate and an unrelated build) and for the Edge. The Edge branches only on the
// sentinel errors, so their wording is not compared.
func TestRecoveryMatchesLegacy(t *testing.T) {
	t.Parallel()
	const shards = 4
	plan := seedCutoverPlan(t)
	scenes := recoveryScenes()
	for shard := range shards {
		t.Run(fmt.Sprint(shard), func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "home")
			for i := shard; i < len(scenes); i += shards {
				s := scenes[i]
				if err := os.RemoveAll(root); err != nil {
					t.Fatal(err)
				}
				writeScene(t, root, plan, s)
				start := readTree(t, root)
				compare := func(name string, legacy, current func() string) {
					t.Helper()
					resetTree(t, root, start)
					want := describeRun(t, root, legacy())
					resetTree(t, root, start)
					if got := describeRun(t, root, current()); got != want {
						t.Errorf("%s %s\n--- legacy\n%s\n--- current\n%s", name, s, want, got)
					}
				}
				for _, build := range []int64{1, 2, 9} {
					for _, standby := range []bool{false, true} {
						if standby && build != 2 {
							continue // only a candidate starts as a standby with an update of its own
						}
						compare(fmt.Sprintf("boot %d standby=%t", build, standby),
							func() string { return runBoot(root, build, standby, legacyRecover) },
							func() string { return runBoot(root, build, standby, (*Boot).Recover) })
					}
				}
				for _, build := range []int64{0, 2, 3} {
					edge := func(restore func(string, int64, error, func(string, ...any)) (string, bool, error)) func() string {
						return func() string {
							path, ok, err := restore(filepath.Join(root, "update"), build, nil, nil)
							return fmt.Sprintf("path=%s ok=%t failed=%t held=%t committed=%t", path, ok, err != nil,
								errors.Is(err, installupgrade.ErrInstallState), errors.Is(err, hubedge.ErrUpdateCommitted))
						}
					}
					compare(fmt.Sprintf("edge %d", build), edge(legacyRestoreEdgeUpdate), edge(RestoreEdgeUpdate))
				}
			}
		})
	}
}
