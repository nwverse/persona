package updateprogram

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/update"
)

var stagedPrograms = []string{"personad", "persona-node", "persona-manager", "persona-link"}

// fleetPlatforms are this computer's platform, one of a computer and one of a standalone manager.
func fleetPlatforms() (own, computer, manager string) {
	own, computer, manager = runtime.GOOS+"-"+runtime.GOARCH, "darwin-arm64", "linux-arm64"
	if own == computer {
		computer = "linux-amd64"
	}
	if own == manager {
		manager = "darwin-amd64"
	}
	return own, computer, manager
}

// newFleetStaging is a stable release as it is published, every program for all six platforms (persona-manager has no
// Windows build), on a hub that updates its computers.
func newFleetStaging(t *testing.T) *staging {
	t.Helper()
	s := newStaging(t, "stable", "")
	m, own := *s.release.Manifest, runtime.GOOS+"-"+runtime.GOARCH
	dir, files := t.TempDir(), map[string][]byte{}
	for _, plat := range []string{"darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64", own} {
		for _, program := range append([]string{"persona-hub"}, stagedPrograms...) {
			if strings.HasPrefix(plat, "windows-") && (program == "persona-manager" || program == "persona-hub") {
				continue
			}
			name := update.PackageName(program, plat)
			body := name
			if plat == own {
				body = fmt.Sprintf("#!/bin/sh\n# %s\necho %s\necho 'channel release, build 2'\n", name, m.Version)
			}
			files[name+".gz"] = packed(t, []byte(body))
			check(t, os.WriteFile(filepath.Join(dir, name+".gz"), files[name+".gz"], 0o600))
		}
	}
	built, err := update.BuildManifest(dir, m)
	check(t, err)
	s.release.Manifest = built
	s.releases.Publish("v"+m.Version, files, true)
	s.deps.UpdatesNodes = func() bool { return true }
	_, computer, _ := fleetPlatforms()
	s.deps.Platforms = func(all bool) []string {
		if !all {
			t.Error("asked for the computers of one owner only")
		}
		return []string{own, computer}
	}
	s.deps.ManagerPlatforms = func(context.Context) ([]string, error) { return nil, nil }
	s.deps.NodePackages = func() (string, string) { return s.releases.GitHub(), "" }
	return s
}

// The fleet of #52680, a hub and a computer of another platform, takes the packages of those two platforms only. Every
// platform still comes along where a manager could not fetch one later, or the managers' platforms are not known.
func TestPrepareStagesThePackagesOfDeployedPlatforms(t *testing.T) {
	own, computer, manager := fleetPlatforms()
	feed := func(url string) func(*staging) {
		return func(s *staging) { s.deps.NodePackages = func() (string, string) { return url, "" } }
	}
	for _, tc := range []struct {
		name     string
		edit     func(*staging)
		nodes    []string // the platforms of personad, persona-node and persona-link; nil: every one
		managers []string
	}{
		{name: "a hub and a computer", nodes: []string{own, computer}, managers: []string{own}},
		{name: "a standalone manager", nodes: []string{own, computer, manager}, managers: []string{own, manager},
			edit: func(s *staging) {
				s.deps.ManagerPlatforms = func(context.Context) ([]string, error) { return []string{manager}, nil }
			}},
		{name: "a computer the release has no build for", nodes: []string{own}, managers: []string{own},
			edit: func(s *staging) { s.deps.Platforms = func(bool) []string { return []string{"plan9-arm"} } }},
		{name: "managers that cannot be read", edit: func(s *staging) {
			s.deps.ManagerPlatforms = func(context.Context) ([]string, error) { return []string{manager}, errors.New("fixture roster") }
		}},
		{name: "node_packages off", edit: feed("")},
		{name: "a source on this computer", edit: feed("file:///srv/releases")},
		{name: "no answer where managers fetch", edit: func(s *staging) { s.deps.NodePackages = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newFleetStaging(t)
			var logged []string
			s.deps.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
			if tc.edit != nil {
				tc.edit(s)
			}
			_, a, err := s.prepare(true)
			check(t, err)
			m, want := s.release.Manifest, []string{}
			for i, files := range []map[string]update.File{m.Files, m.Nodes["persona-node"], m.Programs["persona-manager"], m.Links} {
				deployed := tc.nodes
				if stagedPrograms[i] == "persona-manager" {
					deployed = tc.managers
				}
				for _, plat := range SortedKeys(files) {
					name := update.PackageName(stagedPrograms[i], plat)
					fetched := len(s.releases.Fetched(name + ".gz"))
					if deployed != nil && !slices.Contains(deployed, plat) {
						if fetched != 0 {
							t.Errorf("fetched %s, which nothing here runs", name)
						}
						continue
					}
					want = append(want, name)
					// The hub's own personad and persona-manager are the files it checked, not a second download.
					if fetched != 1 {
						t.Errorf("fetched %s %d times", name, fetched)
					}
					if body, err := os.ReadFile(filepath.Join(a.nodes, name)); err != nil || !bytes.Contains(body, []byte(name)) {
						t.Errorf("%s holds %q, %v", name, body, err)
					}
				}
			}
			if shown := append([]string{"hub", "persona-hub", "persona-manager"}, want...); !slices.Equal(s.log, shown) {
				t.Errorf("did   %q\nwant  %q", s.log, shown)
			}
			slices.Sort(want)
			if got := programsIn(t, a.nodes); !slices.Equal(got, want) {
				t.Errorf("staged %q\nwant   %q", got, want)
			}
			if unknown := strings.Contains(tc.name, "cannot be read"); unknown != (len(logged) == 1 && strings.Contains(logged[0], "fixture roster")) {
				t.Errorf("logged %q", logged)
			}
		})
	}
}

