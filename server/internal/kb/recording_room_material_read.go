package kb

import (
	"cmp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

const roomMaterialMaxEarlier = 5

// MeetingRead returns recording rawID's meeting.json (empty without one) and
// its stored upload, including on a read-only knowledge base.
func (e *Engine) MeetingRead(rawID string) (recordingwire.Meeting, recordingwire.Recording, error) {
	id, ok := RecordingID(rawID)
	if !ok {
		return recordingwire.Meeting{}, recordingwire.Recording{}, ErrNotFound
	}
	if _, gone := e.Store.tombstones()[id]; gone {
		return recordingwire.Meeting{}, recordingwire.Recording{}, ErrRecordingDeleted
	}
	r, ok := e.Store.Recording(id)
	if !ok {
		return recordingwire.Meeting{}, recordingwire.Recording{}, ErrNotFound
	}
	var m recordingwire.Meeting
	if r.Conv != nil {
		m = r.Conv.Clone()
	}
	return m, *r, nil
}

// EarlierMaterial returns ranked earlier meeting minutes eligible for answering
// a question asked during recording rawID's meeting (Core read-only path).
func (e *Engine) EarlierMaterial(rawID, query string) ([]recordingwire.EarlierMeeting, error) {
	id, ok := RecordingID(rawID)
	if !ok {
		return nil, ErrNotFound
	}
	if _, gone := e.Store.tombstones()[id]; gone {
		return nil, ErrRecordingDeleted
	}
	r, ok := e.Store.Recording(id)
	if !ok {
		return nil, ErrNotFound
	}
	if !e.EarlierMeetingsInAnswers {
		return nil, nil
	}
	var attendees []string
	var hintTitle string
	if r.Calendar != nil {
		attendees = r.Calendar.Attendees
		hintTitle = r.Calendar.Title
	}
	terms := buildRoomMeetingTerms(query, r.Title, hintTitle, attendees)
	type ranked struct {
		m     recordingwire.EarlierMeeting
		score int
		r     *Recording
	}
	var all []ranked
	zone := e.Store.Zone()
	for _, o := range e.Store.Recordings() {
		if o.ID == r.ID || !o.IsMeeting() || !o.MarkedNotPrivate() {
			continue
		}
		mins, err := e.Store.ReadMinutes(string(o.ID))
		if err != nil {
			continue
		}
		mins.ApplyRecordingSpan(o, zone)
		em := recordingwire.EarlierMeeting{
			ID:       string(o.ID),
			Name:     cmp.Or(mins.Title, mins.When),
			When:     mins.When,
			Start:    mins.Start,
			End:      mins.End,
			Minutes:  reduceEarlierMinutes(mins),
			Projects: e.earlierMaterialProjects(o.Projects),
		}
		all = append(all, ranked{m: em, score: terms.score(&em), r: o})
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.score != b.score {
			return a.score > b.score
		}
		if !a.r.StartedAt.Equal(b.r.StartedAt) {
			return a.r.StartedAt.After(b.r.StartedAt)
		}
		return a.r.ID < b.r.ID
	})
	limit := min(len(all), roomMaterialMaxEarlier)
	out := make([]recordingwire.EarlierMeeting, 0, limit)
	for _, x := range all[:limit] {
		out = append(out, x.m)
	}
	return out, nil
}

func reduceEarlierMinutes(m *Minutes) recordingwire.Minutes {
	out := recordingwire.Minutes{Title: m.Title, When: m.When, Attendees: slices.Clone(m.Attendees)}
	for _, p := range m.Points {
		out.Points = append(out.Points, recordingwire.MinutesPoint{Text: p.Text, Who: p.Who})
	}
	for _, d := range m.Decisions {
		out.Decisions = append(out.Decisions, recordingwire.MinutesPoint{Text: d.Text})
	}
	for _, a := range m.Actions {
		out.Actions = append(out.Actions, recordingwire.MinutesAction{
			Who: a.Who, What: a.What, By: a.By, DueDate: a.DueDate, TodoID: a.TodoID,
		})
	}
	for _, o := range m.Open {
		out.Open = append(out.Open, recordingwire.MinutesItem{Text: o.Text})
	}
	return out
}

