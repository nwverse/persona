package startflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Native archive (docs/protocol/protocol.md "session.archive"): when the user archives an agent session in Persona,
// its manager also asks the tool that owns it to archive it with the tool's own, reversible archive, and to restore
// it on unarchive. Nothing is ever deleted, and no file is moved by Persona itself:
//
//   - Codex: the app-server's thread/archive / thread/unarchive (it moves the rollout to archived_sessions and back,
//     the Codex App shows it under Archived). Through an app-server the node is connected to for that CODEX_HOME when
//     there is one (the Codex App, the shared daemon); otherwise `codex archive|unarchive <thread>`, which runs the same
//     method on an app-server of its own. A thread still open in a terminal pane, or (from the command line) held by
//     any Codex process, is not archived (Codex refuses a second writer too): it waits until that Codex exits.
//   - A runtime (docs/integrations/runtimes.md): its driver's archive / unarchive, when it declares caps.archive.
//   - Anything else (Claude Code, which has no archive of its own for local sessions; Orca; opencode; pi): answered
//     {native: "unsupported"}, and the archive stays Persona's alone.
//
// Both calls are idempotent: a session already in the asked state answers done (already: true).

const (
	NativeArchiveDone        = "done"
	NativeArchiveUnsupported = "unsupported"
)

// Refusal codes: the manager keeps the native archive pending and tries again later.
const (
	NativeArchiveBusy   = "native_archive_busy"   // the agent is working
	NativeArchiveLive   = "native_archive_live"   // a Codex process still has the thread open
	NativeArchiveFailed = "native_archive_failed" // the tool refused or failed
)

type ArchiveSource interface {
	AgyHandoffConversation(string) string
	CodexThread(string) (string, string, bool)
}
type AssistantOwnership interface {
	IsAssistantSession(string) bool
	Carries(string) bool
}
type ThreadArchive interface {
	ArchiveCodex(context.Context, string, string, string, bool) (inputwire.ArchiveResult, error)
}
type Archive struct {
	driver    ArchiveSource
	assistant AssistantOwnership
	panes     *panes.PaneBook
	threads   ThreadArchive
}

func NewArchive(source ArchiveSource, assistant AssistantOwnership, book *panes.PaneBook, threads ThreadArchive) Archive {
	return Archive{source, assistant, book, threads}
}
func ArchiveUnsupported(why string) inputwire.ArchiveResult {
	return inputwire.ArchiveResult{Native: NativeArchiveUnsupported, Reason: why}
}

// Native archives (archive) or restores session id in the tool that owns it. A runtime's session does not
// come here: runtimeHandle answers for it.
func (n Archive) Native(ctx context.Context, id string, archive bool) (inputwire.ArchiveResult, error) {
	if !nodeclient.ValidSessionID(id) {
		if strings.HasPrefix(id, "agy-") || n.driver.AgyHandoffConversation(id) != "" {
			// An agy row no runtime took (runtimes_calls.go): a pane's (otherSession), or a conversation's own while no
			// Antigravity companion lists it. Antigravity keeps no archive of its own either way (#14520).
			return ArchiveUnsupported("agy has no archive of its own"), nil
		}
		return inputwire.ArchiveResult{}, fmt.Errorf("invalid session id %q", id)
	}
	if n.assistant.IsAssistantSession(id) || n.assistant.Carries(id) {
		return ArchiveUnsupported("assistant conversations are archived by the assistant"), nil
	}
	if home, thread, ok := n.driver.CodexThread(id); ok {
		return n.threads.ArchiveCodex(ctx, id, home, thread, archive)
	}
	agent := "claude"
	if a, live := n.panes.View().AgentOK(id); live && a.Agent != "" {
		agent = a.Agent
	}
	return ArchiveUnsupported(agent + " has no archive of its own"), nil
}

// RuntimeArchive returns whether the observed runtime generation was retired.
func RuntimeArchive[T any](ctx context.Context, method, id, token, label string, supported bool, turns *sessionexec.Directory, starts, switches sessionexec.Startup, directory interface {
	MarkArchivedAtGen(T, string, uint64, bool) bool
}, h T, expectGen uint64, call func(string, any) (json.RawMessage, error)) (any, error, bool) {
	// Its own archive (archive.go): one that has none keeps the archive Persona's alone.
	if !supported || strings.Contains(id, "@") {
		return ArchiveUnsupported(label + " has no archive the node can drive"), nil, false
	}
	if method == "session.archive_guarded" && strings.TrimSpace(token) == "" {
		return nil, sessionexec.Refusal("bad_request", "retirement_token is required", nil), false
	}
	if method == "session.archive" || method == "session.archive_guarded" {
		release, err := turns.InputTurn(ctx, id, starts, switches)
		if err != nil {
			return nil, err, false
		}
		defer release()
	}
	if _, err := call(method, struct {
		Session string `json:"session_id"`
		Token   string `json:"retirement_token,omitempty"`
	}{id, strings.TrimSpace(token)}); err != nil {
		var coded *rpc.Error
		if (errors.As(err, &coded) && coded.Code == "unsupported") || strings.HasPrefix(err.Error(), "unknown method") {
			return ArchiveUnsupported(err.Error()), nil, false
		}
		return nil, err, false
	}

	changed := method != "session.unarchive" && directory.MarkArchivedAtGen(h, id, expectGen, true)
	return inputwire.ArchiveResult{Native: NativeArchiveDone, Via: "runtime"}, nil, changed
}
