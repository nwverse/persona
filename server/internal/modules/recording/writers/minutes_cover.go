package writers

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
)

// A long meeting's minutes are its parts' notes merged by one more call, and the merged answer is all the minutes
// keep. A model that runs out of room (the card's topics, its answer) can end normally with only the meeting's first
// part in it, and a part's own answer can stop well before the part's end (#28751). The checks here keep every stretch
// of the meeting that its notes say something about in the minutes.

const (
	// minutesCoverWindow is the stretch of a meeting (seconds from its start) the merged minutes must cite something
	// of whenever a part's answer does (coverParts).
	minutesCoverWindow = 5 * 60
	// A part's answer that cites nothing of its last minutesPartTailSeconds or more, holding at least
	// 1/minutesPartTailShare of the part's text, is asked again for those lines (partTail).
	minutesPartTailSeconds = 10 * 60
	minutesPartTailShare   = 4
	// minutesSameText: a decision, action or open question kept back from a part is left out when the merged answer has
	// one in the same section this close in wording (sameText).
	minutesSameText = 0.6
)

// partAnswer is a part of a long meeting's transcript with its answer.
type partAnswer struct {
	lines []minutesLine
	ans   minutesAnswer
}

// lineTimes is when each line, photo and shared artifact of lines is, by its number.
type lineTimes struct{ line, photo, artifact map[int]float64 }

func timesOf(lines []minutesLine) lineTimes {
	t := lineTimes{line: map[int]float64{}, photo: map[int]float64{}, artifact: map[int]float64{}}
	for _, l := range lines {
		switch {
		case l.Photo > 0:
			t.photo[l.Photo] = l.At
		case l.Artifact > 0:
			t.artifact[l.Artifact] = l.At
		default:
			t.line[l.N] = l.At
		}
	}
	return t
}

// at is when what an item cites is, as buildMinutes resolves it (a photo, else a line, else an artifact).
func (t lineTimes) at(line modelLine, photo modelPhoto, artifact modelArtifact) (float64, bool) {
	if sec, ok := t.photo[int(photo)]; ok && photo > 0 {
		return sec, true
	}
	if sec, ok := t.line[int(line)]; ok {
		return sec, true
	}
	if sec, ok := t.artifact[artifact.n]; ok && artifact.n > 0 {
		return sec, true
	}
	return 0, false
}

// cited is when each item of a cites something of t, debates included; latest is the last of them (-1 none).
func (t lineTimes) cited(a minutesAnswer) (times []float64, latest float64) {
	latest = -1
	add := func(sec float64, ok bool) {
		if ok {
			times = append(times, sec)
			latest = max(latest, sec)
		}
	}
	for _, tp := range a.Topics {
		for _, x := range tp.Points {
			add(t.at(x.Line, x.Photo, x.Artifact))
		}
		for _, x := range tp.Decisions {
			add(t.at(x.Line, x.Photo, x.Artifact))
		}
	}
	for _, x := range a.Points {
		add(t.at(x.Line, x.Photo, x.Artifact))
	}
	for _, x := range a.Decisions {
		add(t.at(x.Line, x.Photo, x.Artifact))
	}
	for _, x := range a.Actions {
		add(t.at(x.Line, x.Photo, x.Artifact))
	}
	for _, x := range a.Open {
		add(t.at(x.Line, x.Photo, x.Artifact))
	}
	for _, d := range a.Debates {
		for _, p := range d.Positions {
			add(t.at(p.Line, 0, modelArtifact{}))
		}
		if o := d.Outcome.val; o != nil {
			add(t.at(o.Line, 0, modelArtifact{}))
		}
	}
	return times, latest
}

// partTail is the lines of a part after the last one its answer a cites, when they last minutesPartTailSeconds or more
// and hold at least 1/minutesPartTailShare of the part's text; nil otherwise. A model that stopped there is asked
// again for them.
func partTail(lines []minutesLine, a minutesAnswer) []minutesLine {
	if len(lines) < 2 {
		return nil
	}
	_, latest := timesOf(lines).cited(a)
	if latest < 0 {
		return nil // nothing cited at all: the answer is what it is
	}
	i := slices.IndexFunc(lines, func(l minutesLine) bool { return l.At > latest })
	if i < 1 || lines[len(lines)-1].At-lines[i].At < minutesPartTailSeconds {
		return nil
	}
	all, tail := 0, 0
	for j, l := range lines {
		w := minutesLineWeight(l)
		all += w
		if j >= i {
			tail += w
		}
	}
	if tail*minutesPartTailShare < all {
		return nil
	}
	return lines[i:]
}

