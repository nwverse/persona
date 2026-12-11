package node

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
)

// Agent starts inherit the CLI's own user/project MCP registrations unless the launch isolates them. The policy below
// is node-local and owner-controlled on purpose: a repository or a task prompt must not be able to grant itself MCP
// servers. A launcher rule names the launcher a task explicitly chose; a workspace rule names the canonical directory
// the task runs in. Existing sessions keep the policy recorded in their session state when they resume.
const (
	agentMCPolicyFile = "agent-mcp-policy.json"

	agentMCPPersonaOnly = "persona_only"
	agentMCPAllowlist   = "allowlist"
	agentMCPInherit     = "inherit"

	maxAgentMCPolicyBytes = 64 << 10
	maxAgentMCPRules      = 128
	maxAgentMCPServers    = 64
	maxClaudeMCPFileBytes = 8 << 20
	maxClaudeMCPEntry     = 64 << 10
)

// agentMCPPolicy is one launch's exposure of third-party MCP configuration. nil on an older session means the
// historical behavior (inherit), not persona-only.
type agentMCPPolicy struct {
	Mode    string   `json:"mode,omitempty"`
	Servers []string `json:"servers,omitempty"`
}

// agentMCPolicyFileConfig is the optional agent-mcp-policy.json in the Node directory. An absent file keeps the
// secure default for newly started sessions; an explicit {"default":{"mode":"inherit"}} preserves the old behavior
// for every new session.
type agentMCPolicyFileConfig struct {
	Default    agentMCPPolicy            `json:"default"`
	Launchers  map[string]agentMCPPolicy `json:"launchers,omitempty"`
	Workspaces []agentMCPWorkspaceRule   `json:"workspaces,omitempty"`
}

// agentMCPWorkspaceRule applies to cwd and its descendants. The longest matching prefix wins over launcher and
// default rules.
type agentMCPWorkspaceRule struct {
	Prefix  string   `json:"prefix"`
	Mode    string   `json:"mode,omitempty"`
	Servers []string `json:"servers,omitempty"`
}

func cloneAgentMCPPolicy(p *agentMCPPolicy) *agentMCPPolicy {
	if p == nil {
		return nil
	}
	out := *p
	out.Servers = append([]string(nil), p.Servers...)
	return &out
}

func normalizeAgentMCPPolicy(p *agentMCPPolicy) error {
	if p.Mode == "" {
		p.Mode = agentMCPPersonaOnly
	}
	switch p.Mode {
	case agentMCPPersonaOnly, agentMCPInherit:
		if len(p.Servers) != 0 {
			return fmt.Errorf("agent MCP policy: mode %s cannot name servers", p.Mode)
		}
	case agentMCPAllowlist:
		if len(p.Servers) > maxAgentMCPServers {
			return fmt.Errorf("agent MCP policy: more than %d allowed servers", maxAgentMCPServers)
		}
	default:
		return fmt.Errorf("agent MCP policy: unknown mode %q", p.Mode)
	}
	if len(p.Servers) > maxAgentMCPServers {
		return fmt.Errorf("agent MCP policy: more than %d allowed servers", maxAgentMCPServers)
	}
	seen := make(map[string]bool, len(p.Servers))
	for _, name := range p.Servers {
		if !validAgentMCPName(name) {
			return fmt.Errorf("agent MCP policy: invalid server name %q", name)
		}
		if seen[name] {
			return fmt.Errorf("agent MCP policy: duplicate server name %q", name)
		}
		seen[name] = true
	}
	sort.Strings(p.Servers)
	return nil
}

// validAgentMCPName deliberately accepts only the ASCII server-name characters Claude Code can put in an MCP
// namespace. It never matches a path or a shell fragment.
func validAgentMCPName(name string) bool {
	if name == "" || len(name) > 128 || name == "." || name == ".." || strings.Contains(name, "__") || compat.IsMCPServer(name) {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' {
			continue
		}
		return false
	}
	return true
}

