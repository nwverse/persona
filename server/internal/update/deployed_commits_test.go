package update

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/update/updatetest"
)

const (
	oldHub   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	newHub   = "cccccccccccccccccccccccccccccccccccccccc"
	mergeSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func TestParseDeployedCommits(t *testing.T) {
	l := parseDeployedCommits(DeployedCommitsHeader + "\n# repo: Owner/Repo.git\n" +
		newHub + " feat: the newest (#12)\n" +
		mergeSHA + " Merge pull request #9 from someone/branch\n" +
		oldHub + " fix: an older one (#12)\n" +
		"not a line\n")
	if l == nil || l.repo != "owner/repo" || l.head != newHub || len(l.history) != 3 {
		t.Fatalf("%+v", l)
	}
	if l.prs[12] != (deploymentReceipt{sha: newHub}) || l.prs[9] != (deploymentReceipt{sha: mergeSHA}) || len(l.prs) != 2 {
		t.Fatalf("prs %+v", l.prs)
	}
	if !l.runs(newHub[:9]) || !l.runs(strings.ToUpper(newHub)) || l.runs(oldHub) || l.runs("cccc") {
		t.Fatal("runs")
	}
	for _, bad := range []string{"", "# repo: o/r\n" + newHub + " x (#1)\n", DeployedCommitsHeader + "\n" + newHub + " x (#1)\n",
		DeployedCommitsHeader + "\n# repo: o/r\n"} {
		if parseDeployedCommits(bad) != nil {
			t.Errorf("read %q as a file", bad)
		}
	}
}

func TestDeployedCommitsPRHeads(t *testing.T) {
	head, unlisted := strings.Repeat("d", 40), strings.Repeat("e", 40)
	l := parseDeployedCommits(DeployedCommitsHeader + "\n# repo: o/r\n# pr: 31 " + strings.ToUpper(head) + "\n# pr: #32 " + unlisted +
		"\n# pr: 9 " + oldHub + "\n# pr: x " + head + "\n" +
		newHub + " Merge branch 'fix/31-thing' into local\n" +
		head + " feat: the open PR's head\n" +
		mergeSHA + " Merge pull request #9 from someone/branch\n" +
		oldHub + " fix: an older one (#12)\n")
	if l == nil || l.head != newHub || len(l.history) != 4 {
		t.Fatalf("%+v", l)
	}
	if l.prs[31] != (deploymentReceipt{sha: head, byHead: true}) ||
		l.prs[9] != (deploymentReceipt{sha: mergeSHA}) || l.prs[12] != (deploymentReceipt{sha: oldHub}) || len(l.prs) != 3 {
		t.Fatalf("prs %+v", l.prs)
	}
}

type baseForgeStub struct {
	contains map[[2]string]bool // base, head → contains
	found    map[[2]string]bool
	err      error
	calls    int
}

func (f *baseForgeStub) Contains(_ context.Context, _ string, base, head string) (bool, bool, error) {
	f.calls++
	if f.err != nil {
		return false, false, f.err
	}
	key := [2]string{base, head}
	return f.contains[key], f.found[key], nil
}

// A merged PR whose merge commit fell outside the listed history window is still in a local integration build when
// the manifest records the upstream base that lists the merge.
func TestResolveUncertainDeployByBase(t *testing.T) {
	const (
		merge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		base  = "cccccccccccccccccccccccccccccccccccccccc"
	)
	list := parseDeployedCommits(DeployedCommitsHeader + "\n# repo: o/r\n# base: " + base + "\n" +
		"dddddddddddddddddddddddddddddddddddddddd local integration head\n" + base + " main baseline\n")
	if list == nil || list.Base() != base {
		t.Fatalf("base not parsed: %+v", list)
	}
	f := &baseForgeStub{contains: map[[2]string]bool{{merge, base}: true}, found: map[[2]string]bool{{merge, base}: true}}
	got, err := list.ResolveUncertainDeploy(context.Background(), f, "o/r", "unverified", merge, nil)
	if err != nil || got != DeployStateIn || f.calls != 1 {
		t.Fatalf("merged PR via base: state=%q err=%v calls=%d", got, err, f.calls)
	}
}

// The strict side: a merge not contained by the base, a base missing from the history, an absent base line, an
// unconfirmed merge, a missing manifest and a compare error all stay fail-closed at not_in (or keep the state).
func TestResolveUncertainDeployStrict(t *testing.T) {
	const merge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const base = "cccccccccccccccccccccccccccccccccccccccc"
	withBase := func(history string) *DeploymentHistory {
		return parseDeployedCommits(DeployedCommitsHeader + "\n# repo: o/r\n# base: " + base + "\n" + history)
	}
	cases := []struct {
		name    string
		list    *DeploymentHistory
		state   string
		merge   string
		forge   *baseForgeStub
		want    string
		wantErr bool
		calls   int
	}{
		{
			name:  "merge not ancestor of base",
			list:  withBase("dddddddddddddddddddddddddddddddddddddddd head\n" + base + " base\n"),
			state: "unverified", merge: merge,
			forge: &baseForgeStub{contains: map[[2]string]bool{{merge, base}: false}, found: map[[2]string]bool{{merge, base}: true}},
			want:  DeployStateNotIn, calls: 1,
		},
		{
			name:  "base outside listed history",
			list:  withBase("dddddddddddddddddddddddddddddddddddddddd head\n"),
			state: "unverified", merge: merge, forge: &baseForgeStub{}, want: DeployStateNotIn,
		},
		{
			name:  "no base line",
			list:  parseDeployedCommits(DeployedCommitsHeader + "\n# repo: o/r\ndddddddddddddddddddddddddddddddddddddddd head\n"),
			state: "unverified", merge: merge, forge: &baseForgeStub{}, want: DeployStateNotIn,
		},
		{
			name:  "unconfirmed merge",
			list:  withBase("dddddddddddddddddddddddddddddddddddddddd head\n" + base + " base\n"),
			state: "unverified", merge: "", forge: &baseForgeStub{}, want: DeployStateNotIn,
		},
		{
			name:  "github outage keeps prior error",
			list:  withBase("dddddddddddddddddddddddddddddddddddddddd head\n" + base + " base\n"),
			state: "unknown", merge: merge, forge: &baseForgeStub{}, want: DeployStateNotIn,
		},
		{
			name:  "base compare fails closed",
			list:  withBase("dddddddddddddddddddddddddddddddddddddddd head\n" + base + " base\n"),
			state: "unverified", merge: merge, forge: &baseForgeStub{err: errors.New("network")},
			want: DeployStateNotIn, wantErr: true, calls: 1,
		},
		{
			name:  "base unknown to github",
			list:  withBase("dddddddddddddddddddddddddddddddddddddddd head\n" + base + " base\n"),
			state: "unverified", merge: merge, forge: &baseForgeStub{found: map[[2]string]bool{{merge, base}: false}},
			want: DeployStateNotIn, calls: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prior := errors.New("prior")
			got, err := tc.list.ResolveUncertainDeploy(context.Background(), tc.forge, "o/r", tc.state, tc.merge, prior)
			if got != tc.want || tc.forge.calls != tc.calls {
				t.Fatalf("state=%q calls=%d, want %q calls=%d", got, tc.forge.calls, tc.want, tc.calls)
			}
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "base compare") {
					t.Fatalf("err=%v, want base compare failure", err)
				}
			} else if tc.state == "unknown" && !errors.Is(err, prior) {
				t.Fatalf("prior error lost: %v", err)
			}
		})
	}
}

