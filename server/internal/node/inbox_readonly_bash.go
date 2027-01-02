package node

import (
	"errors"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/cmdrules"
	"github.com/nwverse/persona/server/internal/node/secgate/inboxpolicy"
	pathgate "github.com/nwverse/persona/server/internal/node/secgate/paths"
	"github.com/nwverse/persona/server/internal/proto"
)

// inboxBashHost binds the secgate Inbox read-only Bash core to the authoritative Node
// environment: home/state directories, symlink resolution, the Node secret-path guard,
// the executable-env classifier, and the shared read-outside policy predicates. The core
// stays free of imports from the internal/node root package and the larkgate engine.
func (n *Node) inboxBashHost() secgate.InboxBashHost {
	return secgate.NewInboxBashHost(
		secgate.WithInboxHome(n.home),
		secgate.WithInboxDir(n.dir),
		secgate.WithInboxStateDirs(n.workRoots.StateAndWorkDirs(n.home, n.dir), n.workRoots.Err(n.home, n.dir)),
		secgate.WithInboxRealPath(func(p string) (string, error) {
			real, err := n.pathGuard().RealPath(p)
			if err != nil && (errors.Is(err, localpath.ErrOffLimits) || errors.Is(err, localpath.ErrTooManyLinks)) {
				return real, secgate.ErrPathResolutionDenied
			}
			return real, err
		}),
		secgate.WithInboxResolveExisting(realPath),
		secgate.WithInboxSecretPathDenied(func(path, base string, recursive bool) bool {
			return n.inboxPolicyEngine().SecretPathDeniedFor(inboxpolicy.OwnSteps{}, path, base, recursive)
		}),
		secgate.WithInboxEnvManaged(func(name string) bool { return cmdrules.IsExecEnvName(name) || larkgate.LarkShellManaged(name) }),
		secgate.WithInboxInspectSortArgs(larkgate.InspectSortArgs),
		secgate.WithInboxReadGuarded(nodeassistant.ReadGuarded),
		secgate.WithInboxSearchCovers(nodeassistant.SearchCovers),
		secgate.WithInboxGrepReadsCredentials(nodeassistant.GrepReadsCredentials),
		secgate.WithInboxCredentialName(larkgate.CredentialName),
		secgate.WithInboxJoinUncleaned(inboxpolicy.JoinUncleaned),
		secgate.WithInboxExpandHomeUncleaned(inboxpolicy.ExpandHomeUncleaned),
		secgate.WithInboxLiteralTildePresent(inboxpolicy.LiteralTildePresent),
		secgate.WithInboxOriginalAndResolved(inboxpolicy.OriginalAndResolved),
	)
}

// inboxLocalReadOnlyBash proves that a Bash command run by an origin:inbox default-mode
// session is strictly local and read-only through the four fail-closed layers implemented
// in server/internal/node/secgate/inbox_readonly_bash.go. This adapter precomputes the
// Lark gate verdict (the one piece that closes over internal/node/larkgate) into the strong
// typed secgate.InboxGateVerdict and supplies the Node host.
func (n *Node) inboxLocalReadOnlyBash(command, cwd, launchCwd string, cfg proto.AssistantLark, v larkgate.LarkVerdict) bool {
	clean := len(v.Deny) == 0 && !v.CliWrite && len(v.Unread) == 0 && !v.Unparsed && !v.Dynamic && !v.Unsure
	allCallsReadOnlyAllowed := true
	calls := make([]secgate.InboxGateCall, 0, len(v.Calls))
	for _, c := range v.Calls {
		if !larkgate.LarkCallRead(cfg.Gates, c) || larkgate.LarkDecision(cfg, c) != "allow" || !larkgate.LarkCallCanBypass(cfg.Gates, c) ||
			c.IsCLIResourceDownload() || c.FileBody || c.QueryUnknown || c.DataInQuery {
			allCallsReadOnlyAllowed = false
		}
		calls = append(calls, secgate.NewInboxGateCall(c.CLI, c.Gate, c.Args))
	}
	verdict := secgate.NewInboxGateVerdict(clean, allCallsReadOnlyAllowed, calls)
	return secgate.CheckInboxBash(n.inboxBashHost(), command, cwd, launchCwd, cfg.Gates, verdict)
}

// inboxReadOnlyLocalCommand delegates the Category A/B local read-only command classifier
// (used by the Cursor probe seam) to the secgate core.
func (n *Node) inboxReadOnlyLocalCommand(cmd string, args []string, baseCwd string, pipedIn bool) bool {
	return secgate.CheckInboxLocalCommand(n.inboxBashHost(), cmd, args, baseCwd, pipedIn)
}

