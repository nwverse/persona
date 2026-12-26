package kb

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// yearRepairedFile marks the one-time point year repair done for a store. Its name starts with a dot, so it is not
// read as a topic.
const yearRepairedFile = ".year-repaired"

// PointYearChange identifies both dates to put back without retaining a copy of the knowledge.
type PointYearChange struct {
	Topic, Point, Before, After string
	Source                      int
}

// RepairPointYears corrects points whose year was written early: a point whose confirmation date and chat source date
// agree, whose day has no chat archive file while the same calendar day one or two years later does (not after
// today), and whose chat was created after the claimed day with no imported history. A point confirmed again on
// another day is not backdated to match an older source. Preview never writes a journal.
//
// It is a one-time clean-up of a store: after it finishes without error, a marker in the topics' directory says so and
// later calls change nothing, so a genuinely old point that later comes to look like a wrong one is left alone.
func (e *Engine) RepairPointYears(now time.Time, preview bool) ([]PointYearChange, error) {
	s := e.Store
	if !preview && s.ReadOnly() {
		return nil, ErrReadOnly
	}
	marker := filepath.Join(s.Dir, KindTopic, yearRepairedFile)
	if !preview {
		if _, err := os.Lstat(marker); err == nil || !errors.Is(err, fs.ErrNotExist) {
			return nil, nil // repaired already, or the marker cannot be read now
		}
	}
	today := now.In(s.Zone()).Format(time.DateOnly)
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	s.topicMu.Lock()
	defer s.topicMu.Unlock()
	var changes []PointYearChange
	for _, t := range s.Topics() {
		f, err := s.topicFile(t.Slug)
		if err != nil {
			return changes, err
		}
		start := len(changes)
		for i := range f.Points {
			p := &f.Points[i]
			before := p.When
			for j, src := range p.Sources {
				if src.Kind != KindChat || src.Day != before || src.ID == "" || SafeID(src.ID) != src.ID {
					continue
				}
				after := s.correctedPointDay(src, today)
				if after == "" || (p.When != before && after != p.When) {
					continue
				}
				changes = append(changes, PointYearChange{t.Slug, p.ID, before, after, j})
				p.Sources[j].Day, p.When = after, after
			}
		}
		if preview || start == len(changes) {
			continue
		}
		// Write ahead, under the topic so forgetting it removes the journal too.
		path := s.path(KindTopic, t.Slug, ".year-repair.json")
		var history []PointYearChange
		if _, err := readJSON(path, &history); err != nil {
			return changes, err
		}
		if err := writeJSON(path, append(history, changes[start:]...)); err != nil {
			return changes, err
		}
		if err := s.writeTopic(t, f, now.UTC()); err != nil {
			return changes, err
		}
		e.index(KindTopic, t.Slug, t.Name, t.Tagging, t.Note, t.Updated)
	}
	if !preview {
		if err := writeJSON(marker, map[string]any{"done": now.UTC(), "corrected": len(changes)}); err != nil {
			return changes, err
		}
	}
	return changes, nil
}

func (s *Store) correctedPointDay(src TopicSource, today string) string {
	day, err := time.Parse(time.DateOnly, src.Day)
	if err != nil || day.Year() >= 9998 || src.Day[:4] >= today[:4] {
		return ""
	}
	file := func(d string) string { return s.path(KindChat, src.ID, "messages", d+".md") }
	if _, err := os.Stat(file(src.Day)); !os.IsNotExist(err) {
		return ""
	}
	for years := 1; years <= 2; years++ {
		d := day.AddDate(years, 0, 0).Format(time.DateOnly)
		if d > today || d[5:] != src.Day[5:] {
			break
		}
		info, err := os.Stat(file(d))
		if err == nil && info.Mode().IsRegular() {
			if !s.chatKnownAfter(src.ID, src.Day) {
				return ""
			}
			return d
		}
		if !os.IsNotExist(err) {
			break
		}
	}
	return ""
}

// chatKnownAfter reports positive evidence that the chat cannot have been written on day: the chat record exists,
// was created after that day, and has no imported history (history_mode empty). A chat imported from older history,
// or existing before the day, may hold a genuine old point whose own day file was removed by text retention, so it is
// left alone.
func (s *Store) chatKnownAfter(id, day string) bool {
	c, ok := s.Chat(id)
	if !ok || c == nil || c.Created.IsZero() || c.HistoryMode != "" {
		return false
	}
	created := c.Created.UTC().Format(time.DateOnly)
	return created > day
}
