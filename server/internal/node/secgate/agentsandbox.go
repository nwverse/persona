package secgate

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// The agent sandbox at Persona's own agent starts (docs/server/agent-sandbox.md, #5357): the assistant's Claude on the CLI
// (started by the node), a managed launcher (`personad launch`, run by a pane's shell) and a Codex started from the
// phone (`personad codex-start`, the same). Off unless turned on; on, a start whose agent has a sandbox of its own that
// would clash, or whose sandbox cannot be told, is not wrapped and says why. A start that cannot be wrapped runs as
// before.

// AgentSandboxProbe and AgentSandboxCheck are what the sandbox package uses to find out what this machine can do
// (tests replace them).
var (
	AgentSandboxProbe = sandbox.AgentProbe
	AgentSandboxCheck func(profile string) error // nil: sandbox-exec tries the profile
)

// agentDataDirs includes the node's root, the configured root and the canonical default, each once.
// The sandbox package resolves existing custom symlinks to real paths; it creates no directory aliases.
func agentDataDirs(home, dir string) []string {
	var dirs []string
	for _, path := range []string{dir, identity.DataDir(home), filepath.Join(home, ".persona")} {
		if !slices.Contains(dirs, path) {
			dirs = append(dirs, path)
		}
	}
	return dirs
}

// WrapAgent is sandbox.WrapAgent for one start (where: what started it, for the log and the doctor) when the switch is
// on; inner returns the structured reason the agent's own sandbox would clash (nil when none), asked only then. A
// start that is not wrapped is logged with its canonical default-language why.
func WrapAgent(where, home, dir, cwd string, settings []string, inner func() *sandbox.StatusReason, argv, env []string, logf func(string, ...any)) ([]string, []string, sandbox.AgentStatus) {
	on, _ := doctor.SandboxOn(dir)
	if !on {
		return argv, env, sandbox.AgentStatus{State: sandbox.AgentOff}
	}
	plan := sandbox.AgentPlan{DataDirs: agentDataDirs(home, dir), Home: home, Cwd: cwd, LauncherSettings: settings,
		Probe: AgentSandboxProbe, Check: AgentSandboxCheck}
	if codexstart.EnvValue(env, sandbox.AgentEnv) != "1" && inner != nil {
		plan.InnerReason = inner()
	}
	argv, env, st := sandbox.WrapAgent(plan, argv, env)
	if st.State != sandbox.AgentActive && logf != nil {
		logf("agent sandbox: %s not wrapped (%s): %s", where, st.State, st.Why)
	}
	RecordAgentSandbox(dir, where, st)
	return argv, env, st
}

// PaneStartWhere is the doctor's name for an agent the node starts in a herdr or Orca pane by a launcher other than
// `personad launch`.
const PaneStartWhere = "pane"

// NotePaneStart records, while the sandbox is on, that an agent the node starts in a pane with launcher runs outside
// it: there only a managed launcher (`personad launch`, which records its own start and clears this one) is wrapped, and herdr's resume
// repeats the same command (docs/server/agent-sandbox.md, "Starts this version does not wrap"). The doctor then warns
// instead of reading as if every agent were covered.
func NotePaneStart(dir, launcher string, catalog interface {
	Launcher(string) (proto.ManagedLauncher, bool)
}) {
	if _, managed := catalog.Launcher(launcher); managed {
		// Once pane starts go through a managed launcher, an earlier unwrapped one is no longer what the doctor warns of.
		forgetAgentSandbox(dir, PaneStartWhere)
		return
	}
	if on, _ := doctor.SandboxOn(dir); !on {
		return
	}
	reason := sandbox.NewStatusReason("node-doctor.sandbox_pane_start", i18n.Args{"launcher": launcher})
	st := sandbox.AgentStatus{State: sandbox.AgentSkipped, Why: reason.Error(), Reason: reason}
	log.Printf("agent sandbox: %s not wrapped (%s): %s", PaneStartWhere, st.State, st.Why)
	RecordAgentSandbox(dir, PaneStartWhere, st)
}

// RecordAgentSandbox keeps st as where's last status (best effort: two starts at once may lose one).
func RecordAgentSandbox(dir, where string, st sandbox.AgentStatus) {
	all := doctor.ReadSandboxStatus(dir)
	all[where] = doctor.SandboxStatus{At: time.Now().UTC(), AgentStatus: st}
	writeAgentSandboxStatus(dir, all)
}

// forgetAgentSandbox drops where's last status, when there is one.
func forgetAgentSandbox(dir, where string) {
	all := doctor.ReadSandboxStatus(dir)
	if _, ok := all[where]; !ok {
		return
	}
	delete(all, where)
	writeAgentSandboxStatus(dir, all)
}

