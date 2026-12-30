//go:build unix

package tuisubmit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestRestartEarlierReadOrder(t *testing.T) {
	f := newInputFixture(t)
	now := time.Now()
	a := f.timedFor("first", "A", now.Add(time.Hour), now)
	f.queue(a, false)
	f.takeBack("A")
	f.want(f.recover(true), "cancelled A")
	f.reports("cancelled A")
	again := resend(t, a, now)
	if err := AcceptBridgeInput(f.journal, again, "second"); err != nil {
		t.Fatal(err)
	}
	f.queue(again, false)
	f.timedFor("third", "B", now.Add(time.Second), time.Time{})
	f.read("A")
	f.want(f.recover(true), "replay B, read A")
}

func TestRestartOrderProperty(t *testing.T) {
	root := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(root, "")
		if err != nil {
			rt.Fatal(err)
		}
		path := filepath.Join(dir, "inputs.json")
		stamp := func() time.Time {
			return time.Unix(rapid.Int64Range(1, 10000).Draw(rt, "seconds"), 0)
		}
		in := tuiPendingInput{ID: "A", Sent: stamp()}
		for range rapid.IntRange(1, earlierKeep).Draw(rt, "attempts") {
			attempt := tuiPendingInput{Sent: stamp()}
			if rapid.Bool().Draw(rt, "has order") {
				attempt.Order = stamp()
			}
			in.Earlier = append(in.Earlier, attempt)
		}
		raw, err := json.Marshal([]tuiPendingInput{in})
		if err != nil {
			rt.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			rt.Fatal(err)
		}
		b := tuiPendingInput{Sent: stamp()}
		b.Order = nextInputOrder(path, "restart", b.Sent)
		for _, a := range append(in.Earlier, in) {
			if !b.orderTime().After(a.orderTime()) {
				rt.Fatalf("B order %v does not follow %v", b.orderTime(), a.orderTime())
			}
		}
	})
}

func TestHasInputsIgnoresArtifacts(t *testing.T) {
	f := newInputFixture(t)
	dir := acceptedDir(f.journal)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{".lock", ".input-123", "A.json.damaged"} {
		name := filepath.Join(dir, file)
		writeInputFixture(t, name, nil)
		if HasInputs(f.journal) {
			t.Errorf("%s triggered recovery", file)
		}
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	writeInputFixture(t, filepath.Join(dir, ".lock"), nil)
	f.accept("A")
	if !HasInputs(f.journal) {
		t.Fatal("missed accepted JSON")
	}
	ReleaseOwner(f.journal, "A")
	writeInputFixture(t, f.journal, []byte("[]"))
	if !HasInputs(f.journal) {
		t.Fatal("missed journal")
	}
}

func TestRepairAcceptanceSteps(t *testing.T) {
	for _, step := range []string{"missing source", "staged", "backed up", "previous damage", "resend", "published"} {
		t.Run(step, func(t *testing.T) {
			f := newInputFixture(t)
			a := f.accept("A")
			name := acceptedFile(f.journal, "A")
			tmp := filepath.Join(acceptedDir(f.journal), ".input-test")
			if err := os.Rename(name, tmp); err != nil {
				t.Fatal(err)
			}
			writeInputFixture(t, name, []byte("{"))
			switch step {
			case "missing source":
				if err := repairAccepted(f.journal, "A", tmp+"-missing"); err == nil {
					t.Fatal("missing source succeeded")
				}
				if raw, err := os.ReadFile(name); err != nil || string(raw) != "{" {
					t.Fatalf("lost original slot: %q, %v", raw, err)
				}
			case "previous damage":
				writeInputFixture(t, name+".damaged", []byte("old"))
			default:
				// Inject a failed final rename by withholding the staged file.
				// Restore it below to model the next process retrying publication.
				if step == "backed up" {
					if err := finishRepair(name); !os.IsNotExist(err) {
						t.Fatalf("expected missing replacement, got %v", err)
					}
					for _, path := range []string{name, name + ".damaged"} {
						if raw, err := os.ReadFile(path); err != nil || string(raw) != "{" {
							t.Fatalf("lost damaged slot after rename failure: %q, %v", raw, err)
						}
					}
				}
				if err := os.Rename(tmp, name+".repair"); err != nil {
					t.Fatal(err)
				}
				if step == "published" {
					if err := finishRepair(name); err != nil {
						t.Fatal(err)
					}
				}
				if step == "resend" {
					if err := AcceptBridgeInput(f.journal, resend(t, a, time.Now()), "new"); err != nil {
						t.Fatal(err)
					}
				}
			}
			if step == "missing source" || step == "previous damage" {
				if err := repairAccepted(f.journal, "A", tmp); err != nil {
					t.Fatal(err)
				}
			}
			f.want(f.recover(true), "replay A")
			if step == "resend" {
				f.wantHeld("A", "second", "new")
			}
			if step == "previous damage" {
				if raw, err := os.ReadFile(name + ".damaged"); err != nil || string(raw) != "old" {
					t.Fatalf("overwrote previous damage: %q, %v", raw, err)
				}
			}
			if step != "resend" {
				backup := name + ".damaged"
				if step == "previous damage" {
					backup += ".1"
				}
				if raw, err := os.ReadFile(backup); err != nil || string(raw) != "{" {
					t.Fatalf("lost damaged bytes: %q, %v", raw, err)
				}
			}
			if _, err := os.Stat(name + ".repair"); !os.IsNotExist(err) {
				t.Fatalf("stale repair: %v", err)
			}
		})
	}
}