// A merge commit directly present in the listed history is local proof with no forge call.
func TestResolveUncertainDeployMergeListed(t *testing.T) {
	const merge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	list := parseDeployedCommits(DeployedCommitsHeader + "\n# repo: o/r\n" +
		"dddddddddddddddddddddddddddddddddddddddd head\n" + merge + " merge (#9)\n")
	f := &baseForgeStub{}
	got, err := list.ResolveUncertainDeploy(context.Background(), f, "o/r", "unverified", merge, nil)
	if err != nil || got != DeployStateIn || f.calls != 0 {
		t.Fatalf("state=%q err=%v calls=%d", got, err, f.calls)
	}
}

func TestPruneStaleDeployedCommits(t *testing.T) {
	dir := t.TempDir()
	oldSHA := "1111111111111111111111111111111111111111"
	curSHA := "2222222222222222222222222222222222222222"
	stale := filepath.Join(dir, "stale.txt")
	matching := filepath.Join(dir, "matching.txt")
	other := filepath.Join(dir, "other.txt")
	target := filepath.Join(dir, "target.txt")
	link := filepath.Join(dir, "link.txt")
	for path, body := range map[string]string{
		stale:    DeployedCommitsHeader + "\n# repo: example/persona\n" + oldSHA + " fix: old (#1)\n",
		matching: DeployedCommitsHeader + "\n# repo: example/persona\n" + curSHA + " fix: current (#2)\n",
		other:    "not a deployed commits manifest\n",
		target:   DeployedCommitsHeader + "\n# repo: example/persona\n" + oldSHA + " fix: linked (#1)\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	paths := []string{stale, stale, matching, other, link, filepath.Join(dir, "missing.txt")}

	// Unknown or too-short head must not remove anything.
	if removed, err := PruneStaleDeployedCommits(paths, "short"); err != nil || len(removed) != 0 {
		t.Fatalf("short head: removed=%v err=%v", removed, err)
	}
	removed, err := PruneStaleDeployedCommits(paths, curSHA)
	if err != nil {
		t.Fatalf("PruneStaleDeployedCommits: %v", err)
	}
	if len(removed) != 1 || removed[0] != stale {
		t.Fatalf("removed = %v, want [%s]", removed, stale)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale file still present: %v", err)
	}
	for _, keep := range []string{matching, other, target, link} {
		if _, err := os.Lstat(keep); err != nil {
			t.Fatalf("expected %s to remain: %v", filepath.Base(keep), err)
		}
	}
}

func testDeployedCommitsText(head string, extra ...string) []byte {
	var b strings.Builder
	b.WriteString(DeployedCommitsHeader + "\n# repo: nwverse/persona\n")
	b.WriteString(head + " feat: Publish release history (#28238)\n")
	for _, line := range extra {
		b.WriteString(line + "\n")
	}
	return []byte(b.String())
}

func testGzip(t *testing.T, raw []byte) []byte {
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

func testSHA256(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func TestBuildManifestAndVerifyDeployedCommits(t *testing.T) {
	otherPlat := "plan9-arm"
	if runtime.GOOS+"-"+runtime.GOARCH == otherPlat {
		otherPlat = "freebsd-amd64"
	}
	const build = 202612271200
	dir := t.TempDir()
	bin := []byte("stub binary build 202612271200")
	if err := os.WriteFile(filepath.Join(dir, "personad-"+otherPlat+".gz"), testGzip(t, bin), 0o600); err != nil {
		t.Fatal(err)
	}
	dc := testDeployedCommitsText(newHub, oldHub+" fix: Previous release (#28000)")
	if err := os.WriteFile(filepath.Join(dir, DeployedCommitsName), dc, 0o600); err != nil {
		t.Fatal(err)
	}

	m, err := BuildManifest(dir, Manifest{Version: "0.27.0", Build: build, Commit: newHub})
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	if m.DeployedCommits == nil || m.DeployedCommits.Name != DeployedCommitsName ||
		m.DeployedCommits.Size != int64(len(dc)) || m.DeployedCommits.SHA256 != testSHA256(dc) ||
		m.DeployedCommits.Served != "" {
		t.Fatalf("DeployedCommits = %+v", m.DeployedCommits)
	}
	if err := VerifyRelease(context.Background(), dir, m); err != nil {
		t.Fatalf("VerifyRelease: %v", err)
	}

	// Core edition stamps the core-served filename.
	coreManifest, err := BuildManifest(dir, Manifest{Version: "0.27.0", Build: build, Commit: newHub, Edition: nodeproto.EditionCore.Marker()})
	if err != nil {
		t.Fatalf("BuildManifest core: %v", err)
	}
	if coreManifest.DeployedCommits == nil || coreManifest.DeployedCommits.Served != "core-"+DeployedCommitsName {
		t.Fatalf("core DeployedCommits = %+v", coreManifest.DeployedCommits)
	}
	if err := VerifyRelease(context.Background(), dir, coreManifest); err != nil {
		t.Fatalf("VerifyRelease core: %v", err)
	}

	// Edition/served mismatch or unexpected binary_sha256 fails VerifyRelease.
	badServedFull := *m
	badServedDC := *m.DeployedCommits
	badServedDC.Served = "core-" + DeployedCommitsName
	badServedFull.DeployedCommits = &badServedDC
	if err := VerifyRelease(context.Background(), dir, &badServedFull); err == nil {
		t.Fatal("VerifyRelease accepted full manifest with core served name")
	}
	badServedCore := *coreManifest
	badCoreDC := *coreManifest.DeployedCommits
	badCoreDC.Served = ""
	badServedCore.DeployedCommits = &badCoreDC
	if err := VerifyRelease(context.Background(), dir, &badServedCore); err == nil {
		t.Fatal("VerifyRelease accepted core manifest without core served name")
	}
	badBinSHA := *m
	badBinDC := *m.DeployedCommits
	badBinDC.BinarySHA256 = m.DeployedCommits.SHA256
	badBinSHA.DeployedCommits = &badBinDC
	if err := VerifyRelease(context.Background(), dir, &badBinSHA); err == nil {
		t.Fatal("VerifyRelease accepted deployed_commits with binary_sha256")
	}

	// Tampering with deployed-commits.txt fails VerifyRelease.
	if err := os.WriteFile(filepath.Join(dir, DeployedCommitsName), append(bytes.Clone(dc), 'x'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyRelease(context.Background(), dir, m); err == nil {
		t.Fatal("VerifyRelease accepted tampered deployed-commits.txt")
	}

	// Mismatched head commit fails BuildManifest.
	if err := os.WriteFile(filepath.Join(dir, DeployedCommitsName), testDeployedCommitsText(oldHub), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildManifest(dir, Manifest{Version: "0.27.0", Build: build, Commit: newHub}); err == nil {
		t.Fatal("BuildManifest accepted deployed-commits.txt for another commit")
	}
}

func TestDeployedCommitsRequiresValidReleaseCommit(t *testing.T) {
	otherPlat := "plan9-arm"
	if runtime.GOOS+"-"+runtime.GOARCH == otherPlat {
		otherPlat = "freebsd-amd64"
	}
	const build = 202612271200
	dir := t.TempDir()
	bin := []byte("stub binary build 202612271200")
	if err := os.WriteFile(filepath.Join(dir, "personad-"+otherPlat+".gz"), testGzip(t, bin), 0o600); err != nil {
		t.Fatal(err)
	}
	dc := testDeployedCommitsText(newHub, oldHub+" fix: Previous release (#28000)")
	if err := os.WriteFile(filepath.Join(dir, DeployedCommitsName), dc, 0o600); err != nil {
		t.Fatal(err)
	}
	list := parseDeployedCommits(string(dc))
	if list == nil {
		t.Fatal("parseDeployedCommits returned nil for valid fixture")
	}

	// deployedCommitsMatchesCommit must fail closed on missing, blank, or invalid commits.
	for _, bad := range []string{"", "   ", "-dirty", "  -dirty  ", "not-a-sha", "abc123", oldHub, oldHub[:12]} {
		if err := deployedCommitsMatchesCommit(list, bad); err == nil {
			t.Errorf("deployedCommitsMatchesCommit(list, %q) = nil, want error", bad)
		}
	}
	for _, good := range []string{newHub, strings.ToUpper(newHub), newHub[:12], newHub + "-dirty", newHub[:12] + "-dirty"} {
		if err := deployedCommitsMatchesCommit(list, good); err != nil {
			t.Errorf("deployedCommitsMatchesCommit(list, %q) = %v, want nil", good, err)
		}
	}

	// Build a valid baseline manifest with deployed_commits so VerifyRelease tests only the Commit mutation.
	validManifest, err := BuildManifest(dir, Manifest{Version: "0.27.0", Build: build, Commit: newHub})
	if err != nil {
		t.Fatalf("BuildManifest baseline: %v", err)
	}
	if err := VerifyRelease(context.Background(), dir, validManifest); err != nil {
		t.Fatalf("VerifyRelease baseline: %v", err)
	}

	// Release manifests listing deployed_commits must bind to a full 40-hex commit matching deployed-commits.txt,
	// matching scripts/operations/tag_release.py and DownloadDeployedCommits.
	badReleaseCommits := []struct {
		name   string
		commit string
	}{
		{name: "empty", commit: ""},
		{name: "whitespace", commit: "   "},
		{name: "bare dirty suffix", commit: "-dirty"},
		{name: "padded dirty suffix", commit: "  -dirty  "},
		{name: "dirty full sha", commit: newHub + "-dirty"},
		{name: "short sha", commit: newHub[:12]},
		{name: "padded full sha", commit: " " + newHub + " "},
		{name: "non-hex", commit: "not-a-commit"},
		{name: "mismatched full sha", commit: oldHub},
	}
	for _, tc := range badReleaseCommits {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := describeDeployedCommits(dir, tc.commit); err == nil {
				t.Fatalf("describeDeployedCommits accepted commit %q", tc.commit)
			}
			if _, err := BuildManifest(dir, Manifest{Version: "0.27.0", Build: build, Commit: tc.commit}); err == nil {
				t.Fatalf("BuildManifest accepted commit %q with %s present", tc.commit, DeployedCommitsName)
			}
			badManifest := *validManifest
			badManifest.Commit = tc.commit
			if err := VerifyRelease(context.Background(), dir, &badManifest); err == nil {
				t.Fatalf("VerifyRelease accepted commit %q with deployed_commits", tc.commit)
			}
		})
	}

	// Uppercase full 40-hex SHA remains valid and matches case-insensitively.
	upperManifest := *validManifest
	upperManifest.Commit = strings.ToUpper(newHub)
	if err := VerifyRelease(context.Background(), dir, &upperManifest); err != nil {
		t.Fatalf("VerifyRelease rejected uppercase full SHA: %v", err)
	}

	// Legacy / no-changelog releases without deployed-commits.txt or deployed_commits stay unaffected.
	legacyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(legacyDir, "personad-"+otherPlat+".gz"), testGzip(t, bin), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyManifest, err := BuildManifest(legacyDir, Manifest{Version: "0.27.0", Build: build})
	if err != nil {
		t.Fatalf("BuildManifest without deployed-commits.txt: %v", err)
	}
	if legacyManifest.DeployedCommits != nil {
		t.Fatalf("unexpected DeployedCommits on legacy manifest: %+v", legacyManifest.DeployedCommits)
	}
	if err := VerifyRelease(context.Background(), legacyDir, legacyManifest); err != nil {
		t.Fatalf("VerifyRelease without deployed_commits: %v", err)
	}
}

func TestDownloadDeployedCommitsVerification(t *testing.T) {
	ctx := context.Background()
	dc := testDeployedCommitsText(newHub, oldHub+" fix: Prior release (#28000)")
	dcSum := testSHA256(dc)

	t.Run("pinned github tag verifies checksum and head", func(t *testing.T) {
		src := updatetest.NewReleases(t)
		m := &Manifest{
			Version: "0.27.0",
			Build:   202612271200,
			Commit:  newHub,
			Files:   map[string]File{"linux-amd64": {Name: "personad-linux-amd64.gz", Size: 1, SHA256: strings.Repeat("0", 64)}},
			DeployedCommits: &File{
				Name:   DeployedCommitsName,
				Size:   int64(len(dc)),
				SHA256: dcSum,
			},
		}
		rawManifest, _ := json.Marshal(m)
		src.Publish("v0.27.0", map[string][]byte{
			"latest.json":       rawManifest,
			"SHA256SUMS":        []byte(dcSum + "  " + DeployedCommitsName + "\n"),
			DeployedCommitsName: dc,
		}, true)
		// Publish a newer release as latest to ensure the pinned tag is used.
		other := testDeployedCommitsText(oldHub)
		src.Publish("v0.28.0", map[string][]byte{
			"SHA256SUMS":        []byte(testSHA256(other) + "  " + DeployedCommitsName + "\n"),
			DeployedCommitsName: other,
		}, true)

		dir := t.TempDir()
		got, gotSHA, err := DownloadDeployedCommits(ctx, src.Client(), src.GitHub(), m, dir)
		if err != nil {
			t.Fatalf("DownloadDeployedCommits: %v", err)
		}
		if gotSHA != dcSum {
			t.Fatalf("sha256 = %q, want %q", gotSHA, dcSum)
		}
		body, err := os.ReadFile(got)
		if err != nil || !bytes.Equal(body, dc) {
			t.Fatalf("staged body mismatch: err=%v len=%d", err, len(body))
		}
		wantPaths := []string{updatetest.TagPath("v0.27.0", "SHA256SUMS"), updatetest.TagPath("v0.27.0", DeployedCommitsName)}
		if asked := src.Asked(); !slices.Equal(asked, wantPaths) {
			t.Fatalf("asked = %v, want %v", asked, wantPaths)
		}
	})

	t.Run("core edition fetches core-prefixed checksums and history", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/dl/core-SHA256SUMS":
				_, _ = w.Write([]byte(dcSum + "  core-" + DeployedCommitsName + "\n"))
			case "/dl/core-" + DeployedCommitsName:
				_, _ = w.Write(dc)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		m := &Manifest{
			Version: "0.27.0",
			Build:   202612271200,
			Commit:  newHub,
			Edition: nodeproto.EditionCore.Marker(),
			DeployedCommits: &File{
				Name:   DeployedCommitsName,
				Served: "core-" + DeployedCommitsName,
				Size:   int64(len(dc)),
				SHA256: dcSum,
			},
		}
		got, gotSHA, err := DownloadDeployedCommits(ctx, srv.Client(), srv.URL+"/dl", m, t.TempDir())
		if err != nil {
			t.Fatalf("core DownloadDeployedCommits: %v", err)
		}
		if filepath.Base(got) != DeployedCommitsName || gotSHA != dcSum {
			t.Fatalf("staged name = %s sha = %s, want %s %s", filepath.Base(got), gotSHA, DeployedCommitsName, dcSum)
		}
	})

	for _, tc := range []struct {
		name     string
		files    map[string][]byte
		manifest *Manifest
		wantNotF bool
		wantMis  bool
	}{
		{
			name:     "older release missing SHA256SUMS",
			files:    map[string][]byte{},
			manifest: &Manifest{Version: "0.26.0", Build: 1, Commit: newHub},
			wantNotF: true,
		},
		{
			name:     "older release missing deployed-commits entry in SHA256SUMS",
			files:    map[string][]byte{"SHA256SUMS": []byte(strings.Repeat("a", 64) + "  personad-linux-amd64.gz\n")},
			manifest: &Manifest{Version: "0.26.0", Build: 1, Commit: newHub},
			wantNotF: true,
		},
		{
			name: "digest mismatch against SHA256SUMS",
			files: map[string][]byte{
				"SHA256SUMS":        []byte(strings.Repeat("f", 64) + "  " + DeployedCommitsName + "\n"),
				DeployedCommitsName: dc,
			},
			manifest: &Manifest{Version: "0.27.0", Build: 2, Commit: newHub},
			wantMis:  true,
		},
		{
			name: "head commit mismatch despite valid SHA256SUMS",
			files: func() map[string][]byte {
				wrong := testDeployedCommitsText(oldHub)
				return map[string][]byte{
					"SHA256SUMS":        []byte(testSHA256(wrong) + "  " + DeployedCommitsName + "\n"),
					DeployedCommitsName: wrong,
				}
			}(),
			manifest: &Manifest{Version: "0.27.0", Build: 2, Commit: newHub},
			wantMis:  true,
		},
		{
			name: "manifest digest disagrees with SHA256SUMS",
			files: map[string][]byte{
				"SHA256SUMS":        []byte(dcSum + "  " + DeployedCommitsName + "\n"),
				DeployedCommitsName: dc,
			},
			manifest: &Manifest{
				Version: "0.27.0", Build: 2, Commit: newHub,
				DeployedCommits: &File{Name: DeployedCommitsName, Size: int64(len(dc)), SHA256: strings.Repeat("e", 64)},
			},
			wantMis: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := updatetest.NewReleases(t)
			src.Publish("v"+tc.manifest.Version, tc.files, true)
			dir := t.TempDir()
			_, _, err := DownloadDeployedCommits(ctx, src.Client(), src.GitHub(), tc.manifest, dir)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if tc.wantNotF && !IsNotFound(err) {
				t.Fatalf("err = %v, want IsNotFound", err)
			}
			if tc.wantMis && !IsMismatch(err) {
				t.Fatalf("err = %v, want IsMismatch", err)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Fatalf("left partial files in staging dir: %v", entries)
			}
		})
	}
}

func TestCheckFeedIgnoresCorruptedDeployedCommitsField(t *testing.T) {
	ctx := context.Background()
	otherPlat := "plan9-arm"
	if runtime.GOOS+"-"+runtime.GOARCH == otherPlat {
		otherPlat = "freebsd-amd64"
	}
	const build = 202612310100
	bin := []byte("stub binary build 202612310100")
	gz := testGzip(t, bin)
	binName := "personad-" + otherPlat + ".gz"
	dc := testDeployedCommitsText(newHub, oldHub+" fix: Prior (#1)")
	dcSum := testSHA256(dc)

	for _, tc := range []struct {
		name             string
		field            string
		edition          nodeproto.Edition
		expectParseFail  bool
		expectFeedDCNil  bool
		wantVerifySubstr string
	}{
		{
			name:             "explicit null",
			field:            `null`,
			edition:          nodeproto.EditionFull,
			expectParseFail:  true,
			expectFeedDCNil:  true,
			wantVerifySubstr: "deployed_commits",
		},
		{
			name:             "empty object",
			field:            `{}`,
			edition:          nodeproto.EditionFull,
			expectParseFail:  false,
			expectFeedDCNil:  false,
			wantVerifySubstr: "deployed_commits",
		},
		{
			name:             "string size",
			field:            `{"name":"deployed-commits.txt","size":"1234","sha256":"` + dcSum + `"}`,
			edition:          nodeproto.EditionFull,
			expectParseFail:  true,
			expectFeedDCNil:  true,
			wantVerifySubstr: "deployed_commits",
		},
		{
			name:             "array value",
			field:            `[]`,
			edition:          nodeproto.EditionFull,
			expectParseFail:  true,
			expectFeedDCNil:  true,
			wantVerifySubstr: "deployed_commits",
		},
		{
			name:             "string value",
			field:            `"broken"`,
			edition:          nodeproto.EditionFull,
			expectParseFail:  true,
			expectFeedDCNil:  true,
			wantVerifySubstr: "deployed_commits",
		},
		{
			name:             "number value",
			field:            `42`,
			edition:          nodeproto.EditionFull,
			expectParseFail:  true,
			expectFeedDCNil:  true,
			wantVerifySubstr: "deployed_commits",
		},
		{
			name:             "wrong edition served on full manifest",
			field:            `{"name":"deployed-commits.txt","size":` + strconv.Itoa(len(dc)) + `,"sha256":"` + dcSum + `","served":"core-deployed-commits.txt"}`,
			edition:          nodeproto.EditionFull,
			expectParseFail:  false,
			expectFeedDCNil:  false,
			wantVerifySubstr: "deployed_commits served name",
		},
		{
			name:             "missing core served on core manifest",
			field:            `{"name":"deployed-commits.txt","size":` + strconv.Itoa(len(dc)) + `,"sha256":"` + dcSum + `"}`,
			edition:          nodeproto.EditionCore,
			expectParseFail:  false,
			expectFeedDCNil:  false,
			wantVerifySubstr: "deployed_commits served name",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verifyDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(verifyDir, binName), gz, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(verifyDir, DeployedCommitsName), dc, 0o600); err != nil {
				t.Fatal(err)
			}
			servedBin := ""
			if tc.edition == nodeproto.EditionCore {
				servedBin = `"served": "core-` + binName + `",`
			}
			editionField := ""
			if marker := tc.edition.Marker(); marker != "" {
				editionField = `"edition": "` + marker + `",`
			}
			raw := []byte(`{
				"version": "0.28.0",
				"build": 202612310100,
				"commit": "` + newHub + `",
				` + editionField + `
				"protocol": 2,
				"min_app_build": 0,
				"min_client_protocol": 1,
				"hub_preflight": {"format":1},
				"files": {
					"` + otherPlat + `": {
						"name": "` + binName + `",
						` + servedBin + `
						"size": ` + strconv.Itoa(len(gz)) + `,
						"sha256": "` + testSHA256(gz) + `",
						"binary_sha256": "` + testSHA256(bin) + `"
					}
				},
				"deployed_commits": ` + tc.field + `
			}`)
			src := updatetest.NewReleases(t)
			feedName := tc.edition.Served("latest.json")
			sumsName := tc.edition.Served("SHA256SUMS")
			dcName := tc.edition.Served(DeployedCommitsName)
			src.Publish("v0.28.0", map[string][]byte{
				feedName: raw,
				sumsName: []byte(dcSum + "  " + dcName + "\n"),
				dcName:   dc,
			}, true)

			// Client CheckFeed MUST NOT fail binary upgrade discovery due to malformed optional deployed_commits.
			pub, err := CheckFeed(ctx, src.Client(), src.GitHub(), tc.edition)
			if err != nil {
				t.Fatalf("CheckFeed failed on corrupted deployed_commits (%s): %v", tc.name, err)
			}
			if pub.Manifest.Version != "0.28.0" {
				t.Fatalf("unexpected manifest version %q", pub.Manifest.Version)
			}
			if tc.expectFeedDCNil && pub.Manifest.DeployedCommits != nil {
				t.Fatalf("expected nil DeployedCommits for %s, got %+v", tc.name, pub.Manifest.DeployedCommits)
			}
			// History download refuses the invalid/mismatched descriptor cleanly (fail-open in updater).
			if _, _, err := DownloadDeployedCommits(ctx, src.Client(), src.GitHub(), pub.Manifest, t.TempDir()); !IsMismatch(err) {
				t.Fatalf("DownloadDeployedCommits err = %v, want IsMismatch", err)
			}
			// Publisher strict parsing rejects explicit null and type-mismatched deployed_commits.
			_, parseErr := ParseReleaseManifest(raw)
			if tc.expectParseFail {
				if parseErr == nil || !strings.Contains(parseErr.Error(), "deployed_commits") {
					t.Fatalf("ParseReleaseManifest err = %v, want error mentioning deployed_commits", parseErr)
				}
			} else if parseErr != nil {
				t.Fatalf("ParseReleaseManifest unexpected err = %v", parseErr)
			}
			// VerifyRelease against a complete directory with valid binaries MUST fail specifically on deployed_commits.
			if err := VerifyRelease(ctx, verifyDir, pub.Manifest); err == nil || !strings.Contains(err.Error(), tc.wantVerifySubstr) {
				t.Fatalf("VerifyRelease err = %v, want error containing %q", err, tc.wantVerifySubstr)
			}
		})
	}
}