// inboxReadOnlyPathAllowed delegates the Layer-3 path guard (used by the Cursor probe and
// pathguard climb tests) to the secgate core with the Node host bound.
func (n *Node) inboxReadOnlyPathAllowed(arg, baseCwd string, recursive bool) bool {
	return secgate.CheckInboxPathAllowed(n.inboxBashHost(), arg, baseCwd, recursive)
}

// inboxSecretDenyEntries assembles the node-local secret path entries from the hub data dir,
// the home secret lists and the known agent/Antigravity directories. This is the Node field
// extraction the policy core cannot own.
func (n *Node) inboxSecretDenyEntries(includeAgy bool) []inboxpolicy.SecretEntry {
	claude, codex := n.knownAgentDirs()
	claudeSecretNames, codexSecretNames := pathgate.CredentialNames()
	var agyRoots []string
	if includeAgy {
		agyRoots = inboxpolicy.BuildAgyRoots(n.agyDataRoot(), n.home, proto.ExpandHome)
	}
	return inboxpolicy.BuildSecretDenyEntries(inboxpolicy.SecretDenySpec{
		Dir: n.dir, Home: n.home, DataSecrets: identity.DataSecrets, DataCredentialGlobs: identity.DataCredentialGlobs(),
		DataSecretDirs: identity.DataSecretDirs, SecretDirs: machinefile.SecretHomeDirs, SecretFiles: machinefile.SecretHomeFiles,
		AgyManagedProfileDir: identity.AgyManagedProfileDir, ClaudeDirs: claude, ClaudeSecretNames: claudeSecretNames,
		CodexDirs: codex, CodexSecretNames: codexSecretNames, IncludeAgy: includeAgy, AgyRoots: agyRoots,
	})
}

func (n *Node) inboxRuntimePolicy(cwds ...string) inboxpolicy.RuntimePolicy {
	return inboxpolicy.BuildRuntimePolicy(inboxpolicy.PatternsFromEntries(n.inboxSecretDenyEntries(true)), n.inboxMemoryPatterns(cwds...))
}

// inboxMemoryPatterns builds patterns for the assistant's shared auto-memory directories (default profile and any other
// configured profile copies) for the assistant workspace(s) in cwds, n.dir/assistant, and n.home/.persona/assistant.
func (n *Node) inboxMemoryPatterns(cwds ...string) []string {
	assistantHome := ""
	if n.home != "" {
		assistantHome = identity.AssistantDir(n.home)
	}
	return inboxpolicy.BuildSharedMemoryDenyPaths(inboxpolicy.BuildSharedMemoryDirs(n.dir, assistantHome, cwds, nodeassistant.OneMemory, localext.MemoryKey, n.memoryOwner().Dir, n.projectDirs()))
}

// inboxPolicyEngine builds the pure decision engine bound to this Node's filesystem boundary.
// Node sentinel errors are mapped to the package's fail-closed sentinels so the core can use
// errors.Is without importing internal/node.
func (n *Node) inboxPolicyEngine() *inboxpolicy.Engine {
	return inboxpolicy.NewEngine(
		inboxpolicy.WithHome(n.home),
		inboxpolicy.WithResolver(func(p string) (string, error) {
			real, err := n.pathGuard().RealPath(p)
			if err != nil {
				if errors.Is(err, localpath.ErrOffLimits) {
					return real, inboxpolicy.ErrOffLimits
				}
				if errors.Is(err, localpath.ErrTooManyLinks) {
					return real, inboxpolicy.ErrTooManyLinks
				}
				return real, err
			}
			return real, nil
		}),
		inboxpolicy.WithOffLimits(func(p string) error {
			if err := n.pathGuard().OffLimits(p); err != nil && errors.Is(err, localpath.ErrOffLimits) {
				return inboxpolicy.ErrOffLimits
			}
			return nil
		}),
		inboxpolicy.WithSecretPatterns(func() []string { return inboxpolicy.PatternsFromEntries(n.inboxSecretDenyEntries(true)) }),
		inboxpolicy.WithAgyRoots(func() []string { return inboxpolicy.BuildAgyRoots(n.agyDataRoot(), n.home, proto.ExpandHome) }),
		inboxpolicy.WithMemoryPatterns(n.inboxMemoryPatterns),
	)
}
