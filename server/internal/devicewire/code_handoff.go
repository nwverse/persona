package devicewire

import (
	"time"

	wire "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Code handoffs as the apps see them (docs/server/code-handoff.md). The manager decides every state and which steps
// are open; a client shows them and works none out.

// CodeHandoffPhase is where a handoff stands.
type CodeHandoffPhase string

const (
	CodeHandoffPreparing CodeHandoffPhase = "preparing" // on its way to the other computer
	CodeHandoffSent      CodeHandoffPhase = "sent"      // open there
	CodeHandoffReturning CodeHandoffPhase = "returning" // its changes are on their way back
	CodeHandoffClosing   CodeHandoffPhase = "closing"   // expired or revoked; that computer has not confirmed yet
	CodeHandoffClosed    CodeHandoffPhase = "closed"    // access ended, changes nobody took back are kept
	CodeHandoffDeleting  CodeHandoffPhase = "deleting"  // to be deleted; not confirmed yet
	CodeHandoffDeleted   CodeHandoffPhase = "deleted"   // both computers confirmed the deletion
	CodeHandoffFailed    CodeHandoffPhase = "failed"    // never opened, and what had arrived is deleted
)

// CodeHandoffReason is why a handoff ended before its changes came back.
type CodeHandoffReason string

const (
	CodeHandoffExpired CodeHandoffReason = "expired"
	CodeHandoffRevoked CodeHandoffReason = "revoked"
)

// CodeHandoffComputer is one end; Name is what the owner calls it.
type CodeHandoffComputer struct {
	ID     wireids.MachineID `json:"id"`
	Name   string            `json:"name"`
	Online bool              `json:"online"`
}

// CodeHandoffResult is what came back: the branch in the source repository, "" when nothing had changed.
type CodeHandoffResult struct {
	Branch    string    `json:"branch,omitempty"`
	Commit    string    `json:"commit,omitempty"`
	Changed   int       `json:"changed"`
	BaseMoved bool      `json:"base_moved,omitempty"`
	At        time.Time `json:"at"`
}

// CodeHandoffDeletion is what the other computer deleted.
type CodeHandoffDeletion struct {
	Files int       `json:"files"`
	Bytes int64     `json:"bytes"`
	At    time.Time `json:"at"`
}

// CodeHandoffView is one handoff.
type CodeHandoffView struct {
	ID         wire.CodeHandoffID  `json:"id"`
	Phase      CodeHandoffPhase    `json:"phase"`
	Reason     CodeHandoffReason   `json:"reason,omitempty"`
	TodoID     wireids.TodoID      `json:"todo_id"`
	Source     CodeHandoffComputer `json:"source"`
	Target     CodeHandoffComputer `json:"target"`
	Repository string              `json:"repository"`
	// Remote is the address of the repository's remote without a sign-in, "" when it has none.
	Remote   string   `json:"remote,omitempty"`
	Commit   string   `json:"commit"`
	Dirs     []string `json:"dirs"`
	Exclude  []string `json:"exclude,omitempty"`
	Access   string   `json:"access"` // read or edit
	Delegate bool     `json:"delegate,omitempty"`
	Files    int      `json:"files"`
	Bytes    int64    `json:"bytes"`
	Omitted  int      `json:"omitted,omitempty"`
	// Path is the copy's folder on the target while it is open.
	Path string `json:"path,omitempty"`
	// Unreturned is how many changed files a closed copy still holds; -1 when that computer could not tell.
	Unreturned int                  `json:"unreturned,omitempty"`
	Returned   *CodeHandoffResult   `json:"returned,omitempty"`
	Deleted    *CodeHandoffDeletion `json:"deleted,omitempty"`
	Error      string               `json:"error,omitempty"` // what the last step stopped on
	CreatedAt  time.Time            `json:"created_at"`
	ExpiresAt  time.Time            `json:"expires_at"`
	// The steps a full device may ask for now.
	CanReturn  bool `json:"can_return,omitempty"`
	CanRevoke  bool `json:"can_revoke,omitempty"`
	CanDiscard bool `json:"can_discard,omitempty"`
	// Remembered: the owner's yes to this handoff still covers another like it. CanRevoke is then set too, also after
	// the end: revoking withdraws the yes.
	Remembered bool `json:"remembered,omitempty"`
}

// CodeHandoffList answers GET /api/v1/code-handoffs, newest first. Enabled is the switch for new ones
// (manager.json agents.code_handoff); what exists is listed and finished either way.
type CodeHandoffList struct {
	Enabled  bool              `json:"enabled"`
	Handoffs []CodeHandoffView `json:"handoffs"`
}

// CodeHandoffReturnRequest is the optional body of …/return.
type CodeHandoffReturnRequest struct {
	DropIgnored bool `json:"drop_ignored,omitempty"`
}

// CodeHandoffCaller is who asked for a step: an Agent session or an assistant conversation, as the node vouched for
// it. The zero caller is the owner on a full device.
type CodeHandoffCaller struct {
	Machine   wireids.MachineID `json:"machine"`
	Session   wireids.SessionID `json:"session"`
	Cwd       string            `json:"cwd,omitempty"`
	Assistant bool              `json:"assistant,omitempty"`
}

// CodeHandoffSend asks for a new handoff. The manager has checked Caller, the computers and Access against what the
// caller may do before it passes this on.
type CodeHandoffSend struct {
	Caller     CodeHandoffCaller
	TodoID     wireids.TodoID
	Source     wireids.MachineID
	Target     wireids.MachineID
	Repository string
	Commit     string
	Dirs       []string
	Exclude    []string
	Access     string
	Delegate   bool
	Life       time.Duration
	MaxBytes   int64
	// Confirm shows the owner what would be sent and answers nil when they allowed it. It is called for the first
	// handoff of a repository to a computer, and again when one asks for more than was allowed before.
	Confirm func(CodeHandoffView) error
	// Allowed says whether the caller may still send, asked once more after the owner answered.
	Allowed func() error
}
