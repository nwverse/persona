//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/update"
)

const finishingPackage = "persona-manager-linux-amd64"

// finishingFixture is a hub that runs build 2 of an ordinary update from build 1, with staged packages, settings that
// survive the process in a file, and everything else under root. It writes no record.
func finishingFixture(t *testing.T, root string) (*updater, *finishingStore, update.Pending) {
	t.Helper()
	h := newTestHub(t)
	h.build.Number, h.build.Commit, h.version = 202611021700, strings.Repeat("a", 40), "v2-202611021700"
	h.build.Version, h.build.Channel = h.version, update.Release
	h.cfg.AutoUpdateNodes = true
	store := &finishingStore{path: filepath.Join(root, "settings.json")}
	h.store = store
	u := h.upd
	u.dir, u.services = filepath.Join(root, "update"), serviceFinder{}
	u.notify = func(string, string) {}
	u.exec = func(string) error { t.Error("a confirmed update went back"); return nil }
	t.Setenv("PERSONA_NODE_BINARIES", filepath.Join(root, "nodes"))
	p := update.Pending{FromVersion: "v1-202611021500", FromBuild: 202611021500, ToVersion: h.version, ToBuild: h.build.Number,
		Target: filepath.Join(root, "personad"), Started: time.Unix(1700000000, 123456789).UTC(), Auto: true,
		Nodes: filepath.Join(u.stagedDir(h.build.Number), "nodes"), RecoveryReady: true, InstallComplete: true}
	return u, store, p
}

