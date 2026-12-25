package kb

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// SummarySourceEntity resolves a retain source ID back to its local entity. The provider limits source IDs to 128
// bytes, so the coordinate uses the singular kind and the canonical ID instead of the full summary path.
func SummarySourceEntity(source string) (kind, id string, ok bool) {
	prefix, id, ok := strings.Cut(source, ":")
	if !ok || id == "" || SafeID(id) != id {
		return "", "", false
	}
	switch prefix {
	case "project":
		return KindProject, id, true
	case "chat":
		return KindChat, id, true
	}
	return "", "", false
}

// publishSummary runs under applyMu after the user edit commits. A retry can publish a missing receipt, but an old
// op_id cannot publish a different summary that was written after it.
func (s *Store) publishSummary(kind, id, summary string) error {
	if !s.recordEvents() {
		return nil
	}
	var source string
	switch kind {
	case KindProject:
		source = "project:" + SafeID(id)
	case KindChat:
		source = "chat:" + SafeID(id)
	default:
		return nil
	}
	material, err := s.readSummarySource(source)
	if err != nil || material.Ref.SourceID == "" {
		return err
	}
	if !bytes.Equal([]byte(material.Content), replaySummaryBody(kind, summary)) {
		return nil
	}
	ref := material.Ref
	return s.publishSourceEvent(kbwire.DurableEvent{
		EventID: sourceEventID(ref), Kind: kbwire.SourceUpdated, ObservedAt: ref.ObservedAt,
		SourceRefs: []kbwire.DurableSourceRef{ref},
	})
}

// ReadSummaryRef verifies a receipt against the current file and classification. A newer or deleted summary is
// settled without replaying any older text, even if a writer had staged the older request before a restart.
func (s *Store) ReadSummaryRef(ref kbwire.DurableSourceRef) (kbwire.RetainMaterial, kbwire.SourceAvailability, error) {
	if _, _, ok := SummarySourceEntity(string(ref.SourceID)); ref.Kind != kbwire.SourceSummary || !ok {
		return kbwire.RetainMaterial{}, kbwire.SourceUnverified, nil
	}
	if known, err := s.hasSourceRef(ref); !known || err != nil {
		return kbwire.RetainMaterial{}, kbwire.SourceUnverified, err
	}
	material, err := s.readSummarySource(string(ref.SourceID))
	if err != nil || material.Ref.SourceID == "" {
		return kbwire.RetainMaterial{}, kbwire.SourceUnavailable, err
	}
	if !material.Ref.Equal(ref) {
		return kbwire.RetainMaterial{}, kbwire.SourceSuperseded, nil
	}
	return material, kbwire.SourceAvailable, nil
}

func (s *Store) readSummarySource(source string) (kbwire.RetainMaterial, error) {
	kind, id, ok := SummarySourceEntity(source)
	if !ok {
		return kbwire.RetainMaterial{}, nil
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	ref := kbwire.DurableSourceRef{Kind: kbwire.SourceSummary, SourceID: kbwire.SourceID(source), SourceEpoch: "summary"}
	material := kbwire.RetainMaterial{ArchiveSource: kbwire.SourceSummary}
	switch kind {
	case KindProject:
		p, ok, err := s.ProjectStrict(id)
		if err != nil || !ok || SafeID(p.Slug) != id || !p.Live() || p.Status == "ignored" || p.referenceOnly() {
			return kbwire.RetainMaterial{}, err
		}
		// Older consumers still mirror this receipt and treat it as an unavailable chat. The source ID cannot
		// match a chat archive identity, even if a chat has this ID.
		ref.ChatID = kbwire.ArchiveChatID("kb-summary-" + sourceDigest([]byte(source)))
		ref.SourceEpoch = kbwire.SourceEpoch(p.Created.UTC().Format(time.RFC3339Nano))
		material.Context = kbwire.RetainContext("Project summary", p.Name)
		material.Categories = p.SensitiveCategories
	case KindChat:
		chat, ok, err := s.ChatStrict(id)
		if err != nil || !ok || chat.ID != id {
			return kbwire.RetainMaterial{}, err
		}
		ref.ChatID = kbwire.ArchiveChatID(id)
		if chat.SourceEpoch != "" {
			ref.SourceEpoch = chat.SourceEpoch
		}
		material.Connector, material.ArchiveSource = chat.Connector, chat.Source
		material.Context = kbwire.RetainContext("Conversation summary", chat.Name)
		material.Categories = chat.SensitiveCategories
	}
	path := s.path(kind, id, "summary.md")
	raw, ok, err := readRegularFileStrict(path)
	if err != nil || !ok || len(raw) > kbwire.RetainContentMost || !utf8.Valid(raw) || strings.TrimSpace(string(raw)) == "" {
		return kbwire.RetainMaterial{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return kbwire.RetainMaterial{}, err
	}
	ref.ObservedAt = info.ModTime().UTC()
	ref.Digest = sourceDigest(raw)
	// An unchanged write keeps the file's revision. A later return to the same text is a new event.
	ref.SourceRevision = kbwire.SourceRevision(fmt.Sprintf("%d-%s", ref.ObservedAt.UnixNano(), ref.Digest))
	material.Ref, material.Content = ref, string(raw)
	return material, nil
}
