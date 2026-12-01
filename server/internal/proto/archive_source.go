package proto

// ArchiveSourceKind classifies who or what last archived or restored an Agent session.
const (
	ArchiveSourceUser        = "user"         // manual archive / unarchive from a client or full-role API
	ArchiveSourceSpaceClose  = "space_close"  // Close Space (or its undo)
	ArchiveSourceAssistant   = "assistant"    // assistant MCP tool (agent_archive / agent_unarchive)
	ArchiveSourceIdleAPI     = "idle_api"     // guarded POST /api/v1/sessions/{mid}/{sid}/archive-idle
	ArchiveSourceAutoClosed  = "auto_closed"  // automatic archive of closed sessions (archive_closed_days)
	ArchiveSourceTaskRetired = "task_retired" // automatic retirement of a completed task's agent
	ArchiveSourceAutoActive  = "auto_active"  // automatic restore when new session activity is observed
)

// ArchiveSourceAction records the concrete operation within an ArchiveSource.Kind.
const (
	ArchiveActionArchive         = "archive"
	ArchiveActionArchiveClose    = "archive_close"
	ArchiveActionForceArchive    = "force_archive"
	ArchiveActionUnarchive       = "unarchive"
	ArchiveActionSpaceClose      = "space_close"
	ArchiveActionSpaceCloseUndo  = "space_close_undo"
	ArchiveActionIdleArchive     = "archive_idle"
	ArchiveActionIdleClose       = "archive_idle_close"
	ArchiveActionAutoClosed      = "auto_closed"
	ArchiveActionTaskRetired     = "task_retired"
	ArchiveActionActivityRestore = "activity_restore"
)

// ArchiveSource records who or what last changed an Agent session's archive state.
// Stored in SessionHierarchy so ordinary Session rows stay inside their allocation size class;
// encoded as the top-level "archive_source" wire key when present.
type ArchiveSource struct {
	Kind      string `json:"kind"`
	Action    string `json:"action,omitempty"`
	Client    string `json:"client,omitempty"`
	Device    string `json:"device,omitempty"`
	Tool      string `json:"tool,omitempty"`
	Extension string `json:"extension,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	TodoID    string `json:"todo_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// Empty reports whether s carries no archive provenance fields.
func (s *ArchiveSource) Empty() bool {
	return s == nil || *s == (ArchiveSource{})
}

// Clone returns a shallow copy of s, or nil when s is empty.
func (s *ArchiveSource) Clone() *ArchiveSource {
	if s.Empty() {
		return nil
	}
	cp := *s
	return &cp
}

// Equal reports whether a and b describe the same archive source.
func (a *ArchiveSource) Equal(b *ArchiveSource) bool {
	if a.Empty() && b.Empty() {
		return true
	}
	if a.Empty() || b.Empty() {
		return false
	}
	return *a == *b
}

// ArchiveSource returns who or what archived this session, or nil when unknown or absent.
// Shared with the row's other copies: not to be modified in place.
func (s *Session) ArchiveSource() *ArchiveSource {
	if s.Hierarchy == nil {
		return nil
	}
	return s.Hierarchy.ArchiveSource
}

// SetArchiveSource replaces the session's archive source without mutating shared copies of the row.
func (s *Session) SetArchiveSource(src *ArchiveSource) {
	if s.ArchiveSource().Equal(src) {
		return
	}
	h := s.hierarchy()
	h.ArchiveSource = src.Clone()
	s.setHierarchy(h)
}