// programsIn is the packages in dir, sorted. A file that is neither one nor its archive fails the test.
func programsIn(t interface{ Errorf(string, ...any) }, dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Errorf("%v", err)
	}
	var names []string
	for _, e := range entries {
		switch ext := filepath.Ext(e.Name()); ext {
		case ".part", ".new":
			t.Errorf("left %s behind", e.Name())
		case ".gz":
		default:
			names = append(names, e.Name())
		}
	}
	return names
}

func sha(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// packageSite serves packages from memory. A name in missing is answered 404 once hold others are in the middle of
// their body, where they stay until they are cancelled.
type packageSite struct {
	files      map[string][]byte
	missing    string
	hold       int
	stalled    chan struct{}
	held       sync.Once
	open, peak atomic.Int32 // the responses being read, and the most there were at a time
}

func (p *packageSite) RoundTrip(r *http.Request) (*http.Response, error) {
	name := path.Base(r.URL.Path)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if name == p.missing {
		p.held.Do(func() {
			for range p.hold {
				<-p.stalled
			}
		})
	}
	content, ok := p.files[name]
	if !ok || name == p.missing { // Download asks for a package under its older name too
		return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Request: r}, nil
	}
	body := &packageBody{site: p, ctx: r.Context(), rest: content}
	now := p.open.Add(1)
	for peak := p.peak.Load(); now > peak && !p.peak.CompareAndSwap(peak, now); peak = p.peak.Load() {
	}
	return &http.Response{StatusCode: http.StatusOK, Body: body, Request: r}, nil
}

type packageBody struct {
	site *packageSite
	ctx  context.Context
	rest []byte
}

func (b *packageBody) Read(p []byte) (int, error) {
	if b.site.hold > 0 && len(b.rest) < 8 {
		b.site.stalled <- struct{}{}
		<-b.ctx.Done()
		return 0, b.ctx.Err()
	}
	if len(b.rest) == 0 {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), max(1, len(b.rest)-4))], b.rest)
	b.rest = b.rest[n:]
	return n, nil
}

func (b *packageBody) Close() error { b.site.open.Add(-1); return nil }