func writeAgentSandboxStatus(dir string, all map[string]doctor.SandboxStatus) {
	path := filepath.Join(dir, doctor.SandboxStatusFile)
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, "."+doctor.SandboxStatusFile+"-*")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return
	}
	if tmp.Close() == nil {
		_ = os.Rename(tmp.Name(), path)
	}
}

// SettingsArgs are the files a command line passes with --settings (inline JSON left out).
func SettingsArgs(argv []string) []string {
	var out []string
	for i, a := range argv {
		v, ok := "", false
		if a == "--settings" && i+1 < len(argv) {
			v, ok = argv[i+1], true
		} else if s, cut := strings.CutPrefix(a, "--settings="); cut {
			v, ok = s, true
		}
		if ok && !strings.HasPrefix(strings.TrimSpace(v), "{") {
			out = append(out, v)
		}
	}
	return out
}

// ClaudeManagedSettings are where an administrator's settings for Claude Code live on macOS.
var ClaudeManagedSettings = []string{"/Library/Application Support/ClaudeCode/managed-settings.json"}

// ClaudeManagedSettingsDirs hold more of them, one file each.
var ClaudeManagedSettingsDirs = []string{"/Library/Application Support/ClaudeCode/managed-settings.d"}

// ClaudeLinuxManagedSettings and ClaudeLinuxManagedSettingsDirs are the same
// administrator locations on Linux and WSL.
var (
	ClaudeLinuxManagedSettings     = []string{"/etc/claude-code/managed-settings.json"}
	ClaudeLinuxManagedSettingsDirs = []string{"/etc/claude-code/managed-settings.d"}
)

// ClaudeInnerReason says why a Claude started with argv (its arguments, the program first or not) in cwd may run its
// own sandbox (Claude Code's /sandbox, settings `sandbox.enabled`), "" when none of its settings turn it on: the
// user's (settings.json in env's CLAUDE_CONFIG_DIR or ~/.claude, and in each of dirs: a shell launcher may set its own
// CLAUDE_CONFIG_DIR, so the node passes every config directory it knows), the project's (.claude/settings.json and
// settings.local.json in cwd and the folders above it), the administrator's (managed settings) and what argv passes
// with --settings. A file that is there but cannot be read counts as on: not knowing is not wrapping.
func ClaudeInnerReason(argv, env []string, cwd, home string, dirs []string) *sandbox.StatusReason {
	cfg := codexstart.EnvValue(env, "CLAUDE_CONFIG_DIR")
	if cfg == "" {
		cfg = filepath.Join(home, ".claude")
	}
	var files []string
	for _, d := range append([]string{cfg}, dirs...) {
		if f := filepath.Join(proto.ExpandHome(d, home), "settings.json"); !slices.Contains(files, f) {
			files = append(files, f)
		}
	}
	if cwd != "" {
		for d := filepath.Clean(cwd); ; d = filepath.Dir(d) {
			files = append(files, filepath.Join(d, ".claude", "settings.json"), filepath.Join(d, ".claude", "settings.local.json"))
			if d == "/" || d == filepath.Dir(d) {
				break
			}
		}
	}
	files = append(files, ClaudeManagedSettings...)
	for _, d := range ClaudeManagedSettingsDirs {
		if ents, err := os.ReadDir(d); err == nil {
			for _, e := range ents {
				if strings.HasSuffix(e.Name(), ".json") {
					files = append(files, filepath.Join(d, e.Name()))
				}
			}
		}
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return sandbox.NewStatusReason("node-doctor.sandbox_claude_settings_unreadable", i18n.Args{"path": f})
		}
		if reason := claudeSandboxInReason(b, f); reason != nil {
			return reason
		}
	}
	for i, a := range argv {
		var v string
		if a == "--settings" && i+1 < len(argv) {
			v = argv[i+1]
		} else if s, ok := strings.CutPrefix(a, "--settings="); ok {
			v = s
		} else {
			continue
		}
		if t := strings.TrimSpace(v); strings.HasPrefix(t, "{") {
			if reason := claudeSandboxInReason([]byte(t), "--settings"); reason != nil {
				return reason
			}
			continue
		}
		b, err := os.ReadFile(proto.ExpandHome(v, home))
		if err != nil {
			return sandbox.NewStatusReason("node-doctor.sandbox_claude_inline_settings_unreadable", i18n.Args{"path": v})
		}
		if reason := claudeSandboxInReason(b, v); reason != nil {
			return reason
		}
	}
	return nil
}

