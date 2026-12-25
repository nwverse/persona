// Package orcawire holds the typed JSON wire shapes the Orca terminal-host bridge and the node exchange across the
// seam: the runtime.sessions row and its capabilities, and the refusal data a host local attaches. The application
// package orcahost keeps the protocol behavior; these records are the contract both sides decode.
//
//persona:layer contract
package orcawire

import "time"

// SessionID is a Persona session id on the wire.
type SessionID string

// SpaceID is a worktree/space id on the wire.
type SpaceID string

// SessionCaps are a session row's capabilities object. Open chats carry only rewind (and, for another provider,
// permission_modes); a chat closed in Orca carries the explicit false flags the book row lists. The pointers are there so
// a nil field is absent while an explicit false is still written: a row whose Orca has no queue to change says so.
type SessionCaps struct {
	Model           *bool    `json:"model,omitempty"`
	Modes           *bool    `json:"modes,omitempty"`
	PermissionModes []string `json:"permission_modes,omitempty"`
	QueueEdit       *bool    `json:"queue_edit,omitempty"`
	QueueSendNow    *bool    `json:"queue_send_now,omitempty"`
	Rewind          bool     `json:"rewind"`
	RewindCode      bool     `json:"rewind_code,omitempty"` // a rewind can put the files back too
}

// SessionRow is one runtime.sessions row the bridge pushes. Its JSON tags and presence match the historical untyped
// map row exactly; the node decodes it into proto.Session plus its own extras.
type SessionRow struct {
	Agent               string       `json:"agent"`
	AgentLabel          string       `json:"agent_label,omitempty"`
	Asks                string       `json:"asks,omitempty"`
	AsksRead            bool         `json:"asks_read,omitempty"`
	BypassAvailable     bool         `json:"bypass_available,omitempty"`
	Capabilities        *SessionCaps `json:"capabilities,omitempty"`
	CodexThread         string       `json:"codex_thread,omitempty"`
	ContextTokens       int32        `json:"context_tokens,omitempty"`
	ContextWindow       int32        `json:"context_window,omitempty"`
	Cwd                 string       `json:"cwd"`
	Effort              string       `json:"effort,omitempty"`
	Efforts             []string     `json:"efforts,omitempty"`
	Launcher            string       `json:"launcher,omitempty"`
	LastText            string       `json:"last_text,omitempty"`
	Model               string       `json:"model,omitempty"`
	ParentSpaceID       SpaceID      `json:"parent_space_id,omitempty"`
	PermissionMode      string       `json:"permission_mode,omitempty"`
	Queued              []string     `json:"queued,omitempty"`
	QuietEnd            bool         `json:"quiet_end,omitempty"`
	Rev                 int64        `json:"rev"`
	RuntimeReadTurn     string       `json:"runtime_read_turn,omitempty"`
	RuntimeMarkedUnread bool         `json:"runtime_marked_unread,omitempty"`
	RuntimeReadAt       time.Time    `json:"runtime_read_at,omitzero"`
	SaidAt              time.Time    `json:"said_at,omitzero"`
	SessionID           SessionID    `json:"session_id"`
	SpaceID             SpaceID      `json:"space_id"`
	SpaceName           string       `json:"space_name"`
	StartedByPersona    bool         `json:"started_by_persona,omitempty"`
	Status              string       `json:"status"`
	Title               string       `json:"title"`
	Transcript          string       `json:"transcript,omitempty"`
	UpdatedAt           time.Time    `json:"updated_at"`
}

// RefusalData is the structured data attached to a host Local.Refusal. The node's refusal constructor stamps the
// delivery state; the bridge passes nil for the terminal/worktree refusals it owns.
type RefusalData struct {
	Delivered string `json:"delivered,omitempty"`
}

// BookEntry is one structured chat the Orca bridge listed, persisted in the node's private chat book and projected
// into a closed SessionRow once Orca no longer lists it.
type BookEntry struct {
	Orca     string `json:"orca"`
	Persona  string `json:"persona"`
	Agent    string `json:"agent"`
	Provider string `json:"provider,omitempty"`
	Cwd      string `json:"cwd,omitempty"`
	Space    string `json:"space,omitempty"`
	// SpaceName is what the chat's workspace is called; "" in an entry an earlier node wrote.
	SpaceName string `json:"space_name,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Parent    string `json:"parent,omitempty"`
	// Title is the chat's own title in Orca. What the chat is listed as follows from it and the next three
	// (orcahost.ChatTitle): Bot is the bot whose chat it is, Home whether it is that bot's open Home Chat, and Named the
	// name somebody last gave the chat, as far as Persona was told.
	Title string `json:"title,omitempty"`
	Bot   string `json:"bot,omitempty"`
	Home  bool   `json:"home,omitempty"`
	Named string `json:"named,omitempty"`
	// Updated is the chat's last change (epoch ms), Seen when the bridge last saw it open in Orca.
	Updated int64 `json:"updated,omitempty"`
	Seen    int64 `json:"seen"`
}

// BotQuestion is what the Orca bridge keeps of a bot's open question over a restart of the node, next to its chat book:
// how often it was put on the phone before (each time is another card, and the hub refuses the id of one that has
// ended), whether it is settled, why the bot did not get the last answer, and an answer not known to have arrived.
type BotQuestion struct {
	Key     string     `json:"key"` // the item and its question's event
	Bot     string     `json:"bot"`
	Attempt int        `json:"attempt,omitempty"`
	Done    bool       `json:"done,omitempty"`
	Failed  string     `json:"failed,omitempty"`
	Answer  *BotAnswer `json:"answer,omitempty"`
}

// BotAnswer is the owner's answer to a bot's question on its way to the bot.
type BotAnswer struct {
	// Card is the id of the card it answers, which the ids Orca knows it by are made from.
	Card string `json:"card"`
	// Lang is the item's language, for what the owner is told when it did not arrive.
	Lang string `json:"lang,omitempty"`
	// Chat is the Orca session Words go to as the owner's message, the same one each time; "" while no chat was chosen
	// (Orca may have taken it as the owner's comment).
	Chat  string `json:"chat,omitempty"`
	Words string `json:"words,omitempty"`
	// Tries is how often it was sent without Orca saying whether it took it.
	Tries int `json:"tries,omitempty"`
}

// EngineMissingData is the rpc.Error.Data of an engine_missing refusal: the engine id, the machine-facing reason and
// Orca's own detail.
type EngineMissingData struct {
	Engine    string `json:"engine"`
	Reason    string `json:"reason"`
	Detail    string `json:"detail,omitempty"`
	Delivered string `json:"delivered,omitempty"`
}

// TerminalChangedData is the rpc.Error.Data of an agent_busy refusal whose terminal changed or is in use.
type TerminalChangedData struct {
	Reason    string `json:"reason"`
	Delivered string `json:"delivered"`
}

// TaskSpaceCloseResult is the result of retiring a task's Orca terminals: whether at least one stopped terminal was
// closed. Its JSON is the historical {"closed": bool} map.
type TaskSpaceCloseResult struct {
	Closed bool `json:"closed"`
}
