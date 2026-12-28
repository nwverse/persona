package kb

import (
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// Private entities use the existing summary stream, including when their
// authoritative text lives in an item JSON file instead of summary.md.
func privateSummaryKind(prefix string) string {
	kind := prefix + "s"
	switch kind {
	case KindTopic, KindDoc, KindMeeting, KindEvent, KindRecording:
		return kind
	}
	return ""
}

// Only the owner retain path may publish direct edits. A replay must still
// match the fields the owner submitted, even after a later edit.
func (s *Store) publishPrivateEdit(kind, id string, u Update) error {
	if !s.recordEvents() {
		return nil
	}
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	var current struct {
		Name string
		Note string
	}
	ok, err := readRegularJSONStrict(s.entityPath(kind, id), &current)
	if err != nil || !ok || (u.Note != "" && current.Note != oneLine(u.Note)) || (kind == KindTopic && u.Name != "" && current.Name != oneLine(u.Name)) {
		return err
	}
	return s.publishPrivateSummaryLocked(kind, id)
}

func (s *Store) publishPrivateSummary(kind, id string) error {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	return s.publishPrivateSummaryLocked(kind, id)
}

func (s *Store) publishPrivateSummaryLocked(kind, id string) error {
	if !s.recordEvents() {
		return nil
	}
	prefix := strings.TrimSuffix(kind, "s")
	if privateSummaryKind(prefix) != kind {
		return nil
	}
	m, err := s.readSummaryLocked(prefix + ":" + SafeID(id))
	if err != nil || m.Ref.SourceID == "" {
		return err
	}
	return s.publishSummaryRef(m.Ref)
}

// Recheck linked project policy on publication, on reload and immediately
// before dispatch. A link never confers the project's sharing grant.
func (s *Store) privateSummaryProjects(projects []string) (bool, error) {
	for _, slug := range projects {
		p, ok, err := s.ProjectStrict(slug)
		if err != nil || !ok || p.Slug != slug || !p.Live() || p.LocalOnly || p.referenceOnly() || p.Status == "ignored" || len(p.SensitiveCategories) > 0 {
			return false, err
		}
	}
	return true, nil
}

func (s *Store) privateSummaryLocked(kind, id string, ref kbwire.DurableSourceRef) (kbwire.RetainMaterial, error) {
	var empty kbwire.RetainMaterial
	var projects []string
	var title, label, content string
	var stamp time.Time
	switch kind {
	case KindDoc, KindMeeting, KindEvent:
		it, ok, err := s.ItemStrict(kind, id)
		if err != nil || !ok || it.Kind != kind || SafeID(it.ID) != id || IsUserRemember(it) || len(it.SensitiveCategories) > 0 || DocSensitive(SensitivityOfItem(it)) {
			return empty, err
		}
		projects, title = it.Projects, it.Title
		label = map[string]string{KindDoc: "Document", KindMeeting: "Meeting", KindEvent: "Event"}[kind]
		var parts []string
		for _, part := range []string{it.Summary, it.Content, it.Note} {
			if strings.TrimSpace(part) != "" && !slices.Contains(parts, part) {
				parts = append(parts, part)
			}
		}
		content = strings.Join(parts, "\n\n")
		if content == "" {
			content = title
		}
		info, err := os.Stat(s.entityPath(kind, id))
		if err != nil {
			return empty, err
		}
		stamp = info.ModTime()
	case KindTopic:
		var t Topic
		ok, err := readRegularJSONStrict(s.entityPath(kind, id), &t)
		if err != nil || !ok || t.Slug != id || len(t.SensitiveCategories) > 0 {
			return empty, err
		}
		projects, title, label = t.Projects, t.Name, "Topic summary"
		// The metadata lists only the most frequent links. All points
		// contribute to the summary, including those beyond that limit.
		var points topicFile
		if _, err := readRegularJSONStrict(s.path(kind, id, topicPointsFile), &points); err != nil {
			return empty, err
		}
		for _, point := range points.Points {
			for _, src := range point.Sources {
				switch src.Kind {
				case KindProject:
					projects = addUnique(projects, src.ID)
				case KindChat:
					t.Chats = addUnique(t.Chats, src.ID)
				}
			}
		}
		for _, chatID := range t.Chats {
			chat, found, err := s.ChatStrict(chatID)
			if err != nil || !found || chat.ID != chatID || len(chat.SensitiveCategories) > 0 {
				return empty, err
			}
		}
		content, stamp, err = s.privateSummaryFiles(kind, id, []string{"summary.md"})
		if err != nil {
			return empty, err
		}
	case KindRecording:
		for _, journal := range []string{recordingJournal, kbdocCommitJournalFile} {
			if _, err := os.Lstat(s.path(kind, id, journal)); !os.IsNotExist(err) {
				return empty, err
			}
		}
		var r Recording
		ok, err := readRegularJSONStrict(s.entityPath(kind, id), &r)
		if err != nil || !ok || string(r.ID) != id || !r.Complete || r.Trimmed() || len(r.SensitiveCategories) > 0 {
			return empty, err
		}
		projects, title, label = r.Projects, r.Name, "Recording"
		files := []string{"summary.md", "transcript.md"}
		if r.MinutesRev != 0 && r.MinutesRev == r.Revision {
			files = append(files, "minutes.md")
		}
		content, stamp, err = s.privateSummaryFiles(kind, id, files)
		if err != nil {
			return empty, err
		}
	default:
		return empty, nil
	}
	if len(content) > kbwire.RetainContentMost || !utf8.ValidString(content) || strings.ContainsRune(content, 0) || strings.TrimSpace(content) == "" {
		return empty, nil
	}
	if allowed, err := s.privateSummaryProjects(projects); err != nil || !allowed {
		return empty, err
	}
	ref.ChatID = kbwire.ArchiveChatID("kb-summary-" + sourceDigest([]byte(ref.SourceID)))
	ref.ObservedAt = stamp.UTC()
	return summaryRevision(kbwire.RetainMaterial{ArchiveSource: kbwire.SourceSummary, Context: kbwire.RetainContext(label, title)}, ref, []byte(content)), nil
}

func (s *Store) privateSummaryFiles(kind, id string, files []string) (string, time.Time, error) {
	var parts []string
	var stamp time.Time
	for _, name := range files {
		path := s.path(kind, id, name)
		raw, ok, err := readRegularFileStrict(path)
		if err != nil {
			return "", stamp, err
		}
		if !ok || strings.TrimSpace(string(raw)) == "" {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			return "", stamp, err
		}
		if info.ModTime().After(stamp) {
			stamp = info.ModTime()
		}
		parts = append(parts, string(raw))
	}
	return strings.Join(parts, "\n\n"), stamp, nil
}
