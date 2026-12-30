package kbwire

import (
	"errors"
	"strings"
	"time"
)

// Archive conversations belong to the unpartitioned knowledge base. Raw
// archive material has assistant-only visibility, even when a chat is linked
// to a project. Project links are derived metadata and do not grant access.
const (
	RetainArchiveSpace      = ""
	RetainWorkerVisibility  = "shared"
	RetainArchiveVisibility = "private"
	RetainContentMost       = 1 << 20
	RetainLineDigestMost    = 4 << 20
)

var (
	ErrRetainClassificationChanged = errors.New("memory retain source classification changed before dispatch")
	ErrRetainRememberConflict      = errors.New("memory engine rejected the revised remembered document identity")
	ErrRetainClassifiedConflict    = errors.New("memory engine rejected the classified source identity")
)

// RetainMaterial is one verified source segment. Chat text exists only in the
// archive and in the live request, never in the event or checkpoint rows.
type RetainMaterial struct {
	Project           string           `json:"project,omitempty"`
	SharedWithWorkers bool             `json:"shared_with_workers,omitempty"`
	Ref               DurableSourceRef `json:"ref"`
	Connector         string           `json:"connector,omitempty"`
	ArchiveSource     string           `json:"archive_source"`
	Categories        []string         `json:"categories"`
	Context           string           `json:"context,omitempty"`
	Content           string           `json:"-"`
}

// RetainContext describes only the source itself. Never include linked
// projects or participants whose access rules may differ. Freeze this bounded
// metadata with the staged revision so retries keep the same fingerprint.
func RetainContext(kind, name string) string {
	name = strings.Join(strings.Fields(strings.ReplaceAll(name, "\x00", " ")), " ")
	if name == "" {
		return kind
	}
	r := []rune(name)
	return kind + ": " + string(r[:min(len(r), 256)])
}

// RetainPending identifies the exact attempted revision. The ordered line
// digests can reconstruct its bytes from still-retained lines after an append
// or late arrival. A summary can be re-read while its exact revision is
// current, so it needs neither line digests nor a metadata snapshot.
type RetainPending struct {
	RetainMaterial
	Bytes       int    `json:"bytes"`
	LineDigests []byte `json:"line_digests,omitempty"`
	Metadata    string `json:"metadata,omitempty"`
}

// RetainProgress describes the next event after the acknowledged position.
// NextRef counts settled segments. A pending request survives restarts and
// does not advance the event until all its segments are settled.
type RetainProgress struct {
	EventID  SourceEventID  `json:"event_id"`
	NextRef  int            `json:"next_ref"`
	Pending  *RetainPending `json:"pending,omitempty"`
	Attempts int            `json:"attempts,omitempty"`
	RetryAt  time.Time      `json:"retry_at,omitempty"`
}

type RetainCheckpoint struct {
	Position EventPosition
	Version  int64
	Progress *RetainProgress
}

// RetainPurgeChat identifies an archived chat selected by the connector ownership check.
type RetainPurgeChat struct {
	ChatID      ArchiveChatID `json:"chat_id"`
	SourceID    SourceID      `json:"source_id"`
	SourceEpoch SourceEpoch   `json:"source_epoch,omitempty"`
}

// RetainPurgeCandidate is a segment that a writer could have delivered.
type RetainPurgeCandidate struct {
	RetainPurgeChat
	StreamID EventStreamID
	Day      string
	Revision EventPosition
}

// RetainSubmitted represents acceptance, not completion. The checkpoint
// transfers responsibility to an independent receipt queue before advancing.
type RetainSubmitted struct {
	Reconcile bool   `json:"reconcile,omitempty"`
	Project   string `json:"project,omitempty"`
	Shared    bool   `json:"shared,omitempty"`
	Operation string `json:"operation"`
	Provider  string `json:"provider"`
}

func (*RetainSubmitted) Error() string { return "memory write submitted" }

// ConversationCursor advances only with a verified batch or a page that had
// no eligible records. History changes invalidate positional coordinates.
type ConversationCursor struct {
	After     int
	History   string
	SeenUser  bool
	OwnerTurn bool
}

// MemoryBinding is where a conversation's memory comes from, or why it has none.
type MemoryBinding struct {
	Machine string
	Since   time.Time
	Err     error
}

type ConversationLineID string

type ConversationLine struct {
	ID     ConversationLineID
	At     time.Time
	Text   string
	User   bool
	Card   bool
	Cursor ConversationCursor
}

type ConversationWindow struct {
	Lines   []ConversationLine
	End     ConversationCursor
	More    bool
	Working bool
	Last    time.Time
}

// RawSourceOptions is private to the experimental archive writer. Amounts
// are integer US cents. A zero allowance means estimate only.
type RawSourceOptions struct {
	Excluded  string `json:"raw_excluded_projects"`
	Enabled   bool   `json:"raw_sources_only"`
	Start     string `json:"raw_since"`
	Daily     int64  `json:"raw_daily_cents"`
	Rate      int64  `json:"raw_cents_per_mib"`
	Connector string `json:"raw_connector"`
}

// OriginalConversation is a short-lived owner-side authorization, not a
// grant to another computer, a worker or the memory provider.
type OriginalConversation struct {
	Binding                     string
	BoundAt                     time.Time
	Direction                   bool
	DirectionProject            string
	DirectionAt, DirectionSince time.Time
	Project                     string
	Machine                     string
	Since                       time.Time
	Updated                     time.Time
}
