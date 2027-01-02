package agy

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Persona's report-only hooks and scoped Agent MCP server orchestration for
// Antigravity in any terminal engine (#22019, #35774). The node root gathers
// pane, state and file results; this file holds the pure decisions, plans and
// the live-ownership predicate. The root performs plugin/doctor/CLI I/O.

// HookCommand builds the command of one hook entry for goos: this binary in
// report-only mode, with the node's directory named when it is not the default
// (agy runs the hook with the terminal's environment, which has no
// PERSONA_HOME). agy runs a hook command through the platform shell: POSIX sh
// elsewhere and cmd.exe on Windows, where agy passes it as
// `cmd /s /c "<command>"`.
func HookCommand(goos, bin, dir, home, event string) string {
	quote := osproc.ShellQuote
	if goos == "windows" {
		// cmd.exe has no single-quote syntax; double quotes keep a path with spaces in one word, and a Windows
		// path cannot contain `"`, so nothing needs escaping. The command adds no outer quotes of its own: agy
		// already wraps the whole command in the quotes of its `cmd /s /c "<command>"`, and cmd strips that outer
		// pair. When --persona-home adds a second quoted path, an extra pair here would instead make cmd strip the
		// first and last quote of the command itself and break it.
		quote = func(s string) string { return `"` + s + `"` }
	}
	cmd := quote(bin) + " hook "
	if dir != "" && dir != identity.DataDir(home) {
		cmd += nodeclient.HomeFlag + " " + quote(dir) + " "
	}
	return cmd + nodeclient.AgyFlag + " " + event
}

// HookFile returns agy's global hooks file under <config>/hooks.json beside the
// data directory.
func HookFile(dataRoot string) string {
	return filepath.Join(filepath.Dir(dataRoot), "config", "hooks.json")
}

// HookInstalled reports whether agy is on this computer: its data or config
// directory is present, or the program is found on PATH.
func HookInstalled(dataRoot, configDir string) bool {
	for _, dir := range []string{dataRoot, configDir} {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return true
		}
	}
	_, err := exec.LookPath("agy")
	return err == nil
}

// HookOptedOut reports whether the opt-out marker file exists in dir.
func HookOptedOut(dir, offFile string) bool {
	_, err := os.Stat(filepath.Join(dir, offFile))
	return err == nil
}

// EnsureFacts are the observed facts the hook installation decision needs.
type EnsureFacts = ensureFactsDTO

type ensureFactsDTO struct {
	SessionScope bool
	// Launch says an agy Agent is about to start: agy is here, and no sweep runs.
	Launch   bool
	Dir      string
	Bin      string
	Home     string
	OffFile  string
	DataRoot string
}

// EnsurePlan is the install/reconcile work the root executes.
type EnsurePlan = ensurePlanDTO

type ensurePlanDTO struct {
	Reconcile bool
	Sweep     bool
	Path      string
}

// PlanEnsure decides whether Persona's entries should be reconciled at Path and
// whether the stale MCP alias sweep should run. The sweep clears what an older
// version left, so it also runs for a person who removed the entries.
func PlanEnsure(f EnsureFacts) EnsurePlan {
	path := HookFile(f.DataRoot)
	if !f.Launch && !HookInstalled(f.DataRoot, filepath.Dir(path)) {
		return EnsurePlan{}
	}
	return EnsurePlan{
		Reconcile: !f.SessionScope && f.Dir != "" && f.Bin != "" && !HookOptedOut(f.Dir, f.OffFile),
		Sweep:     !f.Launch && !f.SessionScope && f.Home != "",
		Path:      path,
	}
}

// PaneRow is one matching pane row copied from a single pane view.
type PaneRow = paneRowDTO

type paneRowDTO struct {
	Agent         string
	RestoreFailed bool
	Owned         bool
}

// PaneFacts are the ownership results captured from one pane view while the
// node lock is held.
type PaneFacts = paneFactsDTO

type paneFactsDTO struct {
	CallerID         string
	CallerOwnsLaunch bool
	CallerFound      bool
	CallerAgent      string

	AgentTerms string
	PendingID  string

	HostRows   []PaneRow
	LayoutRows []PaneRow
}

// PaneVerdict is the ownership decision for a pane.
type PaneVerdict = int

const (
	// PaneDeny means a foreign or restore-failed row owns the pane.
	PaneDeny PaneVerdict = iota
	// PaneAllow means a Persona mark or caller launch owns the pane.
	PaneAllow
	// PaneProbe means the cached view is inconclusive and a live probe is allowed.
	PaneProbe
)

