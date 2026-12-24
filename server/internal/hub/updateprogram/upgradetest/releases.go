package upgradetest

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/changelogwire"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/update/updatetest"
)

// PinnedNodePlatform is the extra node platform published by PinnedRelease.
const PinnedNodePlatform = "plan9-arm"

// ReleaseProgram is a shell stub that answers version -v like a Hub binary.
func ReleaseProgram(version string, build int64, pad string) []byte {
	return []byte(fmt.Sprintf("#!/bin/sh\n%secho %s\necho 'channel release, build %d'\n", pad, version, build))
}

// PinnedRelease publishes the Hub programs, an extra node package, and their manifest.
func PinnedRelease(t *testing.T, version string, build int64, pad string) map[string][]byte {
	t.Helper()
	own := runtime.GOOS + "-" + runtime.GOARCH
	files := map[string][]byte{}
	file := func(name string, body []byte) update.File {
		var packed bytes.Buffer
		zw := gzip.NewWriter(&packed)
		_, _ = zw.Write(body)
		_ = zw.Close()
		served := update.ThisEdition.Served(name)
		files[served] = packed.Bytes()
		f := update.File{Name: name, Size: int64(packed.Len()), SHA256: fmt.Sprintf("%x", sha256.Sum256(packed.Bytes())),
			BinarySHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
		if update.ThisEdition.Marker() != "" {
			f.Served = served
		}
		return f
	}
	program := ReleaseProgram(version, build, pad)
	m := update.Manifest{Version: version, Build: build, Protocol: proto.Protocol, Released: time.Now().UTC().Truncate(time.Second), Edition: update.ThisEdition.Marker(),
		Files: map[string]update.File{
			own:                file("personad-"+own+".gz", program),
			PinnedNodePlatform: file("personad-"+PinnedNodePlatform+".gz", []byte("node build of "+version+"\n"+pad)),
		},
		Programs: map[string]map[string]update.File{"persona-hub": {own: file("persona-hub-"+own+".gz", program)}}}
	var err error
	files[update.FeedName(update.ThisEdition)], err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func addReleaseHistory(t *testing.T, files map[string][]byte, head, history string) {
	t.Helper()
	feed := update.FeedName(update.ThisEdition)
	m, err := update.ParseManifest(files[feed])
	if err != nil {
		t.Fatal(err)
	}
	m.Commit = head
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(history)))
	m.DeployedCommits = &update.File{Name: update.DeployedCommitsName, Size: int64(len(history)), SHA256: digest, BinarySHA256: digest}
	files[feed], err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	files[update.DeployedCommitsName] = []byte(history)
}

const changelogReleaseVersion = "0.14.0"
const changelogReleaseBuild int64 = 202612080925

func requireShellReleaseFixture(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the release binaries are shell scripts")
	}
}

// ChangelogUpgrade serves a release and tracks the expected history across a handover retry.
type ChangelogUpgrade struct {
	Source         *updatetest.Releases
	Build          update.Build
	PreviousCommit string
	previous       string
	history        string
	handovers      int
}

func NewChangelogUpgrade(t *testing.T) *ChangelogUpgrade {
	t.Helper()
	requireShellReleaseFixture(t)
	source := updatetest.NewReleases(t)
	build := update.Make(changelogReleaseVersion, update.Release, fmt.Sprint(changelogReleaseBuild), source.GitHub())
	build.Commit = strings.Repeat("b", 40)
	previous := strings.Repeat("a", 40)
	header := update.DeployedCommitsHeader + "\n# repo: example/persona\n"
	previousChange := previous + " fix: Prior build (#41)\n"
	history := header + build.Commit + " feat: Show what's new after upgrades (#42)\n" + previousChange
	files := PinnedRelease(t, build.Version, build.Number, "")
	addReleaseHistory(t, files, build.Commit, history)
	source.Publish("v"+build.Version, files, true)
	return &ChangelogUpgrade{Source: source, Build: build, PreviousCommit: previous, previous: header + previousChange, history: history}
}

// SeedHistoryAndRetryHandover simulates a busy first handover while the previous history is installed.
func (u *ChangelogUpgrade) SeedHistoryAndRetryHandover(t *testing.T, dir string) func(context.Context, string, int64) error {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, update.DeployedCommitsName), []byte(u.previous), 0o600); err != nil {
		t.Fatal(err)
	}
	return func(context.Context, string, int64) error {
		u.handovers++
		if u.handovers == 1 {
			return hubedge.ErrBusy
		}
		return nil
	}
}

func (u *ChangelogUpgrade) PublishNewer(t *testing.T) {
	t.Helper()
	u.Source.Publish("v0.14.1", PinnedRelease(t, "0.14.1", u.Build.Number+1, "# newer\n"), true)
}

