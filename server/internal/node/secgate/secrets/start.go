package secrets

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// refusal refuses a start before anything of it ran.
func refusal(code, message string) error {
	return &rpc.Error{Code: code, Message: message, Data: json.RawMessage(`{"delivered":"none"}`)}
}

// RefuseStart is the refusal of a start that cannot take a hand-off at all.
func RefuseStart() error {
	return refusal("secret_env_agent", "secrets can be handed only to a new Claude Code start in a terminal, with a provider added in Persona, plain claude, "+
		"a launcher script on PATH or a function or alias of the login shell")
}

// Launcher is a start's launcher as this computer knows it.
type Launcher struct {
	name           string
	managed        bool
	agent          string // a managed one's
	listed         bool
	source, script string // a listed one's: where the computer found it, and its script's path
}

// Managed is a provider added in Persona, which runs agent.
func Managed(name, agent string) Launcher { return Launcher{name: name, managed: true, agent: agent} }

// Local is any other launcher: whether the computer lists it as a Claude Code launcher that is no runtime's, and then
// where it found it (proto.Launcher.Source) and the path of its script.
func Local(name, source, script string, listed bool) Launcher {
	return Launcher{name: name, listed: listed, source: source, script: script}
}

// launch is how a start with a hand-off's values runs its launcher (Start.Command): through the managed provider,
// the wrapper script at script (exec'd by personad, no shell between), or, shell, a function or alias of the login
// shell (personad execs that shell to run it, #20563). The zero launch is plain claude.
type launch struct {
	managed, shell bool
	script         string
}

// launch is how l takes a hand-off, false when it cannot: a Claude Code launcher this computer lists (owner decision
// 2026-12-02: any launcher script, and shell functions and aliases), never another agent or a runtime.
func (l Launcher) launch() (launch, bool) {
	switch {
	case l.managed:
		return launch{managed: true}, l.agent == "claude"
	case l.name == "claude":
		return launch{}, true
	case !l.listed || !shellcmd.NameRe.MatchString(l.name):
		return launch{}, false
	}
	switch l.source {
	case "path":
		return launch{script: l.script}, filepath.IsAbs(l.script)
	case "", "zshrc":
		return launch{shell: true}, true
	}
	return launch{}, false
}

// Start is the hold a start has on the values it was approved: its ticket, which no other start may name, and how its
// launcher takes them.
type Start struct {
	stage    *Stage
	ticket   string
	launcher string
	launch   launch
}

// Reserve gives ticket to the start that names it first. Only a new Claude Code start in a terminal through a launcher
// that takes one may, with the ticket staged; no other start may name it then.
func (s *Stage) Reserve(ticket, kind, resume string, l Launcher) (Start, error) {
	if kind != "claude" || resume != "" {
		return Start{}, RefuseStart()
	}
	launch, ok := l.launch()
	if !ok {
		return Start{}, RefuseStart()
	}
	if !s.reserve(ticket) {
		return Start{}, refusal(proto.CodeSecretEnvGone, errTicketGone.Error())
	}
	return Start{stage: s, ticket: ticket, launcher: l.name, launch: launch}, nil
}

// CheckTicket refuses a ticket that is not staged, or already some start's: session.start asks before it starts, and
// the start then takes it (Reserve).
func (s *Stage) CheckTicket(ticket string) error {
	if !s.has(ticket) {
		return refusal(proto.CodeSecretEnvGone, errTicketGone.Error())
	}
	return nil
}

// Drop ends a start that failed: nothing else may fetch its values.
func (h Start) Drop() { h.stage.take(h.ticket, false) }

// Command is line, the start's Claude command line, run through `personad launch --ticket`: command, the shell words
// line starts the launcher with, is replaced, the rest is as it was. A directory that command gives plain claude stays
// in front. q quotes for the shell; no start on Windows holds a ticket (Stage.Answer), so that shell is a POSIX one.
func (h Start) Command(line, command, personad string, q func(string) string) string {
	rest := strings.TrimPrefix(line, command)
	run := q(personad) + " launch --ticket " + q(h.ticket) + " "
	switch {
	case h.launch.managed:
		return run + h.launcher + rest
	case h.launch.script != "":
		return run + "-- " + q(h.launch.script) + rest
	case h.launch.shell:
		return run + "--shell -- " + h.launcher + rest
	}
	return strings.TrimSuffix(command, "claude") + run + "-- claude" + rest
}
