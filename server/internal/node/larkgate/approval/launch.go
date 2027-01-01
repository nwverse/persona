package approval

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/guest"
	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/secgate"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
)

// Launch prepares command wrappers and selects the lifetime of proxy addresses.
type Launch struct {
	link         larkgate.Link
	cli          larkgate.CLILookup
	home, dir    string
	preparations *toolgate.Preparations
	skillsMu     *sync.Mutex
	logger       *log.Logger
	categories   func(string, string) (string, bool)
}

func NewLaunch(link larkgate.Link, cli larkgate.CLILookup, home, dir string) Launch {
	return Launch{link: link, cli: cli, home: home, dir: dir}
}
func (l Launch) WithSkills(prepared *toolgate.Preparations, mu *sync.Mutex, logger *log.Logger, categories func(string, string) (string, bool)) Launch {
	l.preparations, l.skillsMu, l.logger, l.categories = prepared, mu, logger, categories
	return l
}

const TrackKindEnv = "PERSONA_TRACK_KIND"

// MainSpace is PERSONA_SPACE outside any space: the assistant's main conversations and the ones beside them.
const MainSpace = "main"

// Space is the space of the conversation an assistant process runs in, from its trusted directory (as
// healthdeny.go and the gate decide it): its slug (identity.SpaceHealth for a health space) or MainSpace.
func Space(cwd string) string {
	if s := identity.SpaceOf(cwd); s != "" {
		return s
	}
	return MainSpace
}

// Process puts the skills in the assistant's directory (the user's from ~/.persona/skills, linked, the
// built-in ones and the plugins', assistantskills) and gives its process what its gated commands need: each gate's
// command on PATH (a wrapper running the skill's script, when the skill is there) and its env. A gate with Auth keeps
// its credentials in the node: its BaseEnv is this process's own address at the gate proxy, and neither its Secret
// nor what Auth puts on the requests is given (larkgate.Proxy, #1317); release takes the addresses back once the
// process is gone. session is the conversation the process was started for: the proxy tells the manager of the writes
// that went out under it. A process started in a space gets addresses that let a write through only once the
// phone confirmed it, whatever the rules allow (Gate.Check holds the gated command to the same). Without a config from
// the hub the commands say their API is not reachable.
//
// The process also learns its conversation's space, PERSONA_SPACE (Space): every gated command reaches every
// space, and one meant for one space alone (the health space's) checks this instead of its working directory, which a
// `cd` in front of the command changes without a confirmation (#6003).
func (n Launch) Process(cwd, session string) (env []string, release func()) {
	env, release, _ = n.Pending(cwd, session)
	return env, release
}

// Pending is Process for a process that may start before its conversation has an id (a new Codex
// conversation gets it from its thread): name tells the id once it is known, and the addresses opened so far stand for it
// (larkgate.Proxy.NameAddr).
func (n Launch) Pending(cwd, session string) (env []string, release func(), name func(session string)) {
	return n.prepare(cwd, session, false)
}

// Runtime builds the generated command and environment snapshot for a local runtime's dedicated Assistant
// worker using session-scoped gate proxy leases. For an existing session (session != ""), each proxied or relayed gate
// idempotently reuses its (session, command) proxy address across turns, mode changes, forks, interrupt-only assistant
// closes, and same-instance reconnects until explicit runtime close, instance replacement, or disconnect past grace.
// For a new start (session == ""), fresh unnamed proxy addresses are opened; the caller must either bind them with
// bind(sessionID) once session.start succeeds or call release() if starting fails.
func (n Launch) Runtime(cwd, session string) (env []string, release func(), bind func(session string)) {
	return n.prepare(cwd, session, true)
}