// claudeSandboxInReason says why settings (named where) may turn Claude's own sandbox on, "" when they do not.
func claudeSandboxInReason(b []byte, where string) *sandbox.StatusReason {
	var s map[string]json.RawMessage
	if err := json.Unmarshal(b, &s); err != nil {
		return sandbox.NewStatusReason("node-doctor.sandbox_claude_settings_invalid_json", i18n.Args{"where": where})
	}
	raw, ok := s["sandbox"]
	if !ok || string(raw) == "null" || string(raw) == "false" {
		return nil
	}
	var sb struct {
		Enabled *bool `json:"enabled"`
	}
	if json.Unmarshal(raw, &sb) != nil {
		return sandbox.NewStatusReason("node-doctor.sandbox_claude_settings_invalid_sandbox", i18n.Args{"where": where})
	}
	if sb.Enabled != nil && !*sb.Enabled {
		return nil
	}
	if sb.Enabled == nil {
		return nil // a sandbox block that does not turn it on (only its options)
	}
	return sandbox.NewStatusReason("node-doctor.sandbox_claude_own", i18n.Args{"where": where})
}

// CodexManagedConfig are an administrator's Codex settings: they can force a sandbox mode over the user's.
var CodexManagedConfig = []string{"/etc/codex/managed_config.toml", "/etc/codex/requirements.toml"}

// CodexInnerReason says why a Codex started with argv (codex and its arguments) in cwd may run its own sandbox or its tools
// elsewhere, "" only when it is sure to run them itself with none (danger-full-access in its own process):
//   - on an app-server of its own (--remote), or with no flag that keeps a 0.163 off the shared daemon
//     (codexstart.OwnProcess), its tools run in a process Persona did not start: wrapping the TUI would not reach them;
//   - an administrator's config, or a project's .codex/config.toml, may say otherwise: not knowing is not wrapping;
//   - otherwise its mode is, first to last: --dangerously-bypass-approvals-and-sandbox / --yolo, -s / --sandbox /
//     --full-auto, the profile's sandbox_mode (-p, else config's profile), -c sandbox_mode, config's sandbox_mode,
//     read-only.
func CodexInnerReason(argv, env []string, cwd, home string) *sandbox.StatusReason {
	if codexstart.OnRemote(argv) {
		return sandbox.NewStatusReason("node-doctor.sandbox_codex_remote", nil)
	}
	if codexstart.OwnProcess(argv) == "" {
		return sandbox.NewStatusReason("node-doctor.sandbox_codex_shared", nil)
	}
	for _, f := range CodexManagedConfig {
		if _, err := os.Stat(f); err == nil {
			return sandbox.NewStatusReason("node-doctor.sandbox_codex_managed_config", i18n.Args{"path": f})
		}
	}
	codexHome := codexstart.EnvValue(env, "CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	codexHome = proto.ExpandHome(codexHome, home)
	if cwd != "" {
		for d := filepath.Clean(cwd); ; d = filepath.Dir(d) {
			if p := filepath.Join(d, ".codex"); p != filepath.Clean(codexHome) {
				if _, err := os.Stat(filepath.Join(p, "config.toml")); err == nil {
					return sandbox.NewStatusReason("node-doctor.sandbox_codex_project_config", i18n.Args{"path": filepath.Join(p, "config.toml")})
				}
			}
			if d == "/" || d == filepath.Dir(d) {
				break
			}
		}
	}
	return CodexSandboxModeReason(argv, env, home)
}

// Resolve the local mode separately from the outer-sandbox compatibility decision:
// the shared daemon also enforces workspace-write and needs the same preflight.
func CodexSandboxModeReason(argv, env []string, home string, configPaths ...string) *sandbox.StatusReason {
	codexHome := proto.ExpandHome(codexstart.EnvValue(env, "CODEX_HOME"), home)
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	mode, profile, override := "", "", ""
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		next := func() string {
			if i+1 < len(argv) {
				i++
				return argv[i]
			}
			return ""
		}
		flag, val, hasVal := strings.Cut(a, "=")
		switch {
		case a == "--":
			i = len(argv)
		case a == "--dangerously-bypass-approvals-and-sandbox" || a == "--yolo":
			return nil
		case flag == "-s" || flag == "--sandbox":
			if !hasVal {
				val = next()
			}
			if mode == "" {
				mode = val
			}
		case a == "--full-auto":
			if mode == "" {
				mode = "workspace-write"
			}
		case flag == "-p" || flag == "--profile":
			if !hasVal {
				val = next()
			}
			profile = val
		case flag == "-c" || flag == "--config":
			kv := val
			if !hasVal {
				kv = next()
			}
			k, v, _ := strings.Cut(kv, "=")
			k = strings.TrimSpace(k)
			switch {
			case k == "default_permissions" && tomlWord(v) == codex.ReadOnlyNetworkProfile:
				if mode == "" {
					mode = "read-only"
				}
			case k == "sandbox_mode":
				override = tomlWord(v)
			case k == "profile":
				if profile == "" {
					profile = tomlWord(v)
				}
			case strings.HasPrefix(k, "profiles."):
				return sandbox.NewStatusReason("node-doctor.sandbox_codex_profile_override", i18n.Args{"key": k})
			}
		}
	}
	if mode == "" {
		if len(configPaths) == 0 {
			configPaths = []string{filepath.Join(codexHome, "config.toml")}
		}
		cfg := codexConfig{profiles: map[string]string{}}
		for _, path := range configPaths {
			b, err := os.ReadFile(path)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return sandbox.NewStatusReason("node-doctor.sandbox_codex_config_unreadable", nil)
			}
			layer, ok := codexSandboxConfig(string(b))
			if !ok {
				return sandbox.NewStatusReason("node-doctor.sandbox_codex_config_invalid_profile", nil)
			}
			if layer.mode != "" {
				cfg.mode = layer.mode
			}
			if layer.profile != "" {
				cfg.profile = layer.profile
			}
			for name, mode := range layer.profiles {
				cfg.profiles[name] = mode
			}
		}
		if profile == "" {
			profile = cfg.profile
		}
		switch {
		case profile != "" && cfg.profiles[profile] != "":
			mode = cfg.profiles[profile]
		case override != "":
			mode = override
		default:
			mode = cfg.mode
		}
	}
	if mode == "danger-full-access" {
		return nil
	}
	if mode == "" {
		return sandbox.NewStatusReason("node-doctor.sandbox_codex_own_default", nil)
	}
	return sandbox.NewStatusReason("node-doctor.sandbox_codex_own", i18n.Args{"mode": mode})
}

