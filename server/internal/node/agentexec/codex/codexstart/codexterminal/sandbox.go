package codexterminal

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/node/sessionexec"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// Resolve the local mode separately from the outer-sandbox compatibility decision:
// the shared daemon also enforces workspace-write and needs the same preflight.
func SandboxModeReason(argv, env []string, home string, configPaths ...string) *sandbox.StatusReason {
	codexHome := proto.ExpandHome(envValue(env, "CODEX_HOME"), home)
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

// Codex protects these children as read-only within each workspace-write root.
// A symlink here makes the Linux sandbox fail before any command can execute.
func GuardWritable(ctx context.Context, argv, env []string, cwd, home string) error {
	if codexstart.OnRemote(argv) {
		return nil
	}
	roots := []string{cwd}
	var overrideRoots []string
	for i := 1; i < len(argv); i++ {
		if argv[i] == "--" {
			break
		}
		flag, value, hasValue := strings.Cut(argv[i], "=")
		if flag == "-c" || flag == "--config" {
			if !hasValue && i+1 < len(argv) {
				i++
				value = argv[i]
			}
			if key, raw, ok := strings.Cut(value, "="); ok && strings.TrimSpace(key) == "sandbox_workspace_write.writable_roots" {
				overrideRoots = writeboundary.TOMLPathArray(raw, codexmodel.TomlScalar)
			}
			continue
		}
		if flag != "--add-dir" && flag != "--cd" && flag != "-C" {
			if codexstart.ValueFlags[flag] && !hasValue {
				i++
			}
			continue
		}
		if !hasValue && i+1 < len(argv) {
			i++
			value = argv[i]
		}
		if flag == "--add-dir" {
			roots = append(roots, value)
		} else {
			roots[0] = value
		}
	}
	effective := proto.ExpandHome(roots[0], home)
	if !filepath.IsAbs(effective) {
		effective = filepath.Join(cwd, effective)
	}
	if resolved, err := filepath.EvalSymlinks(effective); err == nil {
		effective = resolved
	}
	roots[0] = effective
	configs := writeboundary.CodexGuardConfigPaths(envValue(env, "CODEX_HOME"), effective, home)
	reason := SandboxModeReason(argv, env, home, configs...)
	if reason == nil || reason.Key != "node-doctor.sandbox_codex_own" || reason.Args["mode"] != "workspace-write" {
		return nil
	}
	var configuredRoots []string
	for _, path := range configs {
		if body, err := os.ReadFile(path); err == nil {
			if parsed := writeboundary.CodexConfigWritableRoots(string(body), codexmodel.TomlScalar); parsed != nil {
				configuredRoots = parsed
			}
		}
	}
	if overrideRoots != nil {
		configuredRoots = overrideRoots
	}
	roots = append(roots, configuredRoots...)
	for i, root := range roots {
		root = proto.ExpandHome(root, home)
		if root == "" {
			root = cwd
		}
		if !filepath.IsAbs(root) {
			root = filepath.Join(effective, root)
		}
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		roots[i] = root
	}
	return CheckRootLinks(ctx, roots)
}

func CheckRootLinks(ctx context.Context, roots []string) error {
	return writeboundary.CheckCodexSandboxRootLinks(roots, func(name string) error {
		return sessionexec.Refusal("codex_writable_symlink", i18n.T(i18n.From(ctx), "rpc-errors.codex_writable_symlink", i18n.Args{"name": name}), nil)
	})
}

func (n Commands) CheckWritable(ctx context.Context, pane []string, launcher string, argv []string, cwd string) error {
	env := append(os.Environ(), pane...)
	env = append(modelswitch.WithoutEnv(env, []string{"CODEX_HOME"}), "CODEX_HOME="+n.Home)
	for len(argv) > 0 && shellcmd.AssignRe.MatchString(argv[0]) {
		key, _, _ := strings.Cut(argv[0], "=")
		env = append(modelswitch.WithoutEnv(env, []string{key}), argv[0])
		argv = argv[1:]
	}
	if managed, ok := n.Managed.Launcher(launcher); ok && len(argv) >= 3 && argv[0] == n.Bin && argv[1] == "launch" {
		if managed.Env != "" {
			return nil
		} // final provider environment is checked by Launch
		argv = append(append([]string{"codex"}, managed.Args...), argv[3:]...)
		if envValue(env, n.BypassEnv) == "1" {
			argv = codexstart.BypassArgs(argv, codexstart.ValueFlags)
		}
	}
	// Use the node's scoped config home for this preflight. The native launch
	// repeats it with the shell/provider's final environment before exec.
	return GuardWritable(ctx, argv, env, cwd, n.UserHome)
}

// envValue is k's value in env as a process sees it: syscall.Exec passes env as it is, and getenv takes the first.
func envValue(env []string, k string) string {
	for _, kv := range env {
		if strings.HasPrefix(kv, k+"=") {
			return kv[len(k)+1:]
		}
	}
	return ""
}

var (
	tomlTable = lazyre.New(`^\s*\[`)
	tomlKV    = lazyre.New(`^\s*([A-Za-z0-9_-]+)\s*=\s*(.*)$`)
)