// coverGap is a stretch of the meeting the merged answer cited nothing of and coverParts kept the parts' items of.
type coverGap struct {
	from, to float64 // seconds from the start: the first and last item kept
	items    int
}

// coverParts adds to merged, the merging call's answer, the parts' own items in each minutesCoverWindow of the meeting
// the parts cite something in and merged cites nothing in, with the lines they cite added to read. A point or decision
// joins the merged topic titled as its part's topic, else a topic of its own while the summary card has room for one
// (minutesTopics, in the group of the merged topic closest in time when the merged topics are grouped), else the topic
// closest in time; one from a part answered in the old shape (no topics) joins the closest topic. A decision, action or
// open question the merged answer has in about the same words is left out (sameText). The items keep their part's
// words and marks.
func coverParts(merged minutesAnswer, read []minutesLine, parts []partAnswer) (minutesAnswer, []minutesLine, []coverGap) {
	var all []minutesLine
	for _, p := range parts {
		all = append(all, p.lines...)
	}
	times := timesOf(all)
	// What the merged answer cites counts only when it was in the notes (read): buildMinutes drops anything else.
	mergedAt, _ := timesOf(read).cited(merged)
	covered := map[int]bool{}
	for _, sec := range mergedAt {
		covered[coverSlot(sec)] = true
	}
	bare := func(sec float64, ok bool) bool { return ok && !covered[coverSlot(sec)] }

	// The merged answer's topics with when their items are, so a kept item can join the closest one.
	type topicAt struct {
		title, group string
		at           []float64
	}
	var topics []topicAt
	grouped := len(merged.Topics) > 0
	for _, tp := range merged.Topics {
		t := topicAt{title: cardLine(string(tp.Title), minutesTopicRunes), group: cardLine(string(tp.Group), minutesGroupRunes)}
		for _, x := range tp.Points {
			if sec, ok := times.at(x.Line, x.Photo, x.Artifact); ok {
				t.at = append(t.at, sec)
			}
		}
		for _, x := range tp.Decisions {
			if sec, ok := times.at(x.Line, x.Photo, x.Artifact); ok {
				t.at = append(t.at, sec)
			}
		}
		grouped = grouped && t.group != ""
		topics = append(topics, t)
	}
	room := minutesTopics
	seenTitles := map[string]bool{}
	for _, t := range topics {
		if t.title != "" && len(t.at) > 0 && !seenTitles[strings.ToLower(t.title)] {
			seenTitles[strings.ToLower(t.title)] = true
			room--
		}
	}
	closest := func(sec float64) int {
		best, gap := -1, math.Inf(1)
		for i, t := range topics {
			for _, a := range t.at {
				if d := math.Abs(a - sec); d < gap {
					best, gap = i, d
				}
			}
		}
		if best < 0 && len(topics) > 0 {
			best = len(topics) - 1
		}
		return best
	}
	// topicFor is the index in merged.Topics a point or decision at sec from a part's topic titled title joins (-1: none,
	// the answer has no topics).
	topicFor := func(title, icon string, sec float64) int {
		if title != "" {
			if i := slices.IndexFunc(topics, func(t topicAt) bool { return strings.EqualFold(t.title, title) }); i >= 0 {
				topics[i].at = append(topics[i].at, sec)
				return i
			}
			if room > 0 && len(merged.Topics) > 0 {
				room--
				group := ""
				if grouped {
					group = topics[closest(sec)].group
				}
				merged.Topics = append(merged.Topics, answerTopic{Title: modelText(title), Group: modelText(group), Icon: modelText(icon)})
				topics = append(topics, topicAt{title: title, group: group, at: []float64{sec}})
				return len(topics) - 1
			}
		}
		i := closest(sec)
		if i >= 0 {
			topics[i].at = append(topics[i].at, sec)
		}
		return i
	}
	var gaps []coverGap
	type citation struct {
		line     modelLine
		photo    modelPhoto
		artifact modelArtifact
	}
	var kept []citation
	keep := func(sec float64, line modelLine, photo modelPhoto, artifact modelArtifact) {
		kept = append(kept, citation{line, photo, artifact})
		slot := coverSlot(sec)
		for i := range gaps {
			if coverSlot(gaps[i].from)-1 <= slot && slot <= coverSlot(gaps[i].to)+1 {
				gaps[i].from, gaps[i].to = min(gaps[i].from, sec), max(gaps[i].to, sec)
				gaps[i].items++
				return
			}
		}
		gaps = append(gaps, coverGap{from: sec, to: sec, items: 1})
	}
	same := func(texts []string, text string) bool {
		return slices.ContainsFunc(texts, func(t string) bool { return sameText(t, text) >= minutesSameText })
	}
	var decisionTexts, actionTexts, openTexts []string
	for _, tp := range merged.Topics {
		for _, x := range tp.Decisions {
			decisionTexts = append(decisionTexts, x.Text)
		}
	}
	for _, x := range merged.Decisions {
		decisionTexts = append(decisionTexts, x.Text)
	}
	for _, x := range merged.Actions {
		actionTexts = append(actionTexts, x.What)
	}
	for _, x := range merged.Open {
		openTexts = append(openTexts, x.Text)
	}
	addPoint := func(x answerPoint, title, icon string) {
		sec, ok := times.at(x.Line, x.Photo, x.Artifact)
		if !bare(sec, ok) {
			return
		}
		if i := topicFor(title, icon, sec); i >= 0 {
			merged.Topics[i].Points = append(merged.Topics[i].Points, x)
		} else {
			merged.Points = append(merged.Points, x)
		}
		keep(sec, x.Line, x.Photo, x.Artifact)
	}
	addDecision := func(x answerItem, title, icon string) {
		sec, ok := times.at(x.Line, x.Photo, x.Artifact)
		if !bare(sec, ok) || same(decisionTexts, x.Text) {
			return
		}
		decisionTexts = append(decisionTexts, x.Text)
		if i := topicFor(title, icon, sec); i >= 0 {
			merged.Topics[i].Decisions = append(merged.Topics[i].Decisions, x)
		} else {
			merged.Decisions = append(merged.Decisions, x)
		}
		keep(sec, x.Line, x.Photo, x.Artifact)
	}
	for _, p := range parts {
		pt := timesOf(p.lines) // an item counts only when it cites its own part
		for _, tp := range p.ans.Topics {
			title, icon := cardLine(string(tp.Title), minutesTopicRunes), string(tp.Icon)
			for _, x := range tp.Points {
				if _, ok := pt.at(x.Line, x.Photo, x.Artifact); ok {
					addPoint(x, title, icon)
				}
			}
			for _, x := range tp.Decisions {
				if _, ok := pt.at(x.Line, x.Photo, x.Artifact); ok {
					addDecision(x, title, icon)
				}
			}
		}
		for _, x := range p.ans.Points {
			if _, ok := pt.at(x.Line, x.Photo, x.Artifact); ok {
				addPoint(x, "", "")
			}
		}
		for _, x := range p.ans.Decisions {
			if _, ok := pt.at(x.Line, x.Photo, x.Artifact); ok {
				addDecision(x, "", "")
			}
		}
		for _, x := range p.ans.Actions {
			sec, ok := pt.at(x.Line, x.Photo, x.Artifact)
			if bare(sec, ok) && !same(actionTexts, x.What) {
				actionTexts = append(actionTexts, x.What)
				merged.Actions = append(merged.Actions, x)
				keep(sec, x.Line, x.Photo, x.Artifact)
			}
		}
		for _, x := range p.ans.Open {
			sec, ok := pt.at(x.Line, x.Photo, x.Artifact)
			if bare(sec, ok) && !same(openTexts, x.Text) {
				openTexts = append(openTexts, x.Text)
				merged.Open = append(merged.Open, x)
				keep(sec, x.Line, x.Photo, x.Artifact)
			}
		}
	}
	if len(gaps) == 0 {
		return merged, read, nil
	}
	slices.SortFunc(gaps, func(a, b coverGap) int { return cmp.Compare(a.from, b.from) })
	// The lines, photos and artifacts the kept items cite become readable too (only theirs: a merged item citing a line
	// no note cites still goes).
	inRead := timesOf(read)
	cite := func(line modelLine, photo modelPhoto, artifact modelArtifact) {
		for _, l := range all {
			switch {
			case l.Photo > 0:
				if l.Photo == int(photo) {
					if _, ok := inRead.photo[l.Photo]; !ok {
						inRead.photo[l.Photo] = l.At
						read = append(read, l)
					}
				}
			case l.Artifact > 0:
				if l.Artifact == artifact.n {
					if _, ok := inRead.artifact[l.Artifact]; !ok {
						inRead.artifact[l.Artifact] = l.At
						read = append(read, l)
					}
				}
			case l.N == int(line):
				if _, ok := inRead.line[l.N]; !ok {
					inRead.line[l.N] = l.At
					read = append(read, l)
				}
			}
		}
	}
	for _, c := range kept {
		cite(c.line, c.photo, c.artifact)
	}
	slices.SortStableFunc(read, func(a, b minutesLine) int { return cmp.Compare(a.At, b.At) })
	return merged, read, gaps
}

