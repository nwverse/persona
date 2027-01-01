package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
)

// Artifacts are the verified files of one selection, copied under the update's staging directory (StagedDir).
// The zero Artifacts holds none.
type Artifacts struct {
	selection        Selection
	hub, nodes       string            // the personad binary; the computers' packages, "" when none are staged
	programs         map[string]string // the programs beside personad: name -> binary
	preflightProgram string
}

// Files are where the installer finds the personad binary, the programs beside it, the computers' packages and the
// program that checks this installation before the switch.
func (a Artifacts) Files() (hub string, programs map[string]string, nodes, preflightProgram string) {
	return a.hub, a.programs, a.nodes, a.preflightProgram
}

// prepareDeps are the updater's state and effects that Prepare needs.
type prepareDeps struct {
	Dir       string // the update directory
	ConfigDir string
	Client    *http.Client
	Logf      func(string, ...any)
	Target    func() (string, error) // the installed personad
	Self      func() (string, error) // the program this hub runs as
	// Unreplaced refuses a release that would leave a program some service runs at its old version.
	Unreplaced    func(*update.Published) error
	InstallSource func(*update.Manifest) (Source, error)
	// SourceMoved offers the release that the source serves now instead of the selected one.
	SourceMoved  func(src Source, now *update.Published)
	UpdatesNodes func() bool
	Downloading  func(name string)
	// The platforms of the computers and of the standalone managers, and where the managers fetch the packages that the
	// hub has none of ("" nowhere).
	Platforms        func(allOwners bool) []string
	ManagerPlatforms func(context.Context) ([]string, error)
	NodePackages     func() (url, proxy string)

	// The rest is for files made on this computer.
	CheckBackup func(context.Context) error
	StartPhase  func(p update.DevelopmentProgress, legacyProgress string)
	RunHelper   func(ctx context.Context, operation string, input map[string]any, result any) error
	ReleaseURL  func() string
	Hold        func(*update.Manifest) string // why an automatic update does not install it, or ""
}

// PrepareDeps configures Prepare.
type PrepareDeps = prepareDeps

// Prepare gets the files of s, checks them and stages them. It leaves the clean-up after a failure to the caller.
func Prepare(ctx context.Context, s Selection, p SourcePolicy, auto bool, d PrepareDeps) (Artifacts, error) {
	a := Artifacts{selection: s}
	if p.development {
		if err := a.makeFiles(ctx, p, auto, d); err != nil {
			return Artifacts{}, err
		}
	}
	if err := a.stage(ctx, p, d); err != nil {
		return Artifacts{}, err
	}
	return a, nil
}

