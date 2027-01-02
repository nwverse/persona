// Package registry owns the machine roster, manager report generations and ownership moves.
// Runtime Machine connection state remains in the hub package.
//
//persona:layer application
package registry

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type entry struct {
	// OwnerRequired prevents a dedicated local entry from falling back to the
	// carrier when its separately persisted ownership is missing or unavailable.
	OwnerRequired bool   `json:"owner_required,omitempty"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	// Trust is a retired legacy hub.json field ("personal" / "work"); kept so existing configs keep loading and are
	// treated as ordinary personal computers.
	Trust string `json:"trust,omitempty"`
	// Kind: local | service (the hub dials the computer's connector, service.go) | link (the computer's persona-link
	// dials the hub, link.go) | ssh | tailcat (tailcat only, no ssh). ssh and tailcat are kept for hub.json files that
	// have them (docs/archive/operations/plan-hub-center.md 4).
	Kind    string `json:"kind"`
	SSHHost string `json:"ssh_host,omitempty"`
	// Address is a service computer's connector, host:port (its pin and credential are in Postgres); Proxy an optional
	// http:// or socks5:// host:port the hub dials it through (a computer reachable only from behind another machine).
	Address string `json:"address,omitempty"`
	Proxy   string `json:"proxy,omitempty"`
	// TailcatAddr is the machine's tailcat address (`personad node tailcat init` there): the way in when ssh does not
	// work, e.g. a computer behind NAT (tailcat.go, docs/server/server.md "tailcat hole punching"). A secret, like the token.
	TailcatAddr string `json:"tailcat_addr,omitempty"`
	Icon        string `json:"icon,omitempty"`
	// RemoteBin is the personad path on the remote machine (default ~/.persona/bin/personad).
	RemoteBin string `json:"remote_bin,omitempty"`
	// ClaudeConfigDirs are Claude Code config directories (CLAUDE_CONFIG_DIR of launchers) besides ~/.claude to look
	// in for sessions; those of running claudes are found by themselves. "~/" is the remote home.
	ClaudeConfigDirs []string            `json:"claude_config_dirs,omitempty"`
	CodexDiscovery   *bool               `json:"codex_discovery,omitempty"`
	CodexHomes       []string            `json:"codex_homes,omitempty"`
	CodexServers     []proto.CodexServer `json:"codex_servers,omitempty"`
	// Launchers adds configured wrappers or overrides the type reported by the node.
	Launchers []assistantwire.ConfiguredLauncher `json:"launchers,omitempty"`
	// LauncherRecovery bounds rediscovery of a missing Assistant launcher and names its only permitted substitutes.
	LauncherRecovery *assistantwire.LauncherRecovery `json:"launcher_recovery,omitempty"`
	// Botmux false: the machine's node does not list botmux's sessions and never runs botmux (docs/integrations/engines.md "botmux");
	// unset lists them, as before.
	Botmux *bool `json:"botmux,omitempty"`
	// PersonaStartedSessionsOnly limits Agents listings to sessions started by Persona on this computer.
	PersonaStartedSessionsOnly bool `json:"persona_started_sessions_only,omitempty"`
	// HerdrAutostart false: the machine's node never starts herdr's server itself when it is not running
	// (docs/integrations/engines.md "When herdr is not running"); unset starts it when needed.
	HerdrAutostart *bool `json:"herdr_autostart,omitempty"`
	// HerdrAutoinstall true: when the machine has no herdr, the node's own starts (at node start, before a start or
	// resume) install the pinned herdr first (docs/integrations/engines.md "When herdr is not installed"); unset only the Agents list's "Start" does.
	HerdrAutoinstall bool `json:"herdr_autoinstall,omitempty"`
	// ClaudeGlobalHooks true: the machine's node puts report-only hooks into its default claude config directory's
	// settings.json, so the sessions Persona did not start report their turns and cards too (docs/integrations/claude-integration.md
	// "Global report-only hooks"). Off unless set; false (or removing the key) takes them out again.
	ClaudeGlobalHooks bool `json:"claude_global_hooks,omitempty"`
	// UsageWindows defaults on. Account-pool gateways are configured separately by the manager.
	UsageWindows                  *bool    `json:"usage_windows,omitempty"`
	UsageWindowsDisabledProviders []string `json:"usage_windows_disabled_providers,omitempty"`

	// ClaudeStartDir is the CLAUDE_CONFIG_DIR the agents Persona starts with plain claude use on this machine, for a
	// computer whose claude is logged in under a profile directory rather than ~/.claude (#1459); "~/" is the remote
	// home. Unset, claude uses its default. Launchers (a ~/.zshrc alias, a managed one) keep their own.
	ClaudeStartDir string `json:"claude_start_dir,omitempty"`
	// InboxDir is where files sent to this machine to keep land (dest=inbox, phone to computer and computer to
	// computer, docs/protocol/file-transfer.md): "~/" is the remote home, or an absolute folder in it. Unset,
	// proto.DefaultInboxDir. The node refuses a folder the phone may not write to.
	InboxDir string `json:"inbox_dir,omitempty"`
	// ExtraPath are directories the machine's node puts in front of its PATH, for the tools a service's PATH lacks
	// (#10127): "~/" is the remote home, or absolute. The node adds mise's and asdf's shims by itself.
	ExtraPath []string `json:"extra_path,omitempty"`
}

// Entry is the exact persisted hub.json machine configuration shape.
type Entry = entry

// WithoutName returns the entry with its name cleared.
func WithoutName(c Entry) Entry { c.Name = ""; return c }

// ForMesh removes secrets before sending an entry to another mesh hub.
func ForMesh(c Entry) Entry {
	c.SSHHost, c.TailcatAddr, c.RemoteBin, c.Address, c.Proxy = "", "", "", "", ""
	return c
}