func loadAgentMCPolicyConfig(path, home string) (agentMCPolicyFileConfig, error) {
	var cfg agentMCPolicyFileConfig
	cfg.Default.Mode = agentMCPPersonaOnly
	if path == "" {
		return cfg, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return cfg, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxAgentMCPolicyBytes {
		return cfg, fmt.Errorf("%s is not a regular policy file within %d bytes", path, maxAgentMCPolicyBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxAgentMCPolicyBytes+1))
	if err != nil {
		return cfg, err
	}
	if len(data) > maxAgentMCPolicyBytes {
		return cfg, fmt.Errorf("%s is too large", path)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	if err := normalizeAgentMCPPolicy(&cfg.Default); err != nil {
		return cfg, err
	}
	if len(cfg.Launchers) > maxAgentMCPRules {
		return cfg, fmt.Errorf("agent MCP policy: more than %d launcher rules", maxAgentMCPRules)
	}
	for launcher, policy := range cfg.Launchers {
		if launcher == "" || len(launcher) > 128 || strings.ContainsAny(launcher, "\x00\r\n") {
			return cfg, fmt.Errorf("agent MCP policy: invalid launcher name")
		}
		if err := normalizeAgentMCPPolicy(&policy); err != nil {
			return cfg, fmt.Errorf("launcher %q: %w", launcher, err)
		}
		cfg.Launchers[launcher] = policy
	}
	if len(cfg.Workspaces) > maxAgentMCPRules {
		return cfg, fmt.Errorf("agent MCP policy: more than %d workspace rules", maxAgentMCPRules)
	}
	for i := range cfg.Workspaces {
		rule := &cfg.Workspaces[i]
		rule.Prefix = expandAgentMCPHome(rule.Prefix, home)
		if !filepath.IsAbs(rule.Prefix) {
			return cfg, fmt.Errorf("agent MCP policy: workspace prefix %q must be absolute", rule.Prefix)
		}
		rule.Prefix = canonicalAgentMCPPath(rule.Prefix)
		policy := agentMCPPolicy{Mode: rule.Mode, Servers: rule.Servers}
		if err := normalizeAgentMCPPolicy(&policy); err != nil {
			return cfg, fmt.Errorf("workspace %q: %w", rule.Prefix, err)
		}
		rule.Mode, rule.Servers = policy.Mode, policy.Servers
	}
	return cfg, nil
}

func expandAgentMCPHome(path, home string) string {
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		return filepath.Join(home, path[2:])
	}
	return path
}

func canonicalAgentMCPPath(path string) string {
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	// Resolve the nearest existing ancestor and keep the not-yet-created tail: a workspace rule must also match a
	// task directory that is about to be created under a symlinked home or temporary root.
	var missing []string
	for current := path; ; current = filepath.Dir(current) {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			path = resolved
			for i := len(missing) - 1; i >= 0; i-- {
				path = filepath.Join(path, missing[i])
			}
			break
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		missing = append(missing, filepath.Base(current))
	}
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	return path
}

func agentMCPPathWithin(prefix, target string) bool {
	if prefix == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(prefix, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (cfg agentMCPolicyFileConfig) policyFor(launcher, cwd string) agentMCPPolicy {
	if cwd != "" {
		canonical := canonicalAgentMCPPath(cwd)
		best := -1
		var selected *agentMCPWorkspaceRule
		for i := range cfg.Workspaces {
			rule := &cfg.Workspaces[i]
			if !agentMCPPathWithin(rule.Prefix, canonical) {
				continue
			}
			if len(rule.Prefix) > best {
				best = len(rule.Prefix)
				selected = rule
			}
		}
		if selected != nil {
			return agentMCPPolicy{Mode: selected.Mode, Servers: append([]string(nil), selected.Servers...)}
		}
	}
	if policy, ok := cfg.Launchers[launcher]; ok {
		return agentMCPPolicy{Mode: policy.Mode, Servers: append([]string(nil), policy.Servers...)}
	}
	return agentMCPPolicy{Mode: cfg.Default.Mode, Servers: append([]string(nil), cfg.Default.Servers...)}
}

func (n *Node) configuredAgentMCPPolicy(launcher, cwd string) agentMCPPolicy {
	path := ""
	if n.dir != "" {
		path = filepath.Join(n.dir, agentMCPolicyFile)
	}
	cfg, err := loadAgentMCPolicyConfig(path, n.home)
	if err != nil {
		// A broken policy must never widen exposure. Persona-only still starts; the log names the file and the
		// validation problem but no server environment or secret.
		n.logf("agent MCP policy: %v; using persona_only", err)
		return agentMCPPolicy{Mode: agentMCPPersonaOnly}
	}
	return cfg.policyFor(launcher, cwd)
}

// agentMCPolicyForStart keeps a resumed session on what it started with. A row from before this field existed is an
// old Persona session and keeps inheriting; an unknown resume (an external CLI session) uses the configured default
// because Persona is starting a new process for it.
func (n *Node) agentMCPolicyForStart(id, resume, launcher, cwd string) *agentMCPPolicy {
	if n.state != nil && id != "" {
		if previous, ok := n.state.get(id); ok {
			if previous.MCPPolicy != nil {
				return cloneAgentMCPPolicy(previous.MCPPolicy)
			}
			if resume != "" || !previous.StartedAt.IsZero() {
				return nil
			}
		}
	}
	policy := n.configuredAgentMCPPolicy(launcher, cwd)
	return &policy
}

// claudeRawMCPConfig keeps every server field as raw JSON. The display-oriented CLI capability parser deliberately
// drops arguments, headers and environment values and must not be used to launch a server.
type claudeRawMCPConfig struct {
	Servers  map[string]json.RawMessage `json:"mcpServers"`
	Projects map[string]struct {
		Servers  map[string]json.RawMessage `json:"mcpServers"`
		Disabled []string                   `json:"disabledMcpServers"`
		// DisabledJSON covers .mcp.json servers the owner explicitly declined in this project.
		DisabledJSON []string `json:"disabledMcpjsonServers"`
	} `json:"projects"`
}

// writeClaudeAgentMCPAllowConfig writes a 0600 config containing only the allowed servers found in the profile and
// project sources. The returned path is content-addressed so a herdr resume command keeps pointing at a valid file
// while another start with a different workspace policy writes beside it.
func (n *Node) writeClaudeAgentMCPAllowConfig(cwd, configDir string, policy agentMCPPolicy) (string, error) {
	if n.dir == "" || len(policy.Servers) == 0 {
		return "", nil
	}
	wanted := make(map[string]bool, len(policy.Servers))
	for _, name := range policy.Servers {
		wanted[name] = true
	}
	files := make([]string, 0, 2)
	if configDir != "" && filepath.IsAbs(configDir) {
		files = append(files, filepath.Join(configDir, ".claude.json"))
	} else {
		files = append(files, filepath.Join(n.home, ".claude.json"))
	}
	if cwd != "" && filepath.IsAbs(cwd) {
		files = append(files, filepath.Join(cwd, ".mcp.json"))
	}

	merged := map[string]json.RawMessage{}
	disabled := map[string]bool{}
	var errs []error
	for _, path := range files {
		cfg, err := readClaudeRawMCPConfig(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for name, raw := range cfg.Servers {
			merged[name] = raw
		}
		if cwd == "" {
			continue
		}
		project, ok := cfg.Projects[filepath.Clean(cwd)]
		if !ok {
			project, ok = cfg.Projects[canonicalAgentMCPPath(cwd)]
		}
		if !ok {
			continue
		}
		for name, raw := range project.Servers {
			merged[name] = raw
		}
		for _, name := range project.Disabled {
			disabled[name] = true
		}
		for _, name := range project.DisabledJSON {
			disabled[name] = true
		}
	}

	selected := make(map[string]json.RawMessage, len(wanted))
	for name := range wanted {
		if disabled[name] || compat.IsMCPServer(name) {
			continue
		}
		raw, ok := merged[name]
		if !ok || len(raw) == 0 || len(raw) > maxClaudeMCPEntry {
			continue
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil || len(object) == 0 {
			errs = append(errs, fmt.Errorf("MCP server %q is not a JSON object", name))
			continue
		}
		var flags struct {
			Disabled bool `json:"disabled"`
		}
		if err := json.Unmarshal(raw, &flags); err == nil && flags.Disabled {
			continue
		}
		selected[name] = raw
	}
	if len(selected) == 0 {
		return "", errors.Join(errs...)
	}
	contents, err := json.Marshal(map[string]any{"mcpServers": selected})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(contents)
	path := filepath.Join(n.dir, "mcp-allow-"+hex.EncodeToString(sum[:12])+".json")
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		return "", err
	}
	if info, statErr := os.Stat(path); statErr == nil && info.Mode().IsRegular() {
		if err := os.Chmod(path, 0o600); err != nil {
			return "", err
		}
		return path, errors.Join(errs...)
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return "", statErr
	}
	if err := writeFileAtomic(path, contents); err != nil {
		return "", err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", err
	}
	return path, errors.Join(errs...)
}

func readClaudeRawMCPConfig(path string) (*claudeRawMCPConfig, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxClaudeMCPFileBytes {
		return nil, fmt.Errorf("%s is not a regular MCP config within %d bytes", path, maxClaudeMCPFileBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxClaudeMCPFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxClaudeMCPFileBytes {
		return nil, fmt.Errorf("%s is too large", path)
	}
	cfg := new(claudeRawMCPConfig)
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("read MCP config %s: %w", path, err)
	}
	return cfg, nil
}

// agentMCPCommandSuffix appends isolation to a Claude Agent command. A nil policy is the legacy resume behavior:
// no flag and no extra config. The Persona --mcp-config earlier in the command is untouched; Claude Code accepts the
// repeated flag, and strict mode ignores every source except those explicit --mcp-config values.
func (n *Node) agentMCPCommandSuffix(spec claudeLaunch, q func(string) string) string {
	policy := spec.MCPPolicy
	cwd := spec.Cwd
	if policy == nil && spec.ID != "" && n.state != nil {
		if previous, ok := n.state.get(spec.ID); ok {
			policy = previous.MCPPolicy
			if cwd == "" {
				cwd = previous.Cwd
			}
		}
	}
	if policy == nil {
		return ""
	}
	switch policy.Mode {
	case agentMCPInherit:
		return ""
	case agentMCPAllowlist:
		path, err := n.writeClaudeAgentMCPAllowConfig(cwd, spec.ConfigDir, *policy)
		if err != nil {
			n.logf("agent MCP policy: allowed servers for %s could not all be loaded: %v", spec.ID, err)
		}
		if path != "" {
			return " --strict-mcp-config --mcp-config " + q(path)
		}
	}
	// Unknown modes and allowlists whose definitions could not be read fail closed to Persona-only.
	return " --strict-mcp-config"
}
