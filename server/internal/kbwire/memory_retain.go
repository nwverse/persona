package kbwire

import "time"

// Archive conversations belong to the unpartitioned knowledge base. Raw
// archive material has assistant-only visibility, even when a chat is linked
// to a project. Project links are derived metadata and do not grant access.
const (
	RetainArchiveSpace      = ""
	RetainArchiveVisibility = "assistant_only"
	RetainContentMost       = 1 << 20
	RetainLineDigestMost    = 4 << 20
)

// RetainMaterial is one verified source segment. Chat text exists only in the
// archive and in the live request, never in the event or checkpoint rows.
type RetainMaterial struct {
	Ref           DurableSourceRef `json:"ref"`
	Connector     string           `json:"connector,omitempty"`
	ArchiveSource string           `json:"archive_source"`
	Categories    []string         `json:"categories"`
	Content       string           `json:"-"`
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