// One package that is missing ends the update at once: the downloads under way are cancelled, no other starts, and
// nothing still writes to the staging directory that the caller now removes.
func TestStageNodesCancelsTheOtherDownloadsOnAFailure(t *testing.T) {
	s := newFleetStaging(t)
	s.deps.NodePackages = nil // every platform
	own := runtime.GOOS + "-" + runtime.GOARCH
	// The fixed order starts with six personad packages, of which this computer's is no download.
	site := &packageSite{files: map[string][]byte{}, hold: stagingDownloads - 1, stalled: make(chan struct{}, 32)}
	for _, plat := range SortedKeys(s.release.Manifest.Files) {
		f := s.release.Manifest.Files[plat]
		if site.files[f.Name] = bytes.Repeat([]byte("x"), int(f.Size)); plat != own && len(site.files) <= stagingDownloads {
			site.missing = f.Name
		}
	}
	s.deps.Client = &http.Client{Transport: site}
	dir := t.TempDir()
	prepared := filepath.Join(dir, "personad")
	check(t, os.WriteFile(prepared, []byte("the hub's own"), 0o755))
	a := Artifacts{selection: NewSelection(s.release), hub: prepared}
	nodes := filepath.Join(dir, "nodes")
	if _, err := a.stageNodes(t.Context(), s.deps, nodes); !update.IsNotFound(err) {
		t.Errorf("error %v, want the missing package's and not a cancelled download's", err)
	}
	if open := site.open.Load(); open != 0 {
		t.Errorf("%d downloads still run", open)
	}
	if peak := site.peak.Load(); peak != stagingDownloads-1 {
		t.Errorf("%d downloads beside the missing one, want %d", peak, stagingDownloads-1)
	}
	for _, name := range programsIn(t, nodes) {
		if name != update.PackageName("personad", own) {
			t.Errorf("staged %s from a cancelled download", name)
		}
	}
	if len(s.log) > stagingDownloads+2 { // this computer's own, and the one that waited for its turn
		t.Errorf("went on after the failure: %q", s.log)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The client's limit is for one download at a time. Packages that share the line each get as much longer.
func TestStageNodesAllowsForSharedDownloads(t *testing.T) {
	s := newFleetStaging(t)
	var mu sync.Mutex
	least := 24 * time.Hour
	next := s.deps.Client.Transport
	s.deps.Client = &http.Client{Timeout: time.Hour, Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		until, _ := r.Context().Deadline()
		mu.Lock()
		least = min(least, time.Until(until))
		mu.Unlock()
		return next.RoundTrip(r)
	})}
	a := Artifacts{selection: NewSelection(s.release)}
	_, err := a.stageNodes(t.Context(), s.deps, filepath.Join(t.TempDir(), "nodes"))
	check(t, err)
	if least <= (stagingDownloads-1)*time.Hour || least > stagingDownloads*time.Hour || s.deps.Client.Timeout != time.Hour {
		t.Errorf("a download has %v, the client now %v", least, s.deps.Client.Timeout)
	}
}

// An update cancelled while it only copies files has not staged them all, though none of its copies failed.
func TestStageNodesReportsACancelledUpdate(t *testing.T) {
	s := newStaging(t, "stable", "")
	own := runtime.GOOS + "-" + runtime.GOARCH
	s.release.Manifest.Files = map[string]update.File{own: {}, "zos-s390x": {}}
	ctx, cancel := context.WithCancel(t.Context())
	s.deps.Downloading = func(string) { cancel() }
	prepared := filepath.Join(t.TempDir(), "personad")
	check(t, os.WriteFile(prepared, []byte("the hub's own"), 0o755))
	a := Artifacts{selection: NewSelection(s.release), hub: prepared}
	if _, err := a.stageNodes(ctx, s.deps, filepath.Join(t.TempDir(), "nodes")); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
}

// gatedFeed answers a request for the release feed only once hold of them wait for it.
type gatedFeed struct {
	next    http.RoundTripper
	arrived chan struct{}
	open    chan struct{}
}

func (g gatedFeed) RoundTrip(r *http.Request) (*http.Response, error) {
	if path.Base(r.URL.Path) == update.FeedName(update.ThisEdition) {
		g.arrived <- struct{}{}
		<-g.open
	}
	return g.next.RoundTrip(r)
}

// Downloads that find at the same time that the source moved on offer its release once.
func TestStageNodesOffersTheReleaseTheSourceMovedToOnce(t *testing.T) {
	s := newFleetStaging(t)
	next := *s.release.Manifest
	s.release.Manifest.Edition, next.Edition = update.ThisEdition.Marker(), update.ThisEdition.Marker()
	next.Version, next.Build = "3.0.0", 3
	files := map[string][]byte{}
	for _, group := range []map[string]update.File{next.Files, next.Nodes["persona-node"], next.Programs["persona-manager"], next.Links} {
		for _, f := range group {
			files[f.Name] = bytes.Repeat([]byte("other bytes"), 64) // longer than the release's: not tried again
		}
	}
	dir := t.TempDir()
	check(t, update.Save(filepath.Join(dir, "feed"), next))
	feed, err := os.ReadFile(filepath.Join(dir, "feed"))
	check(t, err)
	files[update.FeedName(update.ThisEdition)] = feed
	s.releases.Publish("v3.0.0", files, true)
	s.deps.InstallSource = func(*update.Manifest) (Source, error) { return Source{URL: s.releases.DL()}, nil }
	gate := gatedFeed{next: s.deps.Client.Transport, arrived: make(chan struct{}, 32), open: make(chan struct{})}
	s.deps.Client.Transport = gate
	go func() {
		<-gate.arrived
		<-gate.arrived
		close(gate.open)
	}()
	a := Artifacts{selection: NewSelection(s.release)}
	if _, err := a.stageNodes(t.Context(), s.deps, filepath.Join(dir, "nodes")); err == nil || !strings.Contains(err.Error(), "3.0.0") {
		t.Errorf("error %v", err)
	}
	offers := 0
	for _, what := range s.log {
		if what == "moved to 3.0.0" {
			offers++
		}
	}
	if offers != 1 {
		t.Errorf("offered the new release %d times: %q", offers, s.log)
	}
}