func (u *ChangelogUpgrade) CheckStaged(t *testing.T, target, stateDir, updateDir string) update.Pending {
	t.Helper()
	if u.handovers != 2 {
		t.Fatalf("handover attempts = %d, want 2", u.handovers)
	}
	checkFile(t, target, ReleaseProgram(u.Build.Version, u.Build.Number, ""))
	checkFile(t, filepath.Join(stateDir, update.DeployedCommitsName), []byte(u.previous))
	return completedInstall(t, updateDir)
}

func (u *ChangelogUpgrade) CheckChangelog(t *testing.T, handler http.Handler, token, dir string) {
	t.Helper()
	for _, query := range []struct {
		suffix  string
		changes int
	}{{"", 2}, {"?since=" + u.PreviousCommit, 1}} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/hub/changelog"+query.suffix, nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer "+token)
		// Current main enforces the client protocol floor in admission; the changelog request stands in for a
		// first-party client and must present the same protocol headers the other route tests send.
		r.Header.Set("X-Persona-Client-Protocol", fmt.Sprint(proto.MinClientProtocol))
		r.Header.Set("X-Persona-Min-Hub-Protocol", fmt.Sprint(proto.Protocol))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("changelog %q status %d: %s", query.suffix, w.Code, w.Body)
		}
		var got changelogwire.Response
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.HeadSHA != u.Build.Commit || !got.HasUserFacingChanges || got.SummaryStatus != changelogwire.Fallback ||
			len(got.Changes) != query.changes || got.Changes[0].PRNumber != 42 {
			t.Fatalf("changelog %q = %+v", query.suffix, got)
		}
	}
	checkFile(t, filepath.Join(dir, update.DeployedCommitsName), []byte(u.history))
	want := []string{updatetest.TagPath("v"+u.Build.Version, update.DeployedCommitsName)}
	if fetched := u.Source.Fetched(update.DeployedCommitsName); !slices.Equal(fetched, want) {
		t.Fatalf("history fetched from %v, want %v", fetched, want)
	}
}

// CheckUnavailableHistory runs the actual Hub install against releases with absent or invalid history.
func CheckUnavailableHistory(t *testing.T, install func(t *testing.T, source *updatetest.Releases) (target, updateDir string)) {
	t.Helper()
	requireShellReleaseFixture(t)
	const version, build = changelogReleaseVersion, changelogReleaseBuild
	head := strings.Repeat("b", 40)
	history := update.DeployedCommitsHeader + "\n# repo: example/persona\n" + head + " feat: New release (#42)\n"
	wrongHead := strings.Replace(history, head, strings.Repeat("c", 40), 1)
	for _, test := range []struct {
		name, listed, served string
	}{
		{name: "historical release"},
		{name: "missing asset", listed: history},
		{name: "bad checksum", listed: history, served: strings.Replace(history, "#42", "#43", 1)},
		{name: "different commit", listed: wrongHead, served: wrongHead},
	} {
		t.Run(test.name, func(t *testing.T) {
			src := updatetest.NewReleases(t)
			files := PinnedRelease(t, version, build, "")
			if test.listed != "" {
				addReleaseHistory(t, files, head, test.listed)
				if test.served == "" {
					delete(files, update.DeployedCommitsName)
				} else {
					files[update.DeployedCommitsName] = []byte(test.served)
				}
			}
			src.Publish("v"+version, files, true)
			target, updateDir := install(t, src)
			checkFile(t, target, ReleaseProgram(version, build, ""))
			if pending := completedInstall(t, updateDir); pending.DeployedCommits != nil {
				t.Fatalf("unverified history in the install marker: %+v", pending.DeployedCommits)
			}
			staged := filepath.Join(updateDir, fmt.Sprint(build), update.DeployedCommitsName)
			if _, err := os.Stat(staged); !os.IsNotExist(err) {
				t.Fatalf("unverified release history staged: %v", err)
			}
			if got := src.Fetched(update.DeployedCommitsName); (len(got) != 0) != (test.listed != "") {
				t.Fatalf("history fetched from %v", got)
			}
		})
	}
}

func checkFile(t *testing.T, path string, want []byte) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s = %q, %v", filepath.Base(path), got, err)
	}
}

func completedInstall(t *testing.T, dir string) update.Pending {
	t.Helper()
	var pending update.Pending
	if ok, err := update.Load(update.PendingPath(dir), &pending); err != nil || !ok || !pending.InstallComplete {
		t.Fatalf("read completed install marker: %+v, %t, %v", pending, ok, err)
	}
	return pending
}
