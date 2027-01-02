package codexterminal

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codextakeover"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/osproc"
)

// CodexStart is `personad codex-start <file>`: it claims the file, changes to
// its directory and runs its words with the message after "--".
func CodexStart(args []string, platform Platform) error {
	if len(args) >= 2 && args[0] == "--herdr-resume" {
		f, err := platform.Restore(args[1:])
		if err != nil {
			return err
		}
		return runStartFile(f, true, platform)
	}
	return startFromFile(args, true, platform)
}

// TabStart resumes a runtime-provided command, such as pi, in a new tab.
func TabStart(args []string, platform Platform) error {
	return startFromFile(args, false, platform)
}

func startFromFile(args []string, codex bool, platform Platform) error {
	if len(args) != 1 {
		return errors.New(codexstart.StartErrorPrefix + " usage: personad codex-start <file>")
	}
	b, err := ClaimCodexStartFile(args[0])
	var f codexstart.StartFile
	if err == nil {
		f, err = codexstart.DecodeStartFile(b)
	}
	if err != nil {
		return fmt.Errorf("%s the first message is gone: %v", codexstart.StartErrorPrefix, err)
	}
	return runStartFile(f, codex, platform)
}

// claimWait bounds how long codex-start tries again a claim another program holds up; claimRename renames and
// claimRetryable tells such a refusal (claimBusy), variables so a test can hold a claim up.
var (
	claimWait      = 2 * time.Second
	claimRename    = os.Rename
	claimRetryable = codextakeover.ClaimBusy
)

// ClaimCodexStartFile takes codex-start's file at path: renamed away first, then read and removed. A file the node
// withdrew first is gone: an error, and nothing of it runs.
func ClaimCodexStartFile(path string) ([]byte, error) {
	return codexstart.ClaimStartFile(path, codexstart.NewClaimPorts(claimRename, claimRetryable, claimWait))
}

// runStartFile changes this process into what f starts: each step changes one launch, and the last replaces the process.
func runStartFile(f codexstart.StartFile, isCodex bool, platform Platform) error {
	l, err := codexstart.Enter(f, isCodex, platform.AgentEnv())
	if err != nil {
		return err
	}
	if f.Source.Role != "" {
		bin, _ := os.Executable()
		l.SetEnv(modelswitch.ModelSourceEnvironment(f.Source, bin)...)
		if hosts := modelswitch.AdoptSourceHosts(f.SourceHosts); hosts != "" {
			l.SetEnv(hosts)
		}
	}
	if err := l.TakeAssignments(); err != nil {
		return err
	}
	platform.Guard(l)
	shell := platform.Shell()
	if err := l.Resolve(shell, platform.NativeExecutable); err != nil {
		return err
	}
	l.KeepOwnProcess(func(argv []string) bool { return codex.HasReadOnlyNetworkArgs(argv, codexstart.ValueFlags) })
	l.TakeSource(modelswitch.CodexModelSource)
	if err := l.AddMessage(GuardWritable); err != nil {
		return err
	}
	path, argv, env, err := l.Command(shell, platform, codexstart.CheckCommandLine, platform.Fallback)
	if err != nil {
		return err
	}
	return osproc.Exec(path, argv, env)
}

type Platform interface {
	Restore([]string) (codexstart.StartFile, error)
	Shell() codexstart.LoginShell
	AgentEnv() string
	NativeExecutable(string) string
	Fallback(string, []string) ([]string, error)
	codexstart.Boundary
	Guard(*codexstart.Launch)
}