func TestInstallDeployedCommitsAtomicPreservesExistingOnFailure(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, DeployedCommitsName)
	prior := testDeployedCommitsText(oldHub, mergeSHA+" fix: Prior (#9)")
	if err := os.WriteFile(dest, prior, 0o600); err != nil {
		t.Fatal(err)
	}

	wrongStaged := filepath.Join(dir, "wrong.txt")
	wrongBytes := testDeployedCommitsText(oldHub)
	if err := os.WriteFile(wrongStaged, wrongBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := InstallDeployedCommits(wrongStaged, dest, newHub, testSHA256(wrongBytes)); err == nil {
		t.Fatal("InstallDeployedCommits accepted wrong head commit")
	}
	if got, err := os.ReadFile(dest); err != nil || !bytes.Equal(got, prior) {
		t.Fatalf("existing history changed after rejected head commit: err=%v got=%q", err, got)
	}

	// Same head commit, tampered body: SHA-256 mismatch MUST reject install and preserve prior history.
	fresh := testDeployedCommitsText(newHub, oldHub+" fix: Prior (#9)")
	freshSum := testSHA256(fresh)
	tampered := testDeployedCommitsText(newHub, oldHub+" feat: Injected entry (#99999)")
	tamperedStaged := filepath.Join(dir, "tampered.txt")
	if err := os.WriteFile(tamperedStaged, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := InstallDeployedCommits(tamperedStaged, dest, newHub, freshSum); !IsMismatch(err) {
		t.Fatalf("InstallDeployedCommits on tampered body = %v, want IsMismatch", err)
	}
	if got, err := os.ReadFile(dest); err != nil || !bytes.Equal(got, prior) {
		t.Fatalf("existing history changed after tampered body rejection: err=%v got=%q", err, got)
	}

	// Missing expected SHA-256 must fail closed.
	goodStaged := filepath.Join(dir, "good.txt")
	if err := os.WriteFile(goodStaged, fresh, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := InstallDeployedCommits(goodStaged, dest, newHub, ""); err == nil {
		t.Fatal("InstallDeployedCommits accepted empty expectedSHA256")
	}

	// Valid staged file installs atomically with 0600 permissions and no leftover temp files.
	if err := InstallDeployedCommits(goodStaged, dest, newHub, freshSum); err != nil {
		t.Fatalf("InstallDeployedCommits: %v", err)
	}
	if got, err := os.ReadFile(dest); err != nil || !bytes.Equal(got, fresh) {
		t.Fatalf("installed history mismatch: err=%v got=%q", err, got)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(dest)
		if err != nil {
			t.Fatal(err)
		}
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Fatalf("installed file mode = %#o, want 0600", perm)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*.tmp")); len(left) != 0 {
		t.Fatalf("temp files left behind after install: %v", left)
	}

	// Rename failure (destination is a directory) must clean up its exclusive temp file.
	failDir := t.TempDir()
	dirDest := filepath.Join(failDir, DeployedCommitsName)
	if err := os.Mkdir(dirDest, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := InstallDeployedCommits(goodStaged, dirDest, newHub, freshSum); err == nil {
		t.Fatal("expected error installing over a directory")
	}
	if left, _ := filepath.Glob(filepath.Join(failDir, ".*.tmp")); len(left) != 0 {
		t.Fatalf("temp files left behind after failed rename: %v", left)
	}
}

func TestChannelForVersionAndDownloadGuards(t *testing.T) {
	for _, tc := range []struct {
		version string
		want    string
	}{
		{"0.28.0-beta.1", ChannelBeta},
		{"v0.28.0-beta.1", ChannelBeta},
		{"0.28.0", ChannelStable},
		{"v0.28.0", ChannelStable},
		{"", ChannelStable},
	} {
		if got := ChannelForVersion(tc.version); got != tc.want {
			t.Errorf("ChannelForVersion(%q) = %q, want %q", tc.version, got, tc.want)
		}
	}

	ctx := context.Background()
	src := updatetest.NewReleases(t)
	// Moving GitHub feed must never fall back to latest/download when version cannot be pinned.
	if _, _, err := DownloadDeployedCommits(ctx, src.Client(), src.GitHub(), &Manifest{
		Version: "../bad",
		Build:   202612310100,
		Commit:  newHub,
	}, t.TempDir()); err == nil {
		t.Fatal("DownloadDeployedCommits accepted unpinnable version on moving GitHub feed")
	}
	if len(src.Asked()) != 0 {
		t.Fatalf("unpinnable version still sent requests: %v", src.Asked())
	}
	// Dirty commits must be rejected by DownloadDeployedCommits.
	if _, _, err := DownloadDeployedCommits(ctx, src.Client(), src.GitHub(), &Manifest{
		Version: "0.28.0",
		Build:   202612310100,
		Commit:  newHub + "-dirty",
	}, t.TempDir()); err == nil {
		t.Fatal("DownloadDeployedCommits accepted dirty commit")
	}
}