// scopeDraw is one release and the fleet of the hub that updates to it.
type scopeDraw struct {
	computers, managers []string
	feed                string
	noFeed, unread      bool
	local               bool
}

// wants is the contract of docs/operations/hub-update.md "Updating" in its own words.
func (d scopeDraw) wants(program, platform string) (bool, string) {
	switch {
	case d.local:
		return true, "every platform: made on this computer"
	case d.noFeed || d.feed == "" || strings.HasPrefix(d.feed, "file:"):
		return true, "every platform: managers cannot fetch"
	case d.unread:
		return true, "every platform: managers not known"
	case platform == runtime.GOOS+"-"+runtime.GOARCH:
		return true, "the hub's own"
	case slices.Contains(d.managers, platform):
		return true, "a manager's"
	case slices.Contains(d.computers, platform) && program == "persona-manager":
		return false, "no manager on a computer's platform"
	case slices.Contains(d.computers, platform):
		return true, "a computer's"
	}
	return false, "not deployed"
}

func TestPackageScopeRapid(t *testing.T) {
	own, computer, manager := fleetPlatforms()
	pool := []string{own, computer, manager, "windows-amd64", "plan9-arm"}
	covered := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		platforms := rapid.SliceOfDistinct(rapid.SampledFrom(pool[1:]), rapid.ID[string])
		draw := scopeDraw{
			computers: platforms.Draw(rt, "computers"), managers: platforms.Draw(rt, "managers"),
			feed:   rapid.SampledFrom([]string{"https://example.com/dl", "http://127.0.0.1:1/dl", "https://example.com/dl", "", "file:///srv/dl"}).Draw(rt, "feed"),
			noFeed: rapid.IntRange(0, 9).Draw(rt, "noFeed") == 0, unread: rapid.IntRange(0, 4).Draw(rt, "unread") == 0,
			local: rapid.IntRange(0, 4).Draw(rt, "local") == 0,
		}
		deps := prepareDeps{
			Logf:      func(string, ...any) {},
			Platforms: func(all bool) []string { return draw.computers },
			ManagerPlatforms: func(context.Context) ([]string, error) {
				if draw.unread {
					return draw.managers, errors.New("fixture roster")
				}
				return draw.managers, nil
			},
			NodePackages: func() (string, string) { return draw.feed, "" },
		}
		if draw.noFeed {
			deps.NodePackages = nil
		}
		r := &update.Published{}
		if draw.local {
			r.Source = "file:///made/here"
		}
		scope := deps.scope(context.Background(), r)
		for _, program := range stagedPrograms {
			for _, platform := range pool {
				want, why := draw.wants(program, platform)
				if got := scope.takes(program, platform); got != want {
					rt.Fatalf("takes %s for %s: %t, want %t (%s)", program, platform, got, want, why)
				}
				covered[why]++
			}
		}
	})
	for _, why := range []string{
		"every platform: made on this computer", "every platform: managers cannot fetch", "every platform: managers not known",
		"the hub's own", "a manager's", "a computer's", "no manager on a computer's platform", "not deployed",
	} {
		if covered[why] == 0 {
			t.Errorf("no case of %q: %v", why, covered)
		}
	}
}

