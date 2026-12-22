package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	RouteMemoryRecords       = "GET /api/v1/assistant/memory/records"
	RouteMemoryRecord        = "GET /api/v1/assistant/memory/records/{id}"
	RouteCorrectMemoryRecord = "POST /api/v1/assistant/memory/records/{id}/correct"
	RouteForgetMemoryRecord  = "DELETE /api/v1/assistant/memory/records/{id}"
)

func init() {
	Routes = append(Routes, RouteMemoryRecords, RouteMemoryRecord, RouteCorrectMemoryRecord, RouteForgetMemoryRecord)
}

type MemoryRecordKind string

const (
	MemoryRecordNote       MemoryRecordKind = "note"
	MemoryRecordFact       MemoryRecordKind = "fact"
	MemoryRecordPreference MemoryRecordKind = "preference"
	MemoryRecordFeedback   MemoryRecordKind = "feedback"
	MemoryRecordRule       MemoryRecordKind = "rule"
	MemoryRecordDecision   MemoryRecordKind = "decision"
	MemoryRecordExperience MemoryRecordKind = "experience"
	MemoryRecordLesson     MemoryRecordKind = "lesson"
	MemoryRecordUnknown    MemoryRecordKind = "unknown"
)

type MemoryRecordStatus string

const (
	MemoryRecordSaved         MemoryRecordStatus = "saved"
	MemoryRecordActive        MemoryRecordStatus = "active"
	MemoryRecordPublished     MemoryRecordStatus = "published"
	MemoryRecordSuperseded    MemoryRecordStatus = "superseded"
	MemoryRecordExpired       MemoryRecordStatus = "expired"
	MemoryRecordWrong         MemoryRecordStatus = "wrong"
	MemoryRecordStale         MemoryRecordStatus = "stale"
	MemoryRecordUnknownStatus MemoryRecordStatus = "unknown"
	// MemoryRecordCurrent is a list filter for saved, published and active
	// records. It is never the status of a returned record.
	MemoryRecordCurrent MemoryRecordStatus = "current"
)

type MemoryRecordSourceKind string

const (
	MemorySourceFile          MemoryRecordSourceKind = "memory_file"
	MemorySourceLedger        MemoryRecordSourceKind = "ledger"
	MemorySourceProjectMemory MemoryRecordSourceKind = "project_memory"
	MemorySourceProjectLesson MemoryRecordSourceKind = "project_lesson"
	MemorySourceAgentNote     MemoryRecordSourceKind = "agent_note"
	MemorySourceKnowledge     MemoryRecordSourceKind = "knowledge"
)

type MemoryRecordScopeKind string

const (
	MemoryScopeSpace   MemoryRecordScopeKind = "space"
	MemoryScopeProject MemoryRecordScopeKind = "project"
	MemoryScopeTopic   MemoryRecordScopeKind = "topic"
	MemoryScopeLimited MemoryRecordScopeKind = "limited"
)

// MemoryRecordRef names an owner-visible space or project. The main privacy
// space has an empty ID, as it does on the legacy memory API.
type MemoryRecordRefID string

type MemoryRecordRef struct {
	ID   MemoryRecordRefID `json:"id"`
	Name string            `json:"name"`
}

// MemoryRecordScope describes stored applicability within a single privacy
// space. Unspecified applicability in older notes is kept at that space.
type MemoryRecordScope struct {
	Space    string                     `json:"space"`
	Kind     MemoryRecordScopeKind      `json:"kind"`
	Projects []MemoryRecordRef          `json:"projects,omitempty"`
	Topic    *MemoryRecordRef           `json:"topic,omitempty"`
	Machines []string                   `json:"machines,omitempty"`
	Executor string                     `json:"executor,omitempty"`
	Personal bool                       `json:"personal,omitempty"`
	Always   bool                       `json:"always,omitempty"`
	Repos    []string                   `json:"repos,omitempty"`
	Dirs     []string                   `json:"dirs,omitempty"`
	Where    *proto.AssistantEntryWhere `json:"where,omitempty"`
	Who      *proto.AssistantEntryWho   `json:"who,omitempty"`
	When     *proto.AssistantEntryWhen  `json:"when,omitempty"`
}

// MemoryRecordSource is the record's existing storage and evidence. KBKind
// and KBID name a readable knowledge page when one exists. Conversation
// coordinates are included only after the manager checks their privacy space.
type MemoryRecordSource struct {
	Kind     MemoryRecordSourceKind `json:"kind"`
	Name     string                 `json:"name,omitempty"`
	Location string                 `json:"location,omitempty"`
	Quote    string                 `json:"quote,omitempty"`
	KBKind   string                 `json:"kb_kind,omitempty"`
	KBID     KBEntityID             `json:"kb_id,omitempty"`
	Machine  string                 `json:"machine,omitempty"`
	Session  string                 `json:"session,omitempty"`
	Message  string                 `json:"message,omitempty"`
	TodoIDs  []wireids.TodoID       `json:"todo_ids,omitempty"`
}

type MemoryRecordCorrection string
type MemoryRecordForget string

const (
	MemoryCorrectNone      MemoryRecordCorrection = "none"
	MemoryCorrectEdit      MemoryRecordCorrection = "edit"
	MemoryCorrectMarkWrong MemoryRecordCorrection = "mark_wrong"
	MemoryForgetNone       MemoryRecordForget     = "none"
	MemoryForgetFile       MemoryRecordForget     = "delete_file"
	MemoryForgetRetire     MemoryRecordForget     = "retire"
)

// MemoryRecordActions are capabilities of the current record and its source.
// Every write rechecks them and the revision on the manager.
type MemoryRecordActions struct {
	Correct       MemoryRecordCorrection `json:"correct"`
	Forget        MemoryRecordForget     `json:"forget"`
	MaxCharacters int                    `json:"max_characters,omitempty"`
}

type MemoryRecordID string

type MemoryRecord struct {
	ID          MemoryRecordID      `json:"id"`
	Kind        MemoryRecordKind    `json:"kind"`
	Status      MemoryRecordStatus  `json:"status"`
	Title       string              `json:"title"`
	Text        string              `json:"text"`
	Description string              `json:"description,omitempty"`
	Category    string              `json:"category,omitempty"`
	UpdatedAt   time.Time           `json:"updated_at,omitzero"`
	Scope       MemoryRecordScope   `json:"scope"`
	Source      MemoryRecordSource  `json:"source"`
	Actions     MemoryRecordActions `json:"actions"`
	Revision    string              `json:"revision,omitempty"`
	Truncated   bool                `json:"truncated,omitempty"`
}

type MemoryRecords struct {
	Records     []MemoryRecord           `json:"records"`
	Spaces      []MemoryRecordRef        `json:"spaces"`
	Projects    []MemoryRecordRef        `json:"projects"`
	Unavailable []MemoryRecordSourceKind `json:"unavailable,omitempty"`
	Next        string                   `json:"next,omitempty"`
}

type MemoryRecordChange struct {
	Revision string `json:"revision"`
	Text     string `json:"text,omitempty"`
}