func stageFinishing(t *testing.T, p update.Pending) {
	t.Helper()
	if err := os.MkdirAll(p.Nodes, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Nodes, finishingPackage), []byte("manager v2"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// claimFinishing writes the record the way a later version will: the confirmation renames the pending marker.
func claimFinishing(t *testing.T, u *updater, p update.Pending) {
	t.Helper()
	if err := update.Save(update.PendingPath(u.dir), p); err != nil {
		t.Fatal(err)
	}
	if err := update.ClaimConfirmation(u.dir); err != nil {
		t.Fatal(err)
	}
}

func requireFinished(t *testing.T, u *updater, store *finishingStore, p update.Pending) {
	t.Helper()
	if update.AdoptionUnresolved(u.dir) || update.HasPendingRecovery(u.dir) {
		t.Fatal("a finished update kept its record")
	}
	if _, err := os.Stat(u.stagedDir(p.ToBuild)); !os.IsNotExist(err) {
		t.Fatalf("a finished update kept its downloads: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(filepath.Dir(p.Target), "nodes", finishingPackage)); err != nil || string(got) != "manager v2" {
		t.Fatalf("packages were not published: %q, %v", got, err)
	}
	history := store.history(t)
	if len(history) != 1 || history[0].Result != "updated" || history[0].Reason != "" || !history[0].Started.Equal(p.Started) {
		t.Fatalf("want one successful history entry: %+v", history)
	}
}

// finishingStore keeps the update settings in a file, so another process reads what this one saved.
type finishingStore struct {
	sharedStore
	path          string
	before, after func()
	err           error
	unread        int // how many reads still fail
}

func (s *finishingStore) Setting(_ context.Context, key string, out any) (bool, error) {
	if key != updateSettingsKey {
		return false, nil
	}
	if s.unread > 0 {
		s.unread--
		return false, errors.New("database is starting")
	}
	return update.Load(s.path, out)
}

func (s *finishingStore) PutSetting(_ context.Context, key string, value any) error {
	if key != updateSettingsKey {
		return nil
	}
	if s.before != nil {
		s.before()
	}
	if s.err != nil {
		return s.err
	}
	if err := update.Save(s.path, value); err != nil {
		return err
	}
	if s.after != nil {
		s.after()
	}
	return nil
}

func (s *finishingStore) history(t *testing.T) []updateRecord {
	t.Helper()
	var saved updateSettings
	if _, err := update.Load(s.path, &saved); err != nil {
		t.Fatal(err)
	}
	return saved.History
}

// TestFinishingSurvivesAKill ends a separate process at each point between two durable writes. The next start, or the
// next update check of a hub that kept running, completes the rest exactly once.
func TestFinishingSurvivesAKill(t *testing.T) {
	const rootEnv, cutEnv = "PERSONA_TEST_FINISHING_ROOT", "PERSONA_TEST_FINISHING_CUT"
	if root := os.Getenv(rootEnv); root != "" {
		u, store, p := finishingFixture(t, root)
		die := func() { os.Exit(23) }
		switch os.Getenv(cutEnv) {
		case "claimed":
			u.edgeConfirmed = die
		case "packages published":
			store.before = die
		case "history saved":
			store.after = die
		case "record cleared":
			u.notify = func(string, string) { die() }
		}
		stageFinishing(t, p)
		claimFinishing(t, u, p)
		u.resumeFinishing(t.Context())
		t.Fatal("the process outlived its cut")
	}
	for _, point := range []string{"claimed", "packages published", "history saved", "record cleared"} {
		for _, trigger := range []string{"start", "check"} {
			t.Run(point+"/"+trigger, func(t *testing.T) {
				if trigger == "check" && point == "record cleared" {
					t.Skip("only the next start removes downloads that no record owns")
				}
				root := t.TempDir()
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFinishingSurvivesAKill$")
				command.Env = append(os.Environ(), rootEnv+"="+root, cutEnv+"="+point)
				if out, err := command.CombinedOutput(); err == nil || command.ProcessState == nil || command.ProcessState.ExitCode() != 23 {
					t.Fatalf("crash fixture: %v %s", err, out)
				}
				u, store, p := finishingFixture(t, root)
				if update.AdoptionUnresolved(u.dir) == (point == "record cleared") {
					t.Fatal("the crash left the wrong record")
				}
				if trigger == "check" {
					u.check(t.Context()) // the release source is not configured: finishing does not depend on it
				} else {
					if bootUpdater(t, u) {
						t.Fatal("a confirmed update asked for another confirmation")
					}
					u.start(t.Context())
					waitForUpdate(t, u, "finishing", func() bool {
						_, err := os.Stat(u.stagedDir(p.ToBuild))
						return os.IsNotExist(err) && !update.AdoptionUnresolved(u.dir)
					})
				}
				u.finishing.Lock() // the goroutine of start is done
				defer u.finishing.Unlock()
				requireFinished(t, u, store, p)
			})
		}
	}
}

func TestFinishingTwiceChangesNothing(t *testing.T) {
	root := t.TempDir()
	u, store, p := finishingFixture(t, root)
	nodes := filepath.Join(root, "nodes")
	if err := os.MkdirAll(nodes, 0o700); err != nil {
		t.Fatal(err)
	}
	// A build of the previous version without a version file goes aside once.
	if err := os.WriteFile(filepath.Join(nodes, "personad-linux-arm64"), []byte("old node"), 0o700); err != nil {
		t.Fatal(err)
	}
	var first map[string]string
	for range 3 {
		stageFinishing(t, p)
		claimFinishing(t, u, p)
		if why := u.resumeFinishing(t.Context()); why != "" {
			t.Fatal(why)
		}
		requireFinished(t, u, store, p)
		files := map[string]string{}
		if err := filepath.WalkDir(nodes, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				raw, readErr := os.ReadFile(path)
				files[d.Name()], err = string(raw), readErr
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = files
		} else if !maps.Equal(first, files) {
			t.Fatalf("finishing again changed the packages:\n%v\n%v", first, files)
		}
	}
}

func TestFinishingFailureIsKeptShownAndRetried(t *testing.T) {
	for _, failure := range []string{"packages", "history", "settings unread", "record"} {
		t.Run(failure, func(t *testing.T) {
			root := t.TempDir()
			u, store, p := finishingFixture(t, root)
			stageFinishing(t, p)
			claimFinishing(t, u, p)
			nodes, repair := filepath.Join(root, "nodes"), func() {}
			switch failure {
			case "packages":
				if err := os.WriteFile(nodes, []byte("not a directory"), 0o600); err != nil {
					t.Fatal(err)
				}
				repair = func() { _ = os.Remove(nodes) }
			case "history":
				store.err = errors.New("database is down")
				repair = func() { store.err = nil }
			case "settings unread":
				if err := os.WriteFile(store.path, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
				repair = func() { _ = os.Remove(store.path) }
			case "record":
				if os.Geteuid() == 0 {
					t.Skip("root removes files from a read-only directory")
				}
				dir := filepath.Dir(update.DevelopmentAdoptionPath(u.dir))
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Fatal(err)
				}
				repair = func() { _ = os.Chmod(dir, 0o700) }
			}
			t.Cleanup(repair)
			for range 2 { // it stays visible and nothing piles up
				if failure == "settings unread" {
					u.resumeFinishing(t.Context()) // a check does not start without its settings
				} else {
					u.check(t.Context())
				}
				if view := u.view(); view.State != "updated" || view.Error == "" || !view.Confirmed {
					t.Fatalf("the unfinished update is not shown: %q %q", view.State, view.Error)
				}
				if _, err := os.Stat(filepath.Join(p.Nodes, finishingPackage)); err != nil || !update.AdoptionUnresolved(u.dir) {
					t.Fatalf("a failure dropped the record or its downloads: %v", err)
				}
				if failure == "packages" {
					if history := store.history(t); len(history) != 1 || history[0].Reason == "" {
						t.Fatalf("history does not say that the packages failed: %+v", history)
					}
				}
			}
			repair()
			u.check(t.Context())
			requireFinished(t, u, store, p)
		})
	}
}

// TestFinishingWaitsForSettingsItCouldNotRead: unread settings answer "node updates are off". When the database comes
// back right after that answer, the history can be saved, but the packages were never published.
func TestFinishingWaitsForSettingsItCouldNotRead(t *testing.T) {
	u, store, p := finishingFixture(t, t.TempDir())
	stageFinishing(t, p)
	claimFinishing(t, u, p)
	store.unread = 1
	if why := u.resumeFinishing(t.Context()); why == "" || !update.AdoptionUnresolved(u.dir) {
		t.Fatalf("finished an update without knowing whether its packages are wanted: %q", why)
	}
	u.check(t.Context())
	requireFinished(t, u, store, p)
}

// TestFinishingWithoutNodeUpdatesReleasesTheHub is the way out when a release's packages can never be published.
func TestFinishingWithoutNodeUpdatesReleasesTheHub(t *testing.T) {
	root := t.TempDir()
	u, store, p := finishingFixture(t, root)
	stageFinishing(t, p)
	claimFinishing(t, u, p)
	if err := os.WriteFile(filepath.Join(root, "nodes"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	u.check(t.Context())
	if !update.AdoptionUnresolved(u.dir) {
		t.Fatal("failed packages did not keep the record")
	}
	off := false
	if status, err := u.applyUpdateSettings(t.Context(), updateprogram.SettingsBody{AutoUpdateNodes: &off}); err != nil {
		t.Fatalf("node updates could not be turned off: %d %v", status, err)
	}
	u.check(t.Context())
	if history := store.history(t); update.AdoptionUnresolved(u.dir) || len(history) != 1 || history[0].Reason != "" {
		t.Fatalf("the update still blocks later ones: %+v", history)
	}
}

func TestFinishingRunsInOnePlaceAtATime(t *testing.T) {
	u, store, p := finishingFixture(t, t.TempDir())
	stageFinishing(t, p)
	claimFinishing(t, u, p)
	entered, release := make(chan struct{}), make(chan struct{})
	var runs atomic.Int32
	u.edgeConfirmed = func() {
		if runs.Add(1) == 1 {
			close(entered)
			<-release
		}
	}
	done := make(chan struct{})
	go func() { defer close(done); u.resumeFinishing(context.Background()) }()
	select {
	case <-entered:
	case <-done:
		t.Fatal("the update was not finished at all")
	}
	u.check(t.Context())
	u.resumeFinishing(t.Context())
	if !update.AdoptionUnresolved(u.dir) || len(store.history(t)) != 0 {
		t.Fatal("a second caller finished the update as well")
	}
	close(release)
	<-done
	u.resumeFinishing(t.Context()) // the record is read again: nothing is left
	if runs.Load() != 1 {
		t.Fatalf("finishing ran %d times", runs.Load())
	}
	requireFinished(t, u, store, p)
}

func TestFinishingLeavesOtherRecordsAlone(t *testing.T) {
	for _, record := range []string{"another build", "waits for confirmation"} {
		t.Run(record, func(t *testing.T) {
			u, store, p := finishingFixture(t, t.TempDir())
			if record == "another build" {
				p.ToBuild++
				claimFinishing(t, u, p)
			} else {
				p = committedHubPending(t, u.h, nil)
				u.confirmed.Store(true) // even when nothing else holds it back
				if err := update.ClaimConfirmation(u.dir); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(update.DevelopmentAdoptionPath(u.dir))
			if err != nil {
				t.Fatal(err)
			}
			if why := u.resumeFinishing(t.Context()); why != "" {
				t.Fatal(why)
			}
			if after, err := os.ReadFile(update.DevelopmentAdoptionPath(u.dir)); err != nil || string(after) != string(before) {
				t.Fatalf("the record changed: %v", err)
			}
			if history := store.history(t); len(history) != 0 {
				t.Fatalf("recorded an update that is not this build's to finish: %+v", history)
			}
		})
	}
}

// TestOrdinaryConfirmationWritesNoFinishingRecord pins that this version only reads the record: an ordinary
// confirmation removes the pending marker before anything else and never creates adopting.json, also when finishing
// fails.
func TestOrdinaryConfirmationWritesNoFinishingRecord(t *testing.T) {
	for _, failure := range []string{"", "packages", "history"} {
		t.Run("failure="+failure, func(t *testing.T) {
			root := t.TempDir()
			u, store, p := finishingFixture(t, root)
			stageFinishing(t, p)
			if err := update.Save(update.PendingPath(u.dir), p); err != nil {
				t.Fatal(err)
			}
			checked := 0
			noRecord := func() {
				t.Helper()
				checked++
				if update.HasPendingRecovery(u.dir) {
					t.Error("the pending marker outlived the confirmation")
				}
				if _, err := os.Lstat(filepath.Dir(update.DevelopmentAdoptionPath(u.dir))); !os.IsNotExist(err) {
					t.Errorf("an ordinary confirmation wrote a finishing record: %v", err)
				}
			}
			u.edgeConfirmed, store.before = noRecord, noRecord
			switch failure {
			case "packages":
				if err := os.WriteFile(filepath.Join(root, "nodes"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			case "history":
				store.err = errors.New("database is down")
			}
			u.confirmed.Store(false)
			u.confirm(t.Context(), p)
			noRecord()
			if view := u.view(); checked != 3 || view.State != "updated" || !view.Confirmed || (view.Error != "") != (failure == "packages") {
				t.Fatalf("confirmation ended differently: checked=%d %q %q", checked, view.State, view.Error)
			}
			if _, err := os.Stat(u.stagedDir(p.ToBuild)); os.IsNotExist(err) != (failure != "packages") {
				t.Fatalf("downloads were handled differently: %v", err)
			}
			if history := store.history(t); len(history) != map[string]int{"": 1, "packages": 1, "history": 0}[failure] {
				raw, _ := json.Marshal(history)
				t.Fatalf("history: %s", raw)
			}
		})
	}
}