// makeFiles builds the selection, or takes it out of its snapshot, unless that was done before.
func (a *Artifacts) makeFiles(ctx context.Context, p SourcePolicy, auto bool, d prepareDeps) error {
	if update.AdoptionUnresolved(d.Dir) {
		return i18n.Err("hub-selfupdate.err_development_recovery")
	}
	if err := d.CheckBackup(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.selection.release.Source == "" {
		if err := a.runHelper(ctx, p, d); err != nil {
			return err
		}
	}
	if auto {
		if why := d.Hold(a.selection.release.Manifest); why != "" {
			return errors.New(why)
		}
	}
	return nil
}

func (a *Artifacts) runHelper(ctx context.Context, p SourcePolicy, d prepareDeps) error {
	r := a.selection.release
	operation, firstStep, lastStep := p.helperOperation()
	d.StartPhase(update.DevelopmentStep(operation, firstStep), "web/hub/node")
	var built struct {
		Artifacts           string          `json:"artifacts"`
		Ancestors           []string        `json:"ancestors"`
		Preflight           json.RawMessage `json:"hub_preflight"`
		BackupPolicyVersion int             `json:"backup_policy_version"`
	}
	own := runtime.GOOS + "-" + runtime.GOARCH
	input := map[string]any{
		"candidate": r.Development, "version": r.Manifest.Version, "build": r.Manifest.Build,
		"backup_id": r.Development.BackupID, "runtime": d.ConfigDir, "platform": own, "release_url": d.ReleaseURL()}
	switch {
	case !p.backup:
		managers, err := d.ManagerPlatforms(ctx)
		if err != nil {
			return err
		}
		input["platforms"] = d.Platforms(true)
		input["manager_platforms"] = managers
		if runtime.GOOS == "darwin" {
			target, err := d.Target()
			if err != nil {
				return err
			}
			input["installed_hub_binary"] = target
		}
	case d.UpdatesNodes():
		input["platforms"] = d.Platforms(false)
	default:
		input["platforms"] = []string{own}
	}
	if err := d.RunHelper(ctx, operation, input, &built); err != nil {
		return err
	}
	if p.backup {
		r.Development.BackupPolicyVersion = built.BackupPolicyVersion
	}
	r.Source = fileURL(built.Artifacts)
	if err := ctx.Err(); err != nil {
		return err
	}
	m, err := FinalizeDevelopmentManifest(operation, built.Artifacts, built.Ancestors, built.Preflight, r.Manifest)
	if err != nil {
		return DevelopmentPhaseError(operation, lastStep)
	}
	r.Manifest = m
	return nil
}

// stage copies the selection's files under the staging directory, in the order the status names them.
func (a *Artifacts) stage(ctx context.Context, p SourcePolicy, d prepareDeps) error {
	r := a.selection.release
	m, own := r.Manifest, runtime.GOOS+"-"+runtime.GOARCH
	staged := StagedDir(d.Dir, m.Build)
	file, ok := m.Files[own]
	if !ok {
		return i18n.Err("hub-selfupdate.err_no_binary", i18n.Args{"platform": runtime.GOOS + "/" + runtime.GOARCH})
	}
	if err := d.Unreplaced(r); err != nil {
		return err
	}
	d.Downloading("hub")
	bin, err := d.download(ctx, r, file, staged)
	if err != nil {
		return err
	}
	if err := update.CheckBinary(ctx, bin, m); err != nil {
		return err
	}
	// The programs the hub runs beside it (persona-hub and persona-manager): this platform's build of each, checked like personad. One
	// the release has no build of keeps its old file (persona-hub and persona-manager only when no service runs it:
	// Unreplaced).
	a.hub, a.programs = bin, map[string]string{}
	for _, name := range update.ProgramNames {
		f, ok := m.Programs[name][own]
		if !ok {
			continue
		}
		d.Downloading(name)
		program, err := d.download(ctx, r, f, filepath.Join(staged, "programs"))
		if err != nil {
			return err
		}
		if err := update.CheckBinary(ctx, program, m); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		a.programs[name] = program
	}
	// Never fetch or create the package directory for nothing: a Hub-only release can contain just one platform.
	if p.stagesNodes(d.UpdatesNodes()) {
		if a.nodes, err = a.stageNodes(ctx, d, filepath.Join(staged, "nodes")); err != nil {
			return err
		}
	}
	if p.development {
		// Every program and Node package has an independent verified copy in
		// staged. Only the disposable checkout/build output is removed here;
		// staged survives idle waiting and exec until confirmation/rollback.
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.keepPackages(d.Dir, staged); err != nil {
			return err
		}
	}
	a.preflightProgram = bin
	if len(m.HubPreflight) != 0 && a.programs["persona-hub"] != "" {
		if self, err := d.Self(); err == nil && IsProgram(self, "persona-hub") {
			a.preflightProgram = a.programs["persona-hub"]
		}
	}
	return nil
}

// packageScope is the platforms whose packages stageNodes takes from the release. The zero packageScope takes them all.
type packageScope struct{ nodes, managers map[string]bool }

func (s packageScope) takes(program, platform string) bool {
	in := s.nodes
	if program == "persona-manager" {
		in = s.managers
	}
	return in == nil || in[platform]
}

// scope is the platforms this hub, its computers and the standalone managers run on, and for persona-manager those of
// the hub and the managers alone. What a computer added later needs, its manager fetches from the release
// (internal/devices/packages.go). Every platform stays in where no manager could do that (files made on this computer,
// a file:// source, node_packages "off") and when the managers' platforms cannot be read, so none is left out unseen.
func (d prepareDeps) scope(ctx context.Context, r *update.Published) packageScope {
	if r.Source != "" || d.NodePackages == nil {
		return packageScope{}
	}
	if feed, _ := d.NodePackages(); !strings.HasPrefix(feed, "https://") && !strings.HasPrefix(feed, "http://") {
		return packageScope{}
	}
	external, err := d.ManagerPlatforms(ctx)
	if err != nil {
		d.Logf("update: staging the packages of every platform, those of the managers are not known: %v", err)
		return packageScope{}
	}
	own := runtime.GOOS + "-" + runtime.GOARCH
	s := packageScope{nodes: map[string]bool{own: true}, managers: map[string]bool{own: true}}
	for _, platform := range external {
		s.nodes[platform], s.managers[platform] = true, true
	}
	for _, platform := range d.Platforms(true) {
		s.nodes[platform] = true
	}
	return s
}

// stagingDownloads is how many packages stageNodes gets at a time.
const stagingDownloads = 4

// stageNodes puts the packages in scope in nodes. The first failure cancels the rest, and it returns only when they
// have all ended: the caller then removes the directory they write to.
func (a *Artifacts) stageNodes(ctx context.Context, d prepareDeps, nodes string) (string, error) {
	if err := os.MkdirAll(nodes, 0o755); err != nil {
		return "", err
	}
	r, own := a.selection.release, runtime.GOOS+"-"+runtime.GOARCH
	scope := d.scope(ctx, r)
	// The client's time limit is for a download that has the line to itself.
	client := *d.Client
	client.Timeout *= stagingDownloads
	d.Client = &client
	// Several downloads can find at once that the source moved on: it is offered once.
	var moved sync.Once
	offer := d.SourceMoved
	d.SourceMoved = func(src Source, now *update.Published) { moved.Do(func() { offer(src, now) }) }
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(stagingDownloads)
	for _, pkg := range []struct {
		program string
		files   map[string]update.File
		own     string
	}{
		{"personad", r.Manifest.Files, a.hub},
		{"persona-node", r.Manifest.Nodes["persona-node"], ""},
		{"persona-manager", r.Manifest.Programs["persona-manager"], a.programs["persona-manager"]},
		{"persona-link", r.Manifest.Links, ""},
	} {
		for _, plat := range SortedKeys(pkg.files) {
			if !scope.takes(pkg.program, plat) || groupCtx.Err() != nil {
				continue
			}
			name := update.PackageName(pkg.program, plat)
			d.Downloading(name)
			group.Go(func() error {
				if filepath.Base(name) != name || strings.ContainsAny(plat, `/\`) {
					return fmt.Errorf("invalid platform %q", plat)
				}
				dest := filepath.Join(nodes, name)
				if plat == own && pkg.own != "" {
					// Reuse the Hub and Manager binaries already verified on this platform.
					return update.InstallPrepared(dest, pkg.own)
				}
				src, err := d.download(groupCtx, r, pkg.files[plat], nodes)
				if err != nil || src == dest {
					return err
				}
				return os.Rename(src, dest)
			})
		}
	}
	if err := group.Wait(); err != nil {
		return "", err
	}
	return nodes, ctx.Err() // cancelled between two packages, it has not staged them all
}

// keepPackages moves the files made on this computer into the staging directory, from where the confirmed update
// publishes them, and removes the rest of the build.
func (a *Artifacts) keepPackages(dir, staged string) error {
	r := a.selection.release
	sourcePath, ok := fileURLPath(r.Source)
	if !ok {
		return errors.New("development packages require a local build directory")
	}
	if err := update.Save(filepath.Join(sourcePath, "manifest.json"), r.Manifest); err != nil {
		return err
	}
	destination := filepath.Clean(filepath.Join(staged, "packages"))
	if sourcePath != destination {
		if err := os.Rename(sourcePath, destination); err != nil {
			return err
		}
		RemoveDevelopmentBuild(dir, r)
	}
	r.Source = fileURL(destination)
	return nil
}

// download fetches f of release r, the one the update installs, into dir: from the release's own address where the
// update source has one, so a release published since the check cannot serve its files in r's place (#9263). When
// the source moved on to another release all the same (update.MovedError), the hub offers that one from now on, as a
// check would, and the update fails saying so rather than that the download did not match.
// Files made on this computer are already pinned to the selection; never replace them or its offer with a release
// from the configured moving source.
func (d prepareDeps) download(ctx context.Context, r *update.Published, f update.File, dir string) (string, error) {
	if r.Source != "" {
		return update.Download(ctx, d.Client, r.Source, f, dir)
	}
	src, err := d.InstallSource(r.Manifest)
	if err != nil {
		return "", err
	}
	bin, err := update.DownloadRelease(ctx, d.Client, src.URL, r.Manifest, f, dir)
	var moved *update.MovedError
	if !errors.As(err, &moved) {
		return bin, err
	}
	d.Logf("update: %v", err)
	d.SourceMoved(src, moved.Now)
	return "", i18n.Err("hub-selfupdate.err_release_moved", i18n.Args{"version": r.Manifest.Version, "newer": moved.Now.Manifest.Version})
}
