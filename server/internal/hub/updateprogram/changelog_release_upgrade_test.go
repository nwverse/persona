package updateprogram

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/changelogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/update/updatetest"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func testGzipRelease(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testSHA256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type releaseChangelogFixture struct {
	version, commit         string
	build                   int64
	deployedCommits         []byte
	sums                    []byte // nil: auto-generate from gz + deployedCommits
	omitHistory             bool
	omitFromSums            bool
	omitFromManifest        bool
	manifestDeployedCommits *update.File // optional override for m.DeployedCommits
}

func publishReleaseChangelogFixture(t *testing.T, src *updatetest.Releases, fx releaseChangelogFixture) *update.Published {
	t.Helper()
	own := runtime.GOOS + "-" + runtime.GOARCH
	binName := "personad-" + own + ".gz"
	binBody := []byte(fmt.Sprintf("#!/bin/sh\necho %s\necho 'channel release, build %d'\n", fx.version, fx.build))
	gz := testGzipRelease(t, binBody)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, binName), gz, 0o600); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{binName: gz}
	sumLines := []string{fmt.Sprintf("%s  %s\n", testSHA256Hex(gz), binName)}
	if !fx.omitHistory && len(fx.deployedCommits) > 0 {
		files[update.DeployedCommitsName] = fx.deployedCommits
		if !fx.omitFromSums {
			sumLines = append(sumLines, fmt.Sprintf("%s  %s\n", testSHA256Hex(fx.deployedCommits), update.DeployedCommitsName))
		}
		if !fx.omitFromManifest && fx.manifestDeployedCommits == nil {
			if err := os.WriteFile(filepath.Join(dir, update.DeployedCommitsName), fx.deployedCommits, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if fx.sums != nil {
		files["SHA256SUMS"] = fx.sums
	} else {
		files["SHA256SUMS"] = []byte(strings.Join(sumLines, ""))
	}
	m, err := update.BuildManifest(dir, update.Manifest{
		Version:           fx.version,
		Build:             fx.build,
		Commit:            fx.commit,
		Protocol:          proto.Protocol,
		MinClientProtocol: proto.MinClientProtocol,
		MinAppBuild:       proto.MinAppBuild,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fx.manifestDeployedCommits != nil {
		dcCopy := *fx.manifestDeployedCommits
		m.DeployedCommits = &dcCopy
	}
	rawManifest, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	files["latest.json"] = rawManifest
	src.Publish("v"+fx.version, files, true)
	return &update.Published{Manifest: m}
}

func queryChangelogRoute(t *testing.T, h *confirmingHub, path string) changelogwire.Response {
	t.Helper()
	var files update.DeploymentFiles
	mux := http.NewServeMux()
	RegisterChangelogRoutes(mux, ChangelogDeps{
		FullOwner:   func(*http.Request) bool { return true },
		RequestLang: func(*http.Request) i18n.Lang { return i18n.En },
		AutoPopup:   func(context.Context) (bool, error) { return true, nil },
		Head:        func() string { return update.DeployedHead(h.build.Version, h.build.Commit) },
		DataDir:     func() string { return h.config.Dir },
		History:     func() *update.DeploymentFiles { return &files },
		Summary: func(string, int, bool, func(context.Context) (assistantwire.ChangelogSummaryDraft, error)) (assistantwire.ChangelogSummaryDraft, bool) {
			return assistantwire.ChangelogSummaryDraft{}, false
		},
	})
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, body = %s", path, rec.Code, rec.Body)
	}
	var out changelogwire.Response
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReleaseSelfUpdatePopulatesWhatsNewAndHandlesNonAncestorPin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the programs are shell scripts")
	}
	oldCommit := strings.Repeat("1", 40)
	newCommit := strings.Repeat("2", 40)
	midCommit := strings.Repeat("3", 40)
	nonAncestorPin := strings.Repeat("9", 40)

	history := update.DeployedCommitsHeader + "\n# repo: nwverse/persona\n" +
		newCommit + " feat: Show What's New after GitHub Release self-updates (#28238)\n" +
		midCommit + " fix: Keep release history verified (#28239)\n" +
		oldCommit + " fix: Previous stable release (#28000)\n"

	src := updatetest.NewReleases(t)
	rel := publishReleaseChangelogFixture(t, src, releaseChangelogFixture{
		version:         "0.27.0",
		commit:          newCommit,
		build:           202612271200,
		deployedCommits: []byte(history),
	})

	h := newConfirmingHub(t, update.Build{Version: "0.26.0", Channel: update.Release, Number: 202612201200, Commit: oldCommit})
	target := filepath.Join(h.config.Dir, "bin", "personad")
	must(t, os.MkdirAll(filepath.Dir(target), 0o700))
	must(t, os.WriteFile(target, []byte("old-binary"), 0o700))
	h.u.Client = src.Client()
	h.u.Target = func() (string, error) { return target, nil }
	h.u.Self = func() (string, error) { return target, nil }

	deps := h.u.PrepareDeps()
	deps.InstallSource = func(*update.Manifest) (Source, error) { return Source{URL: src.GitHub()}, nil }
	deps.Unreplaced = func(*update.Published) error { return nil }

	sel := NewSelection(rel)
	artifacts, err := Prepare(t.Context(), sel, PolicyFor(sel), false, deps)
	must(t, err)
	plan := PlanSwitch(artifacts, target, installupgrade.CutoverPlan{}, nil)
	txn := NewSwitch(SwitchDeps{
		Rollback: RollbackDeps{
			Dir:       h.u.Dir,
			ConfigDir: h.config.Dir,
			Logf:      h.u.hub.Logf,
			Exec:      func(string) error { return nil },
		},
		From: update.Pending{
			FromVersion: "0.26.0",
			FromBuild:   202612201200,
			Started:     time.Now().Add(-time.Second),
		},
		Self:         func() (string, error) { return target, nil },
		PauseWriters: func(context.Context) error { return nil },
		Resume:       func() {},
		Restarting:   func() {},
		Handover:     func(context.Context, string, int64) (error, error) { return nil, nil },
	}, plan)
	if waitAgain, err := txn.Run(t.Context()); waitAgain || err != nil {
		t.Fatalf("SwitchTxn.Run: waitAgain=%t err=%v", waitAgain, err)
	}

	var pending update.Pending
	ok, err := update.Load(update.PendingPath(h.u.Dir), &pending)
	if err != nil || !ok {
		t.Fatalf("load pending.json: ok=%t err=%v", ok, err)
	}
	h.build = update.Build{Version: rel.Manifest.Version, Channel: update.Release, Number: rel.Manifest.Build, Commit: rel.Manifest.Commit}
	h.u.FinishConfirmation(t.Context(), pending)

	got := queryChangelogRoute(t, h, "/api/v1/hub/changelog?since="+oldCommit[:12]+"&lang=en")
	if got.HeadSHA != newCommit || got.SinceSHA != oldCommit || !got.HasUserFacingChanges || got.Truncated ||
		got.SummaryStatus != changelogwire.Fallback || len(got.Changes) != 2 {
		t.Fatalf("after GitHub Release upgrade, What's New = %+v, want 2 changes with has_user_facing_changes=true", got)
	}

	// Regression (2026-12-27): when the previous stable release pin is NOT an ancestor of the new release commit,
	// What's New must still show recent changes with an incomplete-history indication (truncated=true) instead of empty.
	nonAncestor := queryChangelogRoute(t, h, "/api/v1/hub/changelog?since="+nonAncestorPin+"&lang=en")
	if nonAncestor.HeadSHA != newCommit || nonAncestor.SinceSHA != "" || !nonAncestor.HasUserFacingChanges ||
		!nonAncestor.Truncated || nonAncestor.SummaryStatus != changelogwire.Fallback || len(nonAncestor.Changes) != 3 {
		t.Fatalf("non-ancestor previous pin What's New = %+v, want recent changes with truncated=true and has_user_facing_changes=true", nonAncestor)
	}
}

func TestReleaseSelfUpdateFailOpenHistoryAndRollbackPreservesPrevious(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the programs are shell scripts")
	}
	oldCommit := strings.Repeat("1", 40)
	newCommit := strings.Repeat("2", 40)
	wrongCommit := strings.Repeat("4", 40)

	priorHistory := []byte(update.DeployedCommitsHeader + "\n# repo: nwverse/persona\n" +
		oldCommit + " feat: Previous stable release (#28000)\n")
	newHistory := []byte(update.DeployedCommitsHeader + "\n# repo: nwverse/persona\n" +
		newCommit + " feat: New release feature (#28238)\n" +
		oldCommit + " feat: Previous stable release (#28000)\n")
	wrongHistory := []byte(update.DeployedCommitsHeader + "\n# repo: nwverse/persona\n" +
		wrongCommit + " feat: Wrong release commit (#28999)\n")

	for _, tc := range []struct {
		name    string
		fixture releaseChangelogFixture
	}{
		{
			name: "older release without deployed-commits.txt still installs",
			fixture: releaseChangelogFixture{
				version:     "0.27.0",
				commit:      newCommit,
				build:       202612271200,
				omitHistory: true,
			},
		},
		{
			name: "digest mismatch does not block upgrade or corrupt prior history",
			fixture: releaseChangelogFixture{
				version:         "0.27.0",
				commit:          newCommit,
				build:           202612271200,
				deployedCommits: newHistory,
				sums:            []byte(strings.Repeat("f", 64) + "  " + update.DeployedCommitsName + "\n"),
			},
		},
		{
			name: "commit mismatch does not block upgrade or corrupt prior history",
			fixture: releaseChangelogFixture{
				version:          "0.27.0",
				commit:           newCommit,
				build:            202612271200,
				deployedCommits:  wrongHistory,
				omitFromManifest: true,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := updatetest.NewReleases(t)
			rel := publishReleaseChangelogFixture(t, src, tc.fixture)
			h := newConfirmingHub(t, update.Build{Version: "0.26.0", Channel: update.Release, Number: 202612201200, Commit: oldCommit})
			priorPath := filepath.Join(h.config.Dir, update.DeployedCommitsName)
			must(t, os.WriteFile(priorPath, priorHistory, 0o600))
			target := filepath.Join(h.config.Dir, "bin", "personad")
			must(t, os.MkdirAll(filepath.Dir(target), 0o700))
			must(t, os.WriteFile(target, []byte("old-binary"), 0o700))
			h.u.Client = src.Client()
			h.u.Target = func() (string, error) { return target, nil }
			h.u.Self = func() (string, error) { return target, nil }

			deps := h.u.PrepareDeps()
			deps.InstallSource = func(*update.Manifest) (Source, error) { return Source{URL: src.GitHub()}, nil }
			deps.Unreplaced = func(*update.Published) error { return nil }
			sel := NewSelection(rel)
			artifacts, err := Prepare(t.Context(), sel, PolicyFor(sel), false, deps)
			if err != nil {
				t.Fatalf("Prepare must fail-open for history issues, got err=%v", err)
			}
			plan := PlanSwitch(artifacts, target, installupgrade.CutoverPlan{}, nil)
			txn := NewSwitch(SwitchDeps{
				Rollback: RollbackDeps{
					Dir:       h.u.Dir,
					ConfigDir: h.config.Dir,
					Logf:      h.u.hub.Logf,
					Exec:      func(string) error { return nil },
				},
				From: update.Pending{
					FromVersion: "0.26.0",
					FromBuild:   202612201200,
					Started:     time.Now().Add(-time.Second),
				},
				Self:         func() (string, error) { return target, nil },
				PauseWriters: func(context.Context) error { return nil },
				Resume:       func() {},
				Restarting:   func() {},
				Handover:     func(context.Context, string, int64) (error, error) { return nil, nil },
			}, plan)
			if waitAgain, err := txn.Run(t.Context()); waitAgain || err != nil {
				t.Fatalf("SwitchTxn.Run: waitAgain=%t err=%v", waitAgain, err)
			}
			var pending update.Pending
			if ok, err := update.Load(update.PendingPath(h.u.Dir), &pending); err != nil || !ok {
				t.Fatalf("load pending.json: ok=%t err=%v", ok, err)
			}
			if pending.DeployedCommits != "" {
				t.Fatalf("invalid or missing history must not be staged in pending.json: %q", pending.DeployedCommits)
			}
			if got, err := os.ReadFile(priorPath); err != nil || !bytes.Equal(got, priorHistory) {
				t.Fatalf("prior history corrupted before confirmation: err=%v got=%q", err, got)
			}
		})
	}

	t.Run("failed switch and rollback keep previous deployed-commits.txt intact", func(t *testing.T) {
		src := updatetest.NewReleases(t)
		rel := publishReleaseChangelogFixture(t, src, releaseChangelogFixture{
			version:         "0.27.0",
			commit:          newCommit,
			build:           202612271200,
			deployedCommits: newHistory,
		})
		h := newConfirmingHub(t, update.Build{Version: "0.26.0", Channel: update.Release, Number: 202612201200, Commit: oldCommit})
		priorPath := filepath.Join(h.config.Dir, update.DeployedCommitsName)
		must(t, os.WriteFile(priorPath, priorHistory, 0o600))
		target := filepath.Join(h.config.Dir, "bin", "personad")
		must(t, os.MkdirAll(filepath.Dir(target), 0o700))
		must(t, os.WriteFile(target, []byte("old-binary"), 0o700))
		h.u.Client = src.Client()
		h.u.Target = func() (string, error) { return target, nil }
		h.u.Self = func() (string, error) { return target, nil }

		deps := h.u.PrepareDeps()
		deps.InstallSource = func(*update.Manifest) (Source, error) { return Source{URL: src.GitHub()}, nil }
		deps.Unreplaced = func(*update.Published) error { return nil }
		sel := NewSelection(rel)
		artifacts, err := Prepare(t.Context(), sel, PolicyFor(sel), false, deps)
		must(t, err)
		plan := PlanSwitch(artifacts, target, installupgrade.CutoverPlan{}, nil)
		txn := NewSwitch(SwitchDeps{
			Rollback: RollbackDeps{
				Dir:       h.u.Dir,
				ConfigDir: h.config.Dir,
				Logf:      h.u.hub.Logf,
				Exec:      func(string) error { return nil },
			},
			From: update.Pending{
				FromVersion: "0.26.0",
				FromBuild:   202612201200,
				Started:     time.Now().Add(-time.Second),
			},
			Self:         func() (string, error) { return target, nil },
			PauseWriters: func(context.Context) error { return nil },
			Resume:       func() {},
			Restarting:   func() {},
			Handover:     func(context.Context, string, int64) (error, error) { return nil, os.ErrInvalid },
		}, plan)
		if waitAgain, err := txn.Run(t.Context()); waitAgain || err == nil {
			t.Fatalf("expected failed handover, got waitAgain=%t err=%v", waitAgain, err)
		}
		if got, err := os.ReadFile(priorPath); err != nil || !bytes.Equal(got, priorHistory) {
			t.Fatalf("previous deployed-commits.txt altered on failed switch: err=%v got=%q", err, got)
		}
		got := queryChangelogRoute(t, h, "/api/v1/hub/changelog?lang=en")
		if got.HeadSHA != oldCommit || !got.HasUserFacingChanges || len(got.Changes) != 1 {
			t.Fatalf("old hub changelog broken after failed switch: %+v", got)
		}
	})

	t.Run("tampered staged history with unchanged head commit is rejected on confirmation", func(t *testing.T) {
		src := updatetest.NewReleases(t)
		rel := publishReleaseChangelogFixture(t, src, releaseChangelogFixture{
			version:         "0.27.0",
			commit:          newCommit,
			build:           202612271200,
			deployedCommits: newHistory,
		})
		h := newConfirmingHub(t, update.Build{Version: "0.26.0", Channel: update.Release, Number: 202612201200, Commit: oldCommit})
		target := filepath.Join(h.config.Dir, "bin", "personad")
		must(t, os.MkdirAll(filepath.Dir(target), 0o700))
		must(t, os.WriteFile(target, []byte("old-binary"), 0o700))
		h.u.Client = src.Client()
		h.u.Target = func() (string, error) { return target, nil }
		h.u.Self = func() (string, error) { return target, nil }

		deps := h.u.PrepareDeps()
		deps.InstallSource = func(*update.Manifest) (Source, error) { return Source{URL: src.GitHub()}, nil }
		deps.Unreplaced = func(*update.Published) error { return nil }
		sel := NewSelection(rel)
		artifacts, err := Prepare(t.Context(), sel, PolicyFor(sel), false, deps)
		must(t, err)
		plan := PlanSwitch(artifacts, target, installupgrade.CutoverPlan{}, nil)
		txn := NewSwitch(SwitchDeps{
			Rollback:     RollbackDeps{Dir: h.u.Dir, ConfigDir: h.config.Dir, Logf: h.u.hub.Logf, Exec: func(string) error { return nil }},
			From:         update.Pending{FromVersion: "0.26.0", FromBuild: 202612201200, Started: time.Now().Add(-time.Second)},
			Self:         func() (string, error) { return target, nil },
			PauseWriters: func(context.Context) error { return nil },
			Resume:       func() {},
			Restarting:   func() {},
			Handover:     func(context.Context, string, int64) (error, error) { return nil, nil },
		}, plan)
		if waitAgain, err := txn.Run(t.Context()); waitAgain || err != nil {
			t.Fatalf("SwitchTxn.Run: waitAgain=%t err=%v", waitAgain, err)
		}
		var pending update.Pending
		ok, err := update.Load(update.PendingPath(h.u.Dir), &pending)
		if err != nil || !ok || pending.DeployedCommits == "" || pending.DeployedCommitsSHA256 == "" {
			t.Fatalf("expected staged history and digest in pending.json: ok=%t err=%v p=%+v", ok, err, pending)
		}
		// Tamper with body while keeping the exact head commit SHA on the first commit line.
		tampered := []byte(update.DeployedCommitsHeader + "\n# repo: nwverse/persona\n" +
			newCommit + " feat: Injected tampered change (#99999)\n")
		must(t, os.WriteFile(pending.DeployedCommits, tampered, 0o600))

		h.build = update.Build{Version: rel.Manifest.Version, Channel: update.Release, Number: rel.Manifest.Build, Commit: rel.Manifest.Commit}
		h.u.FinishConfirmation(t.Context(), pending)
		if !h.u.IsConfirmed() {
			t.Fatal("confirmation must not be blocked by tampered staged history")
		}
		got := queryChangelogRoute(t, h, "/api/v1/hub/changelog?lang=en")
		if got.HasUserFacingChanges || len(got.Changes) != 0 {
			t.Fatalf("tampered staged history was installed: %+v", got)
		}
	})
}

func TestLegacyPendingWithoutDeployedCommitsBackfillsOnConfirmation(t *testing.T) {
	oldCommit := strings.Repeat("1", 40)
	newCommit := strings.Repeat("2", 40)
	nonAncestorPin := strings.Repeat("9", 40)
	history := []byte(update.DeployedCommitsHeader + "\n# repo: nwverse/persona\n" +
		newCommit + " feat: First upgrade from legacy Hub populates What's New (#28238)\n" +
		oldCommit + " fix: Previous stable release (#28000)\n")
	historySum := testSHA256Hex(history)

	t.Run("legacy pending.json without deployed_commits backfills from release tag", func(t *testing.T) {
		src := updatetest.NewReleases(t)
		src.Publish("v0.28.0", map[string][]byte{
			"SHA256SUMS":               []byte(historySum + "  " + update.DeployedCommitsName + "\n"),
			update.DeployedCommitsName: history,
		}, true)

		h := newConfirmingHub(t, update.Build{Version: "0.28.0", Channel: update.Release, Number: 202612310100, Commit: newCommit})
		h.u.Client = src.Client()
		h.u.hub.Source = func() Source { return Source{URL: src.GitHub()} }
		// Also seed a stale history from the older Hub; confirmation must replace it rather than leave it empty.
		must(t, os.WriteFile(filepath.Join(h.config.Dir, update.DeployedCommitsName),
			[]byte(update.DeployedCommitsHeader+"\n# repo: nwverse/persona\n"+oldCommit+" fix: Old (#1)\n"), 0o600))

		// Realistic legacy pending.json produced by an older Hub (no deployed_commits / deployed_commits_sha256).
		legacyRaw := []byte(`{"from_version":"0.27.0","from_build":202612271200,"to_version":"0.28.0","to_build":202612310100,"started":"2026-12-31T01:00:00Z"}`)
		var pending update.Pending
		must(t, json.Unmarshal(legacyRaw, &pending))
		h.u.FinishConfirmation(t.Context(), pending)
		if !h.u.IsConfirmed() {
			t.Fatal("legacy confirmation did not complete")
		}

		got := queryChangelogRoute(t, h, "/api/v1/hub/changelog?since="+oldCommit[:12]+"&lang=en")
		if got.HeadSHA != newCommit || got.SinceSHA != oldCommit || !got.HasUserFacingChanges || got.Truncated ||
			got.SummaryStatus != changelogwire.Fallback || len(got.Changes) != 1 {
			t.Fatalf("legacy first-upgrade What's New = %+v, want 1 change with has_user_facing_changes=true", got)
		}
		nonAncestor := queryChangelogRoute(t, h, "/api/v1/hub/changelog?since="+nonAncestorPin+"&lang=en")
		if nonAncestor.HeadSHA != newCommit || nonAncestor.SinceSHA != "" || !nonAncestor.HasUserFacingChanges ||
			!nonAncestor.Truncated || len(nonAncestor.Changes) != 2 {
			t.Fatalf("legacy first-upgrade non-ancestor What's New = %+v", nonAncestor)
		}
	})

	t.Run("backfill failure never blocks confirmation and skips development updates", func(t *testing.T) {
		src := updatetest.NewReleases(t)
		// Publish mismatched checksum for v0.28.0.
		src.Publish("v0.28.0", map[string][]byte{
			"SHA256SUMS":               []byte(strings.Repeat("f", 64) + "  " + update.DeployedCommitsName + "\n"),
			update.DeployedCommitsName: history,
		}, true)
		h := newConfirmingHub(t, update.Build{Version: "0.28.0", Channel: update.Release, Number: 202612310100, Commit: newCommit})
		h.u.Client = src.Client()
		h.u.hub.Source = func() Source { return Source{URL: src.GitHub()} }
		h.u.FinishConfirmation(t.Context(), update.Pending{
			FromVersion: "0.27.0", FromBuild: 202612271200, ToVersion: "0.28.0", ToBuild: 202612310100,
			Started: time.Now().Add(-time.Second),
		})
		if !h.u.IsConfirmed() {
			t.Fatal("failed backfill blocked update confirmation")
		}

		// Development build must not hit release backfill at all.
		devSrc := updatetest.NewReleases(t)
		devHub := newConfirmingHub(t, update.Build{Version: "web-dev-222222222222-202612310100", Channel: update.Release, Number: 202612310100, Commit: newCommit})
		devHub.u.Client = devSrc.Client()
		devHub.u.hub.Source = func() Source { return Source{URL: devSrc.GitHub()} }
		devHub.u.FinishConfirmation(t.Context(), update.Pending{
			FromVersion: "0.27.0", FromBuild: 202612271200, ToVersion: devHub.build.Version, ToBuild: devHub.build.Number,
			Started:     time.Now().Add(-time.Second),
			Development: &update.DevelopmentCandidate{Branch: "main", Commit: newCommit},
		})
		if len(devSrc.Asked()) != 0 {
			t.Fatalf("development confirmation queried release source: %v", devSrc.Asked())
		}
	})

	t.Run("beta channel legacy pending backfills from pinned prerelease tag via real InstallSource", func(t *testing.T) {
		src := updatetest.NewReleases(t)
		src.Publish("v0.28.0-beta.1", map[string][]byte{
			"SHA256SUMS":               []byte(historySum + "  " + update.DeployedCommitsName + "\n"),
			update.DeployedCommitsName: history,
		}, false)
		// Publish a decoy at the moving beta-channel pointer to ensure backfill never reads it.
		decoy := []byte(update.DeployedCommitsHeader + "\n# repo: nwverse/persona\n" +
			newCommit + " feat: Moving beta pointer decoy (#99999)\n")
		src.Publish(update.BetaFeedTag, map[string][]byte{
			"SHA256SUMS":               []byte(testSHA256Hex(decoy) + "  " + update.DeployedCommitsName + "\n"),
			update.DeployedCommitsName: decoy,
		}, false)

		h := newConfirmingHub(t, update.Build{Version: "0.28.0-beta.1", Channel: update.Release, Number: 202612310100, Commit: newCommit})
		h.u.Client = src.Client()
		h.u.Settings.Source = update.ChannelBeta
		h.u.Loaded = true
		h.u.hub.Source = func() Source { return Source{URL: src.GitHub()} }

		legacyRaw := []byte(`{"from_version":"0.27.0-beta.2","from_build":202612271200,"to_version":"0.28.0-beta.1","to_build":202612310100,"started":"2026-12-31T01:00:00Z"}`)
		var pending update.Pending
		must(t, json.Unmarshal(legacyRaw, &pending))
		h.u.FinishConfirmation(t.Context(), pending)
		if !h.u.IsConfirmed() {
			t.Fatal("beta legacy confirmation did not complete")
		}
		asked := src.Asked()
		wantPaths := []string{
			updatetest.TagPath("v0.28.0-beta.1", "SHA256SUMS"),
			updatetest.TagPath("v0.28.0-beta.1", update.DeployedCommitsName),
		}
		if len(asked) != len(wantPaths) || asked[0] != wantPaths[0] || asked[1] != wantPaths[1] {
			t.Fatalf("beta backfill requests = %v, want exact pinned tag %v", asked, wantPaths)
		}
		got := queryChangelogRoute(t, h, "/api/v1/hub/changelog?since="+oldCommit[:12]+"&lang=en")
		if got.HeadSHA != newCommit || got.SinceSHA != oldCommit || !got.HasUserFacingChanges || len(got.Changes) != 1 ||
			strings.Contains(got.Changes[0].Title, "decoy") {
			t.Fatalf("beta legacy first-upgrade What's New = %+v", got)
		}
	})
}

func TestPreDownloadManifestDigestRejectionDoesNotFallBackToLegacyBackfill(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the programs are shell scripts")
	}
	oldCommit := strings.Repeat("1", 40)
	newCommit := strings.Repeat("2", 40)
	bodyB := []byte(update.DeployedCommitsHeader + "\n# repo: nwverse/persona\n" +
		newCommit + " feat: Unapproved history B (#28238)\n" +
		oldCommit + " fix: Previous stable (#28000)\n")
	digestA := strings.Repeat("a", 64)

	src := updatetest.NewReleases(t)
	// latest.json commits to digest A, while SHA256SUMS and deployed-commits.txt serve digest B with matching head commit.
	rel := publishReleaseChangelogFixture(t, src, releaseChangelogFixture{
		version:         "0.28.0",
		commit:          newCommit,
		build:           202612310200,
		deployedCommits: bodyB,
		manifestDeployedCommits: &update.File{
			Name:   update.DeployedCommitsName,
			Size:   int64(len(bodyB)),
			SHA256: digestA,
		},
	})

	h := newConfirmingHub(t, update.Build{Version: "0.27.0", Channel: update.Release, Number: 202612271200, Commit: oldCommit})
	target := filepath.Join(h.config.Dir, "bin", "personad")
	must(t, os.MkdirAll(filepath.Dir(target), 0o700))
	must(t, os.WriteFile(target, []byte("old-binary"), 0o700))
	h.u.Client = src.Client()
	h.u.hub.Source = func() Source { return Source{URL: src.GitHub()} }
	h.u.Target = func() (string, error) { return target, nil }
	h.u.Self = func() (string, error) { return target, nil }

	deps := h.u.PrepareDeps()
	deps.Unreplaced = func(*update.Published) error { return nil }
	sel := NewSelection(rel)
	artifacts, err := Prepare(t.Context(), sel, PolicyFor(sel), false, deps)
	if err != nil {
		t.Fatalf("Prepare must fail-open when manifest digest disagrees with SHA256SUMS: %v", err)
	}
	if artifacts.deployedCommits != "" || !artifacts.deployedCommitsHandled {
		t.Fatalf("expected rejected history with handled=true, got path=%q handled=%t", artifacts.deployedCommits, artifacts.deployedCommitsHandled)
	}
	plan := PlanSwitch(artifacts, target, installupgrade.CutoverPlan{}, nil)
	txn := NewSwitch(SwitchDeps{
		Rollback:     RollbackDeps{Dir: h.u.Dir, ConfigDir: h.config.Dir, Logf: h.u.hub.Logf, Exec: func(string) error { return nil }},
		From:         update.Pending{FromVersion: "0.27.0", FromBuild: 202612271200, Started: time.Now().Add(-time.Second)},
		Self:         func() (string, error) { return target, nil },
		PauseWriters: func(context.Context) error { return nil },
		Resume:       func() {},
		Restarting:   func() {},
		Handover:     func(context.Context, string, int64) (error, error) { return nil, nil },
	}, plan)
	if waitAgain, err := txn.Run(t.Context()); waitAgain || err != nil {
		t.Fatalf("SwitchTxn.Run: waitAgain=%t err=%v", waitAgain, err)
	}
	var pending update.Pending
	ok, err := update.Load(update.PendingPath(h.u.Dir), &pending)
	if err != nil || !ok || pending.DeployedCommits != "" || !pending.DeployedCommitsHandled {
		t.Fatalf("pending.json = %+v (ok=%t err=%v), want empty DeployedCommits with DeployedCommitsHandled=true", pending, ok, err)
	}
	askedBeforeConfirm := len(src.Asked())

	h.build = update.Build{Version: rel.Manifest.Version, Channel: update.Release, Number: rel.Manifest.Build, Commit: rel.Manifest.Commit}
	h.u.FinishConfirmation(t.Context(), pending)
	if !h.u.IsConfirmed() {
		t.Fatal("confirmation did not succeed")
	}
	if len(src.Asked()) != askedBeforeConfirm {
		t.Fatalf("confirmation unexpectedly ran legacy backfill after pre-download rejection: %v", src.Asked()[askedBeforeConfirm:])
	}
	if _, err := os.Stat(filepath.Join(h.config.Dir, update.DeployedCommitsName)); !os.IsNotExist(err) {
		t.Fatalf("rejected history B was installed on disk: stat err=%v", err)
	}
}