// joinParts is the parts' answers as one, for when the merging call's answer can't be used: their topics (one titled
// as an earlier one joins it when the card is made), points, decisions, actions and open questions in the parts'
// order, the first title, and the lines they read. It has no headline or conclusions, which only a merge writes.
func joinParts(parts []partAnswer) (minutesAnswer, []minutesLine) {
	var a minutesAnswer
	var read []minutesLine
	for _, p := range parts {
		read = append(read, p.lines...)
		x := p.ans
		a.Title = cmp.Or(a.Title, x.Title)
		a.Where = cmp.Or(a.Where, x.Where)
		for _, n := range x.Attendees {
			if !slices.Contains(a.Attendees, n) {
				a.Attendees = append(a.Attendees, n)
			}
		}
		a.Topics = append(a.Topics, x.Topics...)
		a.Points = append(a.Points, x.Points...)
		a.Decisions = append(a.Decisions, x.Decisions...)
		a.Actions = append(a.Actions, x.Actions...)
		a.Open = append(a.Open, x.Open...)
		a.Debates = append(a.Debates, x.Debates...)
	}
	return a, read
}

func coverSlot(sec float64) int { return int(sec / minutesCoverWindow) }

// gapsText is gaps for the log: "HH:MM–HH:MM (n items)" each, in the user's zone.
func gapsText(gaps []coverGap, start time.Time, zone *time.Location) string {
	var out []string
	for _, g := range gaps {
		out = append(out, fmt.Sprintf("%s–%s (%d)", start.Add(time.Duration(g.from*float64(time.Second))).In(zone).Format("15:04"),
			start.Add(time.Duration(g.to*float64(time.Second))).In(zone).Format("15:04"), g.items))
	}
	return strings.Join(out, ", ")
}

