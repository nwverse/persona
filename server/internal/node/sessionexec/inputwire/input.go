// Package inputwire defines the decoded input of a session send.
//
//persona:layer contract
package inputwire

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// SendOptions are the optional fields of session.send.
type SendOptions struct {
	OnceID         assistantwire.RelayOnceID `json:"once_id,omitempty"`
	Steer          bool                      `json:"steer,omitempty"`
	ClientMsgID    wireids.ClientMsgID       `json:"client_msg_id"`
	TaskID         assistantwire.TaskID      `json:"task_id"`
	WorkspaceID    recordwire.WorkspaceID    `json:"workspace_id"`
	WorkspaceLabel string                    `json:"workspace_label"`
	// ClearDraft is the draft the user saw in a refusal and chose to clear: cleared only if the box still shows it.
	ClearDraft string `json:"clear_draft"`
	// WaitForEffort says the sender can keep the message if the thinking effort is still pending.
	WaitForEffort bool `json:"wait_for_effort"`
	// DismissNotice: a notice that Enter only closes («Enter to continue», no options) is closed before the text is
	// typed. Any other dialog is refused as before.
	DismissNotice bool `json:"dismiss_notice"`
	// Launcher (and its model) resumes a session that is not running when nothing on this machine says which
	// launcher it ran with: the hub sends "New Agent"'s (hub/send.go). A recorded or inferred launcher wins.
	Launcher         string `json:"launcher"`
	Model            string `json:"model"`
	Effort           string `json:"effort"`
	ModelFingerprint string `json:"model_fingerprint"`
	// ApplySwitch: the user's own message from the chat of a session with a pending launcher switch, which carries the
	// switch out before it is typed (sessionexec/switchflow/launcher.go). Without it (any other sender) the message goes on the launcher
	// the agent runs on and the switch keeps waiting.
	ApplySwitch bool `json:"apply_switch"`
	// SwitchNow: the assistant's agent_switch (#5973), which picked the switch a moment before. It is carried out with
	// this message now or not at all: where apply_switch alone would type the message on the launcher the agent runs on
	// and keep the switch waiting (the agent busy, a draft or a dialog in the box), the message is refused with nothing
	// typed and the switch is dropped, so none waits for the user's next message (switchflow.Flow.Apply).
	SwitchNow bool `json:"switch_now"`
	// OwnerInput: the owner typed this message in their own app (the devices manager sets it from the hub's
	// human-input marker and drops any a caller sent). A Claude outside Persona's terminals takes it as the person's
	// input through its tmux pane, or through Persona's plugin when it has no pane; every other message keeps its inbox.
	OwnerInput bool `json:"owner_input"`
	// RelayFrom, RelayFromMachine, RelayFromRuntime and RelayFromSession: who wrote a non-owner message
	// (agent_send); hub drops them from app/extension sends. Used for the relay head (#25790, #16407) and held cards (#25941).
	RelayFrom        string `json:"relay_from"`
	RelayFromMachine string `json:"relay_from_machine"`
	RelayFromRuntime string `json:"relay_from_runtime"`
	RelayFromSession string `json:"relay_from_session"`
	// CompactIfFull: the assistant's agent_send (#11137): a Claude Code or Codex Agent whose context is nearly full when
	// the message would go in is compacted with its own /compact first (compact_before_send.go).
	CompactIfFull bool `json:"compact_if_full"`
	// Older managers set CompactIfFull on every nearly full wake. Only callers that saw
	// idle_compact_if_full can require checked idle compaction before Agy task input.
	RequireIdleCompact bool `json:"require_idle_compact,omitempty"`
	// readBox: a screen that cannot be read refuses (unreadBoxRefusal) instead of passing for an empty box. After a
	// command that may still sit in the box (agentexec/claude/ultracode), not knowing is not enough to type after it.
	ReadBox       bool   `json:"-"`
	LockedSession string `json:"-"` // only a send holding this session's input lock may recover a takeback, or probe a herdr box
	// boxByCaller: the caller reads Claude's box itself right after this check, to refuse in words of its own (an
	// effort or speed change: claudeBox). On a plain screen the box is then left to it, not probed here as well.
	BoxByCaller bool `json:"-"`
}

// Message is the message content already decoded by the node's request dispatcher.
type Message struct {
	Text        string
	Images      []proto.Image
	Source      *proto.MessageSource
	EchoSession string // a companion address routed to this pane
}