func (e *Engine) earlierMaterialProjects(slugs []string) []recordingwire.EarlierProject {
	var out []recordingwire.EarlierProject
	for _, slug := range slugs {
		p, ok := e.Store.Project(slug)
		if !ok || !slices.Contains([]string{"active", "paused", "done"}, p.Status) ||
			slices.ContainsFunc(out, func(x recordingwire.EarlierProject) bool { return x.Slug == p.Slug }) {
			continue
		}
		out = append(out, recordingwire.EarlierProject{Slug: p.Slug, Name: p.Name, Status: p.Status})
	}
	return out
}

type roomMeetingTerms struct {
	question   map[string]bool
	titles     []string
	titleTerms map[string]bool
	attendees  []string
}

func buildRoomMeetingTerms(question, ownTitle, hintTitle string, attendees []string) roomMeetingTerms {
	t := roomMeetingTerms{question: roomMeetingTermsOf(question)}
	for _, title := range []string{ownTitle, hintTitle} {
		if title = strings.ToLower(strings.TrimSpace(title)); title != "" && !slices.Contains(t.titles, title) {
			t.titles = append(t.titles, title)
		}
	}
	t.titleTerms = roomMeetingTermsOf(strings.Join(t.titles, " "))
	for _, a := range attendees {
		t.attendees = append(t.attendees, strings.ToLower(strings.TrimSpace(a)))
	}
	return t
}

func (t roomMeetingTerms) score(m *recordingwire.EarlierMeeting) int {
	var text strings.Builder
	add := func(s ...string) {
		for _, x := range s {
			text.WriteString(x)
			text.WriteByte('\n')
		}
	}
	mm := &m.Minutes
	add(mm.Title)
	add(mm.Attendees...)
	for _, p := range mm.Points {
		add(p.Text, p.Who)
	}
	for _, d := range mm.Decisions {
		add(d.Text)
	}
	for _, a := range mm.Actions {
		add(a.Who, a.What, a.By)
	}
	for _, o := range mm.Open {
		add(o.Text)
	}
	for _, p := range m.Projects {
		add(p.Name)
	}
	has := roomMeetingTermsOf(text.String())
	score := 0
	for w := range t.question {
		if has[w] {
			score += 3
		}
	}
	title := strings.ToLower(strings.TrimSpace(mm.Title))
	if title != "" && slices.Contains(t.titles, title) {
		score += 8
	}
	titleHas := roomMeetingTermsOf(mm.Title)
	for w := range t.titleTerms {
		if titleHas[w] {
			score += 2
		}
	}
	for _, a := range mm.Attendees {
		if slices.Contains(t.attendees, strings.ToLower(strings.TrimSpace(a))) {
			score += 2
		}
	}
	return score
}

func roomMeetingTermsOf(s string) map[string]bool {
	out := map[string]bool{}
	var word, run []rune
	flushWord := func() {
		if len(word) >= 2 && !roomStopTerms[string(word)] {
			out[string(word)] = true
		}
		word = word[:0]
	}
	flushRun := func() {
		if len(run) == 1 {
			out[string(run)] = true
		}
		for i := 0; i+1 < len(run); i++ {
			out[string(run[i:i+2])] = true
		}
		run = run[:0]
	}
	for _, c := range strings.ToLower(s) {
		switch {
		case unicode.In(c, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul):
			flushWord()
			run = append(run, c)
		case unicode.IsLetter(c) || unicode.IsDigit(c):
			flushRun()
			word = append(word, c)
		default:
			flushWord()
			flushRun()
		}
	}
	flushWord()
	flushRun()
	return out
}

var roomStopTerms = map[string]bool{
	"the": true, "and": true, "for": true, "what": true, "did": true, "does": true, "about": true, "was": true,
	"were": true, "who": true, "how": true, "when": true, "with": true, "that": true, "this": true, "our": true,
	"you": true, "are": true, "is": true, "of": true, "to": true, "in": true, "on": true, "we": true, "it": true,
	"do": true, "an": true, "at": true, "be": true, "by": true, "or": true, "as": true, "last": true, "time": true,
}