// sameText is how alike a and b are in wording, from 0 to 1: the share of their pairs of adjacent letters they have in
// common (Dice), marks, spaces and punctuation left out, any case; 0 when they don't give the same figures (a deadline
// moved, another target), which never make the same item.
func sameText(a, b string) float64 {
	if !slices.Equal(figuresOf(a), figuresOf(b)) {
		return 0
	}
	pairs := func(s string) map[[2]rune]int {
		var rs []rune
		for _, r := range strings.ToLower(stripMarks(s)) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				rs = append(rs, r)
			}
		}
		m := map[[2]rune]int{}
		for i := 0; i+1 < len(rs); i++ {
			m[[2]rune{rs[i], rs[i+1]}]++
		}
		return m
	}
	pa, pb := pairs(a), pairs(b)
	na, nb, both := 0, 0, 0
	for k, n := range pa {
		na += n
		both += min(n, pb[k])
	}
	for _, n := range pb {
		nb += n
	}
	if na+nb == 0 {
		return 0
	}
	return 2 * float64(both) / float64(na+nb)
}

// figuresOf is the runs of digits in s, in order.
func figuresOf(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsDigit(r) })
}

// spreadN is n of s spread evenly over it, the first and the last included, in s's order; all of s when it has at most
// n. A cap that keeps only the first n leaves a meeting's latest items out first.
func spreadN[T any](s []T, n int) []T {
	if len(s) <= n {
		return s
	}
	if n <= 0 {
		return nil
	}
	if n == 1 {
		return s[:1]
	}
	out := make([]T, 0, n)
	for i := range n {
		out = append(out, s[i*(len(s)-1)/(n-1)])
	}
	return out
}