// DecidePane applies the ownership rules to facts from one consistent view.
func DecidePane(f PaneFacts) PaneVerdict {
	if f.CallerID != "" && f.CallerOwnsLaunch {
		if !f.CallerFound || f.CallerAgent == AgentName {
			return PaneAllow
		}
		// Any other caller, also one whose agent is not known, goes by the pane's rows.
	}
	if f.AgentTerms != "" || f.PendingID != "" {
		return PaneAllow
	}
	for _, row := range slices.Concat(f.HostRows, f.LayoutRows) {
		if row.Agent != "" && row.Agent != AgentName {
			return PaneDeny
		}
		if !row.RestoreFailed && row.Owned {
			return PaneAllow
		}
	}
	return PaneProbe
}

// LiveFacts are the live host row results after the cached view was inconclusive.
type LiveFacts = liveFactsDTO

type liveFactsDTO struct {
	Found         bool
	RestoreFailed bool
	TabToken      string
	Agent         string
}

// LiveOwned decides whether a probed live row is a Persona-owned agy tab.
func LiveOwned(f LiveFacts) bool {
	return f.Found && !f.RestoreFailed && f.TabToken != "" &&
		(f.Agent == "" || f.Agent == AgentName)
}

// ClearedSource supplies the cleared-conversation set and subagent review.
type ClearedSource interface {
	ClearedSet(pane string) map[string]bool
	SubagentOfCleared(conversation string, unchecked map[string]bool) bool
}

// Cleared says whether conversation, or extraParent, was left behind in pane,
// itself or as a subagent of one that was, looked up on disk. checked keeps the
// conversations left behind there that were looked at.
func Cleared(src ClearedSource, pane, conversation, extraParent string, checked map[string]bool) bool {
	for {
		cleared := src.ClearedSet(pane)
		if cleared[conversation] || extraParent != "" && cleared[extraParent] {
			return true
		}
		maps.DeleteFunc(cleared, func(parent string, _ bool) bool { return checked[parent] })
		if len(cleared) == 0 {
			return false
		}
		if src.SubagentOfCleared(conversation, cleared) {
			return true
		}
		maps.Copy(checked, cleared)
	}
}

// DoctorFacts are the values the hooks doctor line reads.
type DoctorFacts = doctorFactsDTO

type doctorFactsDTO struct {
	Lang    i18n.Lang
	Dir     string
	OffFile string

	State    string
	StateErr error

	Shorten func(s string, n int) string
}

// DoctorCheck is the hooks doctor line the node converts to doctor.Check.
type DoctorCheck = doctorCheckDTO

type doctorCheckDTO struct {
	Name   string
	Items  []string
	Status string
	Detail string
	Hint   string
}

const hookCheckName = "agy-hooks"

// Doctor reports installed, missing or stale Persona entries in agy's hooks
// file. Missing is a warning, not a failure.
func Doctor(f DoctorFacts) DoctorCheck {
	c := DoctorCheck{Name: hookCheckName, Items: []string{}}
	if f.StateErr != nil {
		c.Status, c.Detail = "warn", i18n.T(f.Lang, "node-doctor.agy_hooks_unreadable", i18n.Args{"error": f.Shorten(f.StateErr.Error(), 60)})
		return c
	}
	switch f.State {
	case "installed":
		c.Status, c.Detail = "ok", i18n.T(f.Lang, "node-doctor.agy_hooks_installed")
	case "stale":
		c.Status = "warn"
		c.Detail = i18n.T(f.Lang, "node-doctor.agy_hooks_stale")
		c.Hint = i18n.T(f.Lang, "node-doctor.agy_hooks_hint")
	default:
		if HookOptedOut(f.Dir, f.OffFile) {
			c.Status, c.Detail = "ok", i18n.T(f.Lang, "node-doctor.agy_hooks_off")
			return c
		}
		c.Status = "warn"
		c.Detail = i18n.T(f.Lang, "node-doctor.agy_hooks_missing")
		c.Hint = i18n.T(f.Lang, "node-doctor.agy_hooks_hint")
	}
	return c
}

// FixAllowed reports whether the doctor fix may rewrite the hooks file.
func FixAllowed(path string, insideNode, optedOut bool) bool {
	return path != "" && !insideNode && !optedOut
}

// ParseCLI resolves and validates the standalone command arguments.
func ParseCLI(args []string) (sub string, err error) {
	sub = "status"
	if len(args) > 0 {
		sub = args[0]
	}
	if len(args) > 1 {
		return "", fmt.Errorf("usage: personad node agy-hooks [status|install|uninstall]")
	}
	switch sub {
	case "status", "install", "uninstall":
		return sub, nil
	default:
		return "", fmt.Errorf("usage: personad node agy-hooks [status|install|uninstall]")
	}
}

// StatusMessage renders the status subcommand output.
func StatusMessage(state, path string) string {
	return fmt.Sprintf("agy-hooks: %s (%s)", state, path)
}

// InstallMessage renders the install result.
func InstallMessage(path string) string { return "agy-hooks: installed in " + path }

// UninstallMessage renders the uninstall result.
func UninstallMessage(path string, changed bool) string {
	return fmt.Sprintf("agy-hooks: %s (%s)", map[bool]string{true: "removed", false: "not installed"}[changed], path)
}
