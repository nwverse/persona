package terminal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// A start types its command into a fresh pane a moment after the tab is made, often before the shell's line editor
// has taken the terminal: until then the tty is in canonical mode, whose line limit is 1024 bytes on macOS
// (MAX_CANON), and herdr refuses a longer line up front (pane_send_failed). The whole command — the unset of the
// assistant's environment, PERSONA_HOME, HERDR_AGENT, a managed launcher's flags, the first message — is often longer
// (#2022). herdr-core pastes it into the same canonical tty, and Orca writes it there as is: past 1024 bytes the rest
// and the Enter are dropped and the line sits unrun at the prompt (#5450). So in a herdr, herdr-core or Orca pane
// whose shell can source a file, the node writes the command to a file only the user can read and types `. <file>`:
// the shell runs the same command as if typed (a launcher that is an alias or a function still works), and the file
// removes itself first. Other hosts get the command typed as before.

// StartSite supplies the local process policy and cleanup of a failed workspace start.
type StartSite interface {
	StartScope(anchor string, shells ...string) string
	CloseFailedStartTab(context.Context, host.Launcher, *host.Created, string, string) bool
}

type Shell interface {
	Native(context.Context) (string, []byte, bool)
	UsesFile(...string) bool
	Prepare(cmd, anchor, root, scope string, shells ...string) (line, path string, content []byte, err error)
}

type WorkspaceLaunch interface {
	Root() string
	BeforeDispatch(string) error
}

// Starter is bound to the launcher and workspace selected at admission.
type Starter struct {
	launch  host.Launcher
	site    StartSite
	shell   Shell
	backend WorkspaceLaunch
	adopted bool
}

func NewStarter(launch host.Launcher, site StartSite, shell Shell, backend WorkspaceLaunch, adopted bool) Starter {
	return Starter{launch, site, shell, backend, adopted}
}

// Typed retains the exact command for the shell's response and a possible verified retry.
type Typed struct {
	shell   Shell
	launch  host.Launcher
	created *host.Created
	line    string
	path    string
	// script is the exact agent-start-*.sh content written at path, retained so a failed start can preserve it after
	// the shell's first line and done() delete the file (#21297).
	script []byte
}

func (t *Typed) Line() string { return t.line }

func (t *Typed) Path() string { return t.path }

// Done removes the start file if the shell has not read it yet.
func (t *Typed) Done() {
	if t.path != "" {
		_ = os.Remove(t.path)
	}
}

// preserveScript returns the script content, reading a still-on-disk file when the in-memory copy is absent.
func (t *Typed) PreserveScript() (name string, content []byte) {
	if t == nil || t.path == "" {
		return "", nil
	}
	name = t.path
	if len(t.script) > 0 {
		return name, t.script
	}
	if b, err := os.ReadFile(t.path); err == nil {
		return name, b
	}
	return name, nil
}

// again types the same line once more, for a shell that did not take it (startLineRejected): its start file is still
// there, so nothing of it ran. A file the shell has read (and removed) is not typed again.
func (t *Typed) Again(ctx context.Context) error {
	if _, _, native := t.shell.Native(ctx); native {
		return errors.New("a native terminal start cannot be replayed")
	}
	if t.path != "" {
		if _, err := os.Stat(t.path); err != nil {
			return fmt.Errorf("the start file is gone (the shell ran it): %w", err)
		}
	}
	if err := t.launch.Run(ctx, t.created.Pane, t.line); err != nil {
		return StartRunError(err)
	}
	return nil
}

func (n Starter) Type(ctx context.Context, created *host.Created, ws, anchor, cmd string, closeOnError bool, shells ...string) (*Typed, error) {
	launch := n.launch

	if path, script, native := n.shell.Native(ctx); native {
		return &Typed{shell: n.shell, launch: launch, created: created, path: path, script: script}, nil
	}
	var root, scope string
	backend := n.backend
	if backend != nil {
		root = backend.Root()
	}
	if n.shell.UsesFile(shells...) {
		scope = n.site.StartScope(anchor, shells...)
	}
	line, path, script, err := n.shell.Prepare(cmd, anchor, root, scope, shells...)
	if err != nil {
		if closeOnError {
			CloseNewTab(ctx, n.adopted, launch, created, ws)
		}
		return nil, err
	}
	t := &Typed{shell: n.shell, launch: launch, created: created, line: line, path: path, script: script}
	if backend != nil {
		if err := backend.BeforeDispatch(anchor); err != nil {
			t.Done()
			if closeOnError {
				CloseNewTab(ctx, n.adopted, launch, created, ws)
			}
			return nil, err
		}
	}
	if err := launch.Run(ctx, created.Pane, t.line); err != nil {
		t.Done()
		if closeOnError {
			n.site.CloseFailedStartTab(ctx, launch, created, ws, anchor)
			return nil, StartRunError(err)
		}
		return t, StartRunError(err)
	}
	return t, nil
}

// StartRunError distinguishes a rejected command from an ambiguous launcher error.
func StartRunError(err error) error {
	var he *herdr.Error
	if (errors.As(err, &he) && he.Code == "pane_send_failed") || strings.Contains(err.Error(), "pane_send_failed") {
		return sessionexec.Refusal(proto.CodeTerminalNotReady, "the computer's terminal did not take the start command: "+err.Error(),
			map[string]bool{"retryable": true})
	}
	return fmt.Errorf("run launcher: %w", err)
}

// closeNewTab closes the tab a start made (newTab) once the start has failed: left open it is an empty shell, and a
// retry opens another. A pane the user picked ("Run Agent Here") stays.
func CloseNewTab(ctx context.Context, adopted bool, launch host.Launcher, created *host.Created, ws string) bool {
	org, ok := launch.(host.Organizer)
	if !ok || adopted {
		return false
	}
	space := created.SpaceID
	if space == "" {
		space = ws
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return org.Close(cctx, created.Pane, space, created.SlotID) == nil
}