// Whatever the release and the fleet, staging ends with exactly the packages in scope, each with its own bytes, or
// with the failure of the one that failed. Either way no more than stagingDownloads ran at a time and none still does.
func TestStageNodesRapid(t *testing.T) {
	own, computer, manager := fleetPlatforms()
	pool := []string{own, computer, manager, "windows-amd64"}
	dir := t.TempDir()
	prepared := filepath.Join(dir, "prepared")
	check(t, os.WriteFile(prepared, []byte("verified before"), 0o755))
	covered := map[string]int{}
	runs := 0
	rapid.Check(t, func(rt *rapid.T) {
		runs++
		nodes := filepath.Join(dir, fmt.Sprint(runs))
		defer os.RemoveAll(nodes)
		platforms := rapid.SliceOfDistinct(rapid.SampledFrom(pool), rapid.ID[string])
		inScope := platforms.Draw(rt, "computers")
		site := &packageSite{files: map[string][]byte{}}
		m, a := &update.Manifest{Version: "2.0.0", Build: 2}, Artifacts{}
		groups := make([]map[string]update.File, len(stagedPrograms))
		var want, downloads []string
		for i, program := range stagedPrograms {
			groups[i] = map[string]update.File{}
			inRelease := platforms.Draw(rt, program)
			slices.Sort(inRelease)
			for _, plat := range inRelease {
				name := update.PackageName(program, plat)
				body := packed(t, []byte(name))
				groups[i][plat] = update.File{Name: name + ".gz", Size: int64(len(body)), SHA256: sha(body), BinarySHA256: sha([]byte(name))}
				site.files[name+".gz"] = body
				if plat != own && (program == "persona-manager" || !slices.Contains(inScope, plat)) {
					covered["left out"]++
					continue
				}
				want = append(want, name)
				if plat != own || program == "persona-node" || program == "persona-link" {
					downloads = append(downloads, name)
				}
			}
		}
		m.Files, m.Nodes, m.Programs, m.Links = groups[0], map[string]map[string]update.File{"persona-node": groups[1]},
			map[string]map[string]update.File{"persona-manager": groups[2]}, groups[3]
		a.selection, a.hub, a.programs = NewSelection(&update.Published{Manifest: m}), prepared, map[string]string{"persona-manager": prepared}
		fails := len(downloads) > 0 && rapid.Bool().Draw(rt, "fails")
		if fails {
			site.missing = rapid.SampledFrom(downloads).Draw(rt, "missing") + ".gz"
		}
		var shown []string
		_, err := a.stageNodes(context.Background(), prepareDeps{
			Client: &http.Client{Transport: site}, Logf: func(string, ...any) {},
			InstallSource:    func(*update.Manifest) (Source, error) { return Source{URL: "https://example.com/dl"}, nil },
			SourceMoved:      func(Source, *update.Published) { t.Error("offered another release") },
			Downloading:      func(name string) { shown = append(shown, name) },
			Platforms:        func(bool) []string { return inScope },
			ManagerPlatforms: func(context.Context) ([]string, error) { return nil, nil },
			NodePackages:     func() (string, string) { return "https://example.com/dl", "" },
		}, nodes)
		if open, peak := site.open.Load(), site.peak.Load(); open != 0 || peak > stagingDownloads {
			rt.Fatalf("%d downloads still run, %d ran at a time", open, peak)
		}
		got := programsIn(rt, nodes)
		if fails {
			if !update.IsNotFound(err) {
				rt.Fatalf("error %v, want that %s is missing", err, site.missing)
			}
			if !slices.Equal(shown, want[:len(shown)]) || slices.Contains(got, strings.TrimSuffix(site.missing, ".gz")) {
				rt.Fatalf("showed %q of %q, staged %q without %s", shown, want, got, site.missing)
			}
			covered["failed"]++
			return
		}
		if err != nil || !slices.Equal(shown, want) {
			rt.Fatalf("showed %q, want %q (%v)", shown, want, err)
		}
		for _, name := range want {
			body, err := os.ReadFile(filepath.Join(nodes, name))
			expected := name
			if !slices.Contains(downloads, name) {
				expected = "verified before"
				covered["reused"]++
			}
			if err != nil || string(body) != expected {
				rt.Fatalf("%s holds %q (%v), want %q", name, body, err, expected)
			}
		}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			rt.Fatalf("staged %q, want %q", got, want)
		}
		covered["staged"]++
		if len(downloads) > stagingDownloads {
			covered["more than run at a time"]++
		}
	})
	for _, why := range []string{"left out", "failed", "reused", "staged", "more than run at a time"} {
		if covered[why] == 0 {
			t.Errorf("no case of %q: %v", why, covered)
		}
	}
}