// codexConfig is what a config.toml says about the sandbox.
type codexConfig struct {
	mode, profile string
	profiles      map[string]string // profile -> its sandbox_mode
}

var (
	tomlProfileTable = lazyre.New(`^\s*\[\s*profiles\.(?:"([^"]*)"|'([^']*)'|([A-Za-z0-9_-]+))\s*\]`)
	tomlDottedKey    = lazyre.New(`^\s*"?profiles"?\s*\.`)
)

// codexSandboxConfig reads the top-level sandbox_mode and profile and each [profiles.<name>]'s sandbox_mode; ok false
// for a profile written some other way (a dotted key, an inline table).
func codexSandboxConfig(text string) (codexConfig, bool) {
	c := codexConfig{profiles: map[string]string{}}
	table, top := "", true
	for _, line := range strings.Split(text, "\n") {
		if m := tomlProfileTable.FindStringSubmatch(line); m != nil {
			table, top = m[1]+m[2]+m[3], false
			continue
		}
		if tomlTable.MatchString(line) {
			table, top = "", false
			continue
		}
		if top && tomlDottedKey.MatchString(line) {
			return c, false
		}
		m := tomlKV.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		v, _ := codexmodel.TomlScalar(m[2])
		s, _ := v.(string)
		switch {
		case top && m[1] == "sandbox_mode":
			c.mode = s
		case top && m[1] == "profile":
			c.profile = s
		case top && m[1] == "profiles":
			return c, false
		case table != "" && m[1] == "sandbox_mode":
			c.profiles[table] = s
		}
	}
	return c, true
}

// tomlWord is a -c value: a TOML string, or the word as it is.
func tomlWord(v string) string {
	if s, ok := codexmodel.TomlScalar(v); ok {
		if str, ok := s.(string); ok {
			return str
		}
	}
	return strings.TrimSpace(v)
}

var (
	tomlTable = lazyre.New(`^\s*\[`)
	tomlKV    = lazyre.New(`^\s*([A-Za-z0-9_-]+)\s*=\s*(.*)$`)
)

// LaunchHookGuard keeps the session-scoped reporting token out of an external
// launch-exec hook even if a stale launch environment still carries it.
func LaunchHookGuard(env []string) error {
	for _, kv := range env {
		if name, _, ok := strings.Cut(kv, "="); ok && name == nodeclient.ReadonlyReportTokenEnv {
			return codexstart.NewReadonlyReportStartError("launch_hook_active", errors.New("local read-only reporting token cannot cross the external launch hook; start without the hook or without local reporting"))
		}
	}
	return nil
}