func TestPreDownloadDeployedCommitsShortTimeoutDoesNotBlockUpgrade(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the programs are shell scripts")
	}
	prevTimeout := deployedCommitsDownloadTimeout
	deployedCommitsDownloadTimeout = 50 * time.Millisecond
	t.Cleanup(func() { deployedCommitsDownloadTimeout = prevTimeout })

	oldCommit := strings.Repeat("1", 40)
	newCommit := strings.Repeat("2", 40)
	own := runtime.GOOS + "-" + runtime.GOARCH
	binName := "personad-" + own + ".gz"
	binBody := []byte("#!/bin/sh\necho 0.28.0\necho 'channel release, build 202612310200'\n")
	gz := testGzipRelease(t, binBody)
	history := []byte(update.DeployedCommitsHeader + "\n# repo: nwverse/persona\n" +
		newCommit + " feat: Slow history (#28238)\n")
	historySum := testSHA256Hex(history)

	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, binName), gz, 0o600))
	must(t, os.WriteFile(filepath.Join(dir, update.DeployedCommitsName), history, 0o600))
	m, err := update.BuildManifest(dir, update.Manifest{
		Version:           "0.28.0",
		Build:             202612310200,
		Commit:            newCommit,
		Protocol:          proto.Protocol,
		MinClientProtocol: proto.MinClientProtocol,
		MinAppBuild:       proto.MinAppBuild,
	})
	must(t, err)

	for _, stallPath := range []string{"/dl/SHA256SUMS", "/dl/" + update.DeployedCommitsName} {
		t.Run("stalls on "+stallPath, func(t *testing.T) {
			unblock := make(chan struct{})
			t.Cleanup(func() { close(unblock) })
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == stallPath {
					select {
					case <-r.Context().Done():
					case <-unblock:
					}
					return
				}
				switch r.URL.Path {
				case "/dl/" + binName:
					_, _ = w.Write(gz)
				case "/dl/SHA256SUMS":
					_, _ = w.Write([]byte(historySum + "  " + update.DeployedCommitsName + "\n"))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)

			h := newConfirmingHub(t, update.Build{Version: "0.27.0", Channel: update.Release, Number: 202612271200, Commit: oldCommit})
			target := filepath.Join(h.config.Dir, "bin", "personad")
			must(t, os.MkdirAll(filepath.Dir(target), 0o700))
			must(t, os.WriteFile(target, []byte("old-binary"), 0o700))
			h.u.Client = srv.Client()
			h.u.Target = func() (string, error) { return target, nil }
			h.u.Self = func() (string, error) { return target, nil }

			deps := h.u.PrepareDeps()
			deps.InstallSource = func(*update.Manifest) (Source, error) { return Source{URL: srv.URL + "/dl"}, nil }
			deps.Unreplaced = func(*update.Published) error { return nil }
			sel := NewSelection(&update.Published{Manifest: m, Source: srv.URL + "/dl"})
			artifacts, err := Prepare(t.Context(), sel, PolicyFor(sel), false, deps)
			if err != nil {
				t.Fatalf("Prepare must succeed despite slow history download: %v", err)
			}
			if artifacts.hub == "" || artifacts.deployedCommits != "" || !artifacts.deployedCommitsHandled {
				t.Fatalf("unexpected artifacts after timeout: hub=%q dc=%q handled=%t", artifacts.hub, artifacts.deployedCommits, artifacts.deployedCommitsHandled)
			}
			staged := StagedDir(h.u.Dir, m.Build)
			if _, err := os.Stat(filepath.Join(staged, update.DeployedCommitsName)); !os.IsNotExist(err) {
				t.Fatalf("timed-out history left staged file behind: err=%v", err)
			}
			if left, _ := filepath.Glob(filepath.Join(staged, ".*.tmp")); len(left) != 0 {
				t.Fatalf("timed-out history left temp files behind: %v", left)
			}
		})
	}
}