func (n Launch) prepare(cwd, session string, sessionScoped bool) (env []string, release func(), name func(session string)) {
	var released []func()
	release = func() {
		for _, f := range released {
			f()
		}
	}
	skills := filepath.Join(cwd, ".claude", "skills")
	if n.preparations.Prepared(cwd) {
		n.preparations.SyncRuntime(cwd, skills, n.skillsMu, n.logger)
	}
	bin := toolgate.AssistantBin(n.dir, n.home, cwd)
	_ = os.MkdirAll(bin, 0o755)
	space := Space(cwd)
	inSpace := identity.SpaceOf(cwd) != ""
	remote := n.link.RemoteSession(session)
	gp := n.link.Proxy()
	if inSpace {
		gp.MarkSpace(session) // Gate.Check decides the conversation's space by this, not by the directory a hook runs in
	}
	if remote {
		gp.MarkRemote(session)
	}
	var bases []string // the addresses opened for this process or pending start
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg := n.link.Config(ctx)
	basePath := workspace.NodePath.Current()
	if secgate.OpGuardActive(n.dir) {
		_ = secgate.EnsureOpGuard(n.dir)
		basePath = secgate.PrependPathList(basePath, secgate.OpGuardBinDir(n.dir))
	}
	path := bin
	if basePath != "" {
		path += string(os.PathListSeparator) + basePath
	}
	// Non-login shells may lack the CLI's install directory. Keep existing commands first.
	if cfg.CLI != nil {
		dir := filepath.Dir(n.cli.Bin(cfg.CLI))
		if filepath.IsAbs(dir) && !slices.Contains(filepath.SplitList(path), dir) {
			path += string(os.PathListSeparator) + dir
		}
	}
	env = []string{"PATH=" + path, "PERSONA_ASSISTANT_BIN=" + bin,
		"PERSONA_SPACE=" + space}
	env = append(env, secgate.OpGuardEnvList(n.dir)...)
	if kind := n.preparations.TrackKind(cwd); kind != "" {
		env = append(env, TrackKindEnv+"="+kind) // track_kind_env.go
	}
	if cats, known := n.categories(cwd, session); known {
		env = append(env, assistant.CategoriesEnv+"="+cats) // categories_env.go
	}
	wrote := map[string]bool{}
	for _, g := range cfg.Gates {
		if !larkgate.SafeCommandName(g.Command) || g.Script == "" {
			continue
		}
		script := Script(n.dir, n.home, cwd, &g)
		if script == "" {
			continue
		}
		wrapper := larkgate.GateCommandWrapper(g, script)
		_ = os.WriteFile(filepath.Join(bin, g.Command), []byte(wrapper), 0o755)
		wrote[g.Command] = true
		held := map[string]bool{} // credentials the proxy adds: not for the assistant's process
		base := ""
		if g.Auth != nil && g.BaseEnv != "" {
			for _, s := range g.Secret {
				held[s] = true
			}
			for _, m := range larkgate.GateAuthRef.FindAllStringSubmatch(g.Auth.Value, -1) {
				held[m[1]] = true
			}
			if g.Relay && g.SocketEnv != "" {
				held[g.SocketEnv] = true // the manager's machine's socket: the proxy relays there (#12904)
			}
			if sessionScoped && session != "" {
				if b, err := gp.OpenSession(g.Command, session, inSpace, remote); err != nil {
					// Its credentials stay out all the same: without the base too, the command fails plainly.
					n.logger.Printf("assistant: %s: gate proxy: %v", g.Command, err)
					held[g.BaseEnv] = true
				} else {
					base = b
				}
			} else if b, done, err := gp.OpenIn(g.Command, session, inSpace, remote); err != nil {
				// Its credentials stay out all the same: without the base too, the command fails plainly.
				n.logger.Printf("assistant: %s: gate proxy: %v", g.Command, err)
				held[g.BaseEnv] = true
			} else {
				base, released, bases = b, append(released, done), append(bases, b)
			}
		}
		keys := make([]string, 0, len(g.Env))
		for k := range g.Env {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		wroteBase := false
		for _, k := range keys {
			if held[k] || !larkgate.ValidEnvName(k) || compat.ReservedEnv(k) || k == "PATH" {
				continue
			}
			v := g.Env[k]
			if k == g.BaseEnv && base != "" {
				v, wroteBase = base, true
			}
			env = append(env, k+"="+v)
		}
		// The address is the process's way to the proxy even when the gate names no other environment of its own: it
		// must not stay out just because g.Env is empty or lacks g.BaseEnv (#13540).
		if base != "" && !wroteBase && !held[g.BaseEnv] && larkgate.ValidEnvName(g.BaseEnv) && !compat.ReservedEnv(g.BaseEnv) && g.BaseEnv != "PATH" {
			env = append(env, g.BaseEnv+"="+base)
		}
	}
	larkgate.RemoveStaleWrappers(bin, wrote)
	if cfg.CLI != nil && cfg.CLI.Profile != "" {
		env = append(env, larkgate.LarkProfileEnvName+"="+cfg.CLI.Profile)
	}
	name = func(id string) {
		if id == "" {
			return
		}
		isRemote := remote || n.link.RemoteSession(id)
		for _, b := range bases {
			if sessionScoped {
				gp.BindSessionAddr(b, id, inSpace, isRemote)
			} else {
				gp.NameAddr(b, id, isRemote)
			}
		}
		if inSpace {
			gp.MarkSpace(id)
		}
		if isRemote {
			gp.MarkRemote(id)
		}
	}
	return env, release, name
}

// Script resolves the gate script in the same view used by launch and usage validation.
func Script(dir, home, cwd string, g *proto.CommandGate) string {
	if g == nil {
		return ""
	}
	return assistantskills.GateScript(cwd, guest.AssistantDirOf(dir, home, ".persona/assistant"), assistantskills.UserDir(), g.Script)
}
