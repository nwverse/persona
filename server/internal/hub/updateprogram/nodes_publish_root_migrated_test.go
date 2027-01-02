package updateprogram_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/update"
)

// publishNodesForTest runs the same confirmed-release publisher as the Hub updater with an explicit node directory.
// The root only supplied identity.NodeBinaryDir, the configured AutoUpdateNodes switch and its discard logger.
func publishNodesForTest(t *testing.T, nodes, staged, from, version string, autoUpdate bool, development *update.DevelopmentCandidate) error {
	t.Helper()
	t.Setenv("PERSONA_NODE_BINARIES", nodes)
	return updateprogram.PublishConfirmedNodes(update.Pending{
		Nodes: staged, FromVersion: from, Development: development,
	}, nodes, version, update.Build{}, func() bool { return autoUpdate }, func(string, ...any) {})
}

// With node updates on, the release's builds replace those of the platforms it carries. A build of a platform it does
// not carry (Windows next to a release published without it, as up to 0.9.1) stayed unlabelled and passed for the new
// hub's version: Redeploy sent it and the node refused it at its self-check (#12958). It goes aside, so the manager
// fetches the build of the hub's version from its release, or says there is none.
func TestUpdateNodesSetsAsideWhatTheReleaseDoesNotCarry(t *testing.T) {
	nodes := t.TempDir()
	t.Setenv("PERSONA_NODE_BINARIES", nodes)
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(nodes, "personad-linux-amd64", "v1 linux")
	write(nodes, "personad-windows-amd64.exe", "v1 windows")
	write(nodes, "personad-windows-arm64", "older windows, named before .exe was kept")
	write(nodes, "personad-darwin-arm64", "a release's build")
	write(nodes, "personad-darwin-arm64.version", "v0-202611010000\n") // labelled: says what it is, stays
	staged := t.TempDir()
	write(staged, "personad-linux-amd64", "v2 linux")

	if err := publishNodesForTest(t, nodes, staged, "v1", "v2", true, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(nodes, "personad-linux-amd64")); string(b) != "v2 linux" {
		t.Fatalf("the release's build: %q", b)
	}
	for _, name := range []string{"personad-windows-amd64.exe", "personad-windows-arm64"} {
		if _, err := os.Stat(filepath.Join(nodes, name)); !os.IsNotExist(err) {
			t.Errorf("%s of v1 still passes for v2: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(nodes, name+".prev")); err != nil {
			t.Errorf("%s was not set aside: %v", name, err)
		}
	}
	for _, kept := range []string{"personad-darwin-arm64", "personad-darwin-arm64.version"} {
		if _, err := os.Stat(filepath.Join(nodes, kept)); err != nil {
			t.Errorf("%s: %v", kept, err)
		}
	}
}

// The hub's earlier update published a platform that this one leaves out, labelled with that version. The manager knows
// such a build by the package index, which now names the new version: still labelled, it would pass for one the owner
// pinned by hand, and a computer of that platform added later would get the old version (#52680).
func TestUpdateNodesSetsAsideWhatAnEarlierUpdatePublished(t *testing.T) {
	nodes := t.TempDir()
	t.Setenv("PERSONA_NODE_BINARIES", nodes)
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(from, version string, number int64, names ...string) {
		t.Helper()
		staged := t.TempDir()
		for _, name := range names {
			write(staged, name, version+" "+name)
		}
		if err := updateprogram.PublishConfirmedNodes(update.Pending{Nodes: staged, FromVersion: from}, nodes, version,
			update.Build{Number: number, Commit: "fixture"}, func() bool { return true }, t.Logf); err != nil {
			t.Fatal(err)
		}
	}
	publish("v0", "v1", 1, "personad-linux-amd64", "personad-windows-arm64.exe", "persona-node-windows-arm64.exe")
	write(nodes, "personad-darwin-arm64", "pinned by hand")
	write(nodes, "personad-darwin-arm64.version", "v0-custom\n")

	publish("v1", "v1", 1, "personad-linux-amd64") // the same version again: its builds stay
	if b, err := os.ReadFile(filepath.Join(nodes, "personad-windows-arm64.exe.version")); err != nil || string(b) != "v1\n" {
		t.Fatalf("a reinstall of the same version unlabelled its own build: %q %v", b, err)
	}

	publish("v1", "v2", 2, "personad-linux-amd64")
	for _, gone := range []string{"personad-windows-arm64.exe", "personad-windows-arm64.exe.version"} {
		if _, err := os.Stat(filepath.Join(nodes, gone)); !os.IsNotExist(err) {
			t.Errorf("%s of v1 still passes for a build to send: %v", gone, err)
		}
	}
	for name, want := range map[string]string{
		"personad-windows-arm64.exe.prev":        "v1 personad-windows-arm64.exe",
		"persona-node-windows-arm64.exe.version": "v1\n", // only ever used with the hub's own version beside it
		"personad-darwin-arm64":                  "pinned by hand",
		"personad-darwin-arm64.version":          "v0-custom\n",
		"personad-linux-amd64":                   "v2 personad-linux-amd64",
		"personad-linux-amd64.version":           "v2\n",
	} {
		if b, err := os.ReadFile(filepath.Join(nodes, name)); err != nil || string(b) != want {
			t.Errorf("%s: %q %v, want %q", name, b, err, want)
		}
	}

	write(nodes, update.PackageIndex, "{damaged")
	publish("v2", "v3", 3, "personad-linux-amd64")
	if b, err := os.ReadFile(filepath.Join(nodes, "personad-linux-amd64.version")); err != nil || string(b) != "v3\n" {
		t.Errorf("a damaged index kept the update from publishing: %q %v", b, err)
	}
}

// A file under the daemon's old name is an earlier update's only when it is a personad build of that platform. Any other
// one is the owner's: it keeps its version file, even one that says the version this hub published (#52680).
func TestUpdateNodesKeepsAForeignFileUnderTheOldName(t *testing.T) {
	nodes := t.TempDir()
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	src := t.TempDir()
	write(src, "go.mod", "module github.com/nwverse/persona/server\n\ngo 1.21\n")
	if err := os.MkdirAll(filepath.Join(src, "cmd", "personad"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(src, "cmd/personad/main.go", "package main\n\nfunc main() {}\n")
	foreign, ours := compat.DaemonBinary+"-windows-amd64.exe", compat.DaemonBinary+"-linux-arm64"
	build := exec.Command("go", "build", "-buildvcs=false", "-o", filepath.Join(nodes, ours), "./cmd/personad")
	build.Dir, build.Env = src, append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0", "GOFLAGS=", "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	built, err := os.ReadFile(filepath.Join(nodes, ours))
	if err != nil {
		t.Fatal(err)
	}
	write(nodes, foreign, "the owner's own file")
	write(nodes, foreign+".version", "v1\n")
	write(nodes, ours+".version", "v1\n")
	write(nodes, update.PackageIndex, `{"version":"v1"}`)
	staged := t.TempDir()
	write(staged, "personad-linux-amd64", "v2 linux")
	if err := publishNodesForTest(t, nodes, staged, "v1", "v2", true, nil); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{foreign: "the owner's own file", foreign + ".version": "v1\n"} {
		if b, err := os.ReadFile(filepath.Join(nodes, name)); err != nil || string(b) != want {
			t.Errorf("%s: %q %v, want %q", name, b, err, want)
		}
	}
	for _, gone := range []string{ours, ours + ".version"} {
		if _, err := os.Stat(filepath.Join(nodes, gone)); !os.IsNotExist(err) {
			t.Errorf("%s of v1 still passes for a build to send: %v", gone, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(nodes, ours+".prev")); err != nil || !bytes.Equal(b, built) {
		t.Errorf("the build set aside is not the one that was there: %d bytes %v, want %d", len(b), err, len(built))
	}
}

// What this hub did not publish, or cannot read, neither changes nor keeps the update's packages from going in: only
// a regular version file beside a build of Persona's can be one an earlier update wrote (#52680).
func TestUpdateNodesPublishesBesideVersionFilesItDidNotWrite(t *testing.T) {
	const canonical, next = "personad-windows-arm64.exe", "personad-linux-amd64"
	foreign := compat.DaemonBinary + "-windows-amd64.exe"
	unreadable := func(t *testing.T, path string) {
		t.Helper()
		if os.Geteuid() == 0 {
			t.Skip("root reads every file")
		}
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
	}
	link := func(t *testing.T, path string) {
		t.Helper()
		target := filepath.Join(t.TempDir(), "label")
		if err := errors.Join(os.Remove(path), os.WriteFile(target, []byte("v1\n"), 0o644), os.Symlink(target, path)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, file string // file is labelled v1, the version in the index
		edit       func(t *testing.T, nodes, label string)
		refused    bool
	}{
		{name: "a directory beside a foreign file", file: foreign, edit: func(t *testing.T, _, label string) {
			if err := errors.Join(os.Remove(label), os.Mkdir(label, 0o755)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a link beside a foreign file", file: foreign, edit: func(t *testing.T, _, label string) { link(t, label) }},
		{name: "an unreadable label of a foreign file", file: foreign, edit: func(t *testing.T, _, label string) { unreadable(t, label) }},
		{name: "an unreadable foreign file", file: foreign, edit: func(t *testing.T, nodes, _ string) { unreadable(t, filepath.Join(nodes, foreign)) }},
		{name: "a link beside a build the update leaves out", file: canonical, edit: func(t *testing.T, _, label string) { link(t, label) }},
		{name: "a link beside a build the update replaces", file: next, refused: true, edit: func(t *testing.T, _, label string) { link(t, label) }},
		{name: "an unreadable index", file: foreign, edit: func(t *testing.T, nodes, _ string) { unreadable(t, filepath.Join(nodes, update.PackageIndex)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodes, staged := t.TempDir(), t.TempDir()
			label := filepath.Join(nodes, tc.file+".version")
			for path, body := range map[string]string{
				filepath.Join(nodes, tc.file): "v1 build", label: "v1\n",
				filepath.Join(nodes, update.PackageIndex): `{"version":"v1"}`, filepath.Join(staged, next): "v2 linux",
			} {
				if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			tc.edit(t, nodes, label)
			before, err := os.Lstat(label)
			if err != nil {
				t.Fatal(err)
			}
			err = publishNodesForTest(t, nodes, staged, "v1", "v2", true, nil)
			if (err != nil) != tc.refused {
				t.Fatalf("published: %v, want it refused: %t", err, tc.refused)
			}
			if after, err := os.Lstat(label); err != nil || !os.SameFile(before, after) {
				t.Errorf("the version file was replaced or removed: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(nodes, tc.file)); err != nil {
				t.Errorf("the file itself: %v", err)
			}
			if b, _ := os.ReadFile(filepath.Join(nodes, next)); !tc.refused && string(b) != "v2 linux" {
				t.Errorf("the update's package was not published: %q", b)
			}
		})
	}
}

// A hub that updated itself alone sets aside the unlabelled node builds of its previous version: the manager would
// hand them out as the hub's own version, and Redeploy would put the old node back (#1825).
func TestHubOnlyUpdateSetsAsideOldNodeBuilds(t *testing.T) {
	nodes := t.TempDir()
	t.Setenv("PERSONA_NODE_BINARIES", nodes)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(nodes, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("personad-linux-arm64", "v1 build")           // left by the last deploy: passes for the hub's version
	write("personad-darwin-arm64", "a release's build") // labelled: says what it is, stays
	write("personad-darwin-arm64.version", "v1-202611010000\n")
	write("persona-node-linux-arm64", "persona-node") // only ever used with a matching version file
	write("persona-node-linux-arm64.version", "v1\n")
	write("personad-linux-arm64.gz", "an archive") // not a build

	if err := publishNodesForTest(t, nodes, "", "v2", "v2", false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(nodes, "personad-linux-arm64")); err != nil {
		t.Fatalf("a reinstall of the same version moved the hub's own build: %v", err)
	}

	if err := publishNodesForTest(t, nodes, "", "v1", "v2", false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(nodes, "personad-linux-arm64")); !os.IsNotExist(err) {
		t.Fatalf("the v1 build still passes for v2: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(nodes, "personad-linux-arm64.prev")); err != nil || string(b) != "v1 build" {
		t.Fatalf("set aside: %q %v", b, err)
	}
	for _, kept := range []string{"personad-darwin-arm64", "personad-darwin-arm64.version", "persona-node-linux-arm64",
		"persona-node-linux-arm64.version", "personad-linux-arm64.gz"} {
		if _, err := os.Stat(filepath.Join(nodes, kept)); err != nil {
			t.Errorf("%s: %v", kept, err)
		}
	}

	// Node updates on: the release's builds replace them (TestUpdateNodesBinariesInPlace), and one the release does not
	// bring goes aside all the same (TestUpdateNodesSetsAsideWhatTheReleaseDoesNotCarry).
	write("personad-linux-amd64", "v2 build")
	if err := publishNodesForTest(t, nodes, "", "v2", "v3", true, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(nodes, "personad-linux-amd64")); !os.IsNotExist(err) {
		t.Fatalf("the v2 build still passes for v3 with node updates on: %v", err)
	}
}

// Once confirmed, the release's node binaries go where "Redeploy" takes them (deploy.go), and only machines whose
// node is another build, reached through the hub, are redeployed: never the hub's own machine.
func TestUpdateNodesBinariesInPlace(t *testing.T) {
	nodes := t.TempDir()
	t.Setenv("PERSONA_NODE_BINARIES", nodes)
	staged := t.TempDir()
	os.WriteFile(filepath.Join(staged, "personad-darwin-arm64"), []byte("node for macs"), 0o755)
	os.WriteFile(filepath.Join(staged, "personad-darwin-arm64.gz"), []byte("the download"), 0o644)
	os.WriteFile(filepath.Join(nodes, "personad-darwin-arm64"), []byte("old node"), 0o755)
	// What the old one was said to be (docs/operations/docker.md "Node builds"): not the release's, so it goes with it.
	os.WriteFile(filepath.Join(nodes, "personad-darwin-arm64.version"), []byte("v1-202611010000\n"), 0o644)
	if err := publishNodesForTest(t, nodes, staged, "", "v2", true, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(nodes, "personad-darwin-arm64")); string(b) != "node for macs" {
		t.Fatalf("node binary %q", b)
	}
	if _, err := os.Stat(filepath.Join(nodes, "personad-darwin-arm64.gz")); !os.IsNotExist(err) {
		t.Fatal("the download itself went in with the binaries")
	}
	if b, err := os.ReadFile(filepath.Join(nodes, "personad-darwin-arm64.version")); err != nil || string(b) != "v2\n" {
		t.Fatalf("package version = %q, %v", b, err)
	}
}

func TestDevelopmentRejectsUnrebuiltPackagesThatCannotBeSetAside(t *testing.T) {
	nodes := t.TempDir()
	stale := filepath.Join(nodes, "personad-windows-amd64")
	if err := os.WriteFile(stale, []byte("old package"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stale+".prev", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := publishNodesForTest(t, nodes, t.TempDir(), "previous-version", "v2", false, &update.DevelopmentCandidate{}); err == nil {
		t.Fatal("accepted stale packages that still claim the new version")
	}
}

func TestDevelopmentBackupKeepsUnstagedPackageIdentity(t *testing.T) {
	for _, broken := range []bool{false, true} {
		t.Run(fmt.Sprint(broken), func(t *testing.T) {
			dir, staged := t.TempDir(), t.TempDir()
			write := func(path, data string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(dir, "personad-linux-arm64"), "retained unlabelled")
			write(filepath.Join(dir, "personad-windows-amd64"), "retained labelled")
			write(filepath.Join(dir, "personad-windows-amd64.version"), "explicit-old-version\n")
			write(filepath.Join(staged, "personad-linux-amd64"), "saved package")
			if broken {
				write(filepath.Join(dir, "personad-linux-arm64.version"), "")
			}
			err := publishNodesForTest(t, dir, staged, "before-rollback", "saved-hub-version", false, &update.DevelopmentCandidate{BackupID: "snapshot-fixture"})
			if broken {
				if err == nil {
					t.Fatal("accepted an unknown retained version")
				}
				if _, err := os.Stat(filepath.Join(staged, "personad-linux-amd64")); err != nil {
					t.Fatal("lost staging", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for name, want := range map[string]string{
				"personad-linux-arm64":           "retained unlabelled",
				"personad-linux-arm64.version":   "before-rollback\n",
				"personad-windows-amd64":         "retained labelled",
				"personad-windows-amd64.version": "explicit-old-version\n",
				"personad-linux-amd64":           "saved package",
			} {
				if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
					t.Fatal(name, string(got), err)
				}
			}
		})
	}
}

func TestNodePolicyPreservesManagedReleaseTrees(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled", true: "enabled"}[enabled], func(t *testing.T) {
			root, staged := t.TempDir(), t.TempDir()
			old := filepath.Join(root, "release-old")
			if err := os.Mkdir(old, 0o755); err != nil {
				t.Fatal(err)
			}
			name := "personad-linux-amd64"
			for _, suffix := range []string{"", ".version", ".prev", ".gz"} {
				if err := os.WriteFile(filepath.Join(old, name+suffix), []byte("immutable"+suffix), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(root, "nodes")
			if err := os.Symlink(old, link); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(staged, name), []byte("new release"), 0o755); err != nil {
				t.Fatal(err)
			}
			_ = publishNodesForTest(t, link, staged, "old", "new", enabled, nil)
			for _, suffix := range []string{"", ".version", ".prev", ".gz"} {
				got, err := os.ReadFile(filepath.Join(old, name+suffix))
				if err != nil || string(got) != "immutable"+suffix {
					t.Fatalf("release changed: %s %s %v", suffix, got, err)
				}
			}
			if got, err := os.Readlink(link); err != nil || got != old {
				t.Fatalf("pointer changed: %s %v", got, err)
			}
			if got, err := os.ReadFile(filepath.Join(staged, name)); err != nil || string(got) != "new release" {
				t.Fatal("candidate changed", err)
			}
		})
	}
}
