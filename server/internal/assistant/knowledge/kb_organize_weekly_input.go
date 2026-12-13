package knowledge

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// The weekly round's inputs (kb_organize_weekly.go): the four kinds of file the lane writes into the session's
// directory, made from the knowledge base as it is now, every topic's fingerprint taken with them. The session needs
// no tool to read the knowledge base, and the assistant gets no new tool.
//
//	catalog.json        every topic: slug, name, one line, aliases, parent and who holds it, points, topics under it
//	topics/<slug>.json  one for each topic of the round: its subtopics, the thresholds it hits, its points (the first
//	                    round all of them; later only the new ones, the root's and those under a subtopic that hits)
//	candidates.json     pairs of topics found without a model: names inside each other, most sources shared
//	proposals.json      the batches still waiting for the user, and those rejected or gone stale
//
// A topic's file is at most the round's topic bytes, the other three together at most its main bytes: what does not
// fit is cut, the cheapest first, and said in the files (left_out).

// The thresholds a topic of the round hits (the same soft limits the interface's hints name, kbwire.TopicHintCode).
const (
	organizeWeeklyDirect   = 30 // points directly under one subtopic, or the topic's root
	organizeWeeklyChildren = 12 // subtopics directly under one
	organizeWeeklyDeep     = 3  // levels of subtopics
	// The text of a point in a topic's file: the first round's, then shorter ones to fit.
	organizeWeeklyText = 90
	// organizeWeeklyPairs is how many candidate pairs, organizeWeeklyProposalsMost how many batches the files carry.
	organizeWeeklyPairs         = 60
	organizeWeeklyProposalsMost = 40
	organizeWeeklyShared        = 0.7 // the share of the smaller topic's sources that makes a pair
	organizeWeeklyHitsMost      = 40  // the thresholds one topic's file lists
)

// organizeWeeklyInput is a round's input: the files, and what the lane keeps of how they were made.
type organizeWeeklyInput struct {
	first  bool
	limits organizeWeeklyLimits
	topics []string          // the round's topics, in order
	prints map[string]string // every topic's fingerprint
	max    map[string]int    // every topic's highest point number
	files  []organizeWeeklyFile
	work   bool // there is something for the round to do
}

// organizeWeeklyFile is a file of the round's directory: its name there, its text.
type organizeWeeklyFile struct {
	name, text string
}

// organizeWeeklyHit is a threshold a topic hits: the hint's code, the subtopic (none: the topic itself), the count.
type organizeWeeklyHit struct {
	Code  string   `json:"code"`
	Path  []string `json:"path,omitempty"`
	Count int      `json:"count"`
}

// organizeWeeklyFirst: no round has had the user's confirmation of a grouping yet, nor did the user set a topic's
// parent (or keep one at the top level) by hand: the round's groups and parents wait for the user's one confirmation.
func organizeWeeklyFirst(topics []*kb.Topic, batches []kb.TopicBatch) bool {
	for _, t := range topics {
		if organizeHolder(t, "parent") == kb.UserWriter {
			return false
		}
	}
	for _, b := range batches {
		if b.State == kbwire.TopicBatchApplied && !b.Decided.IsZero() &&
			slices.ContainsFunc(b.Edits, func(ed kb.TopicBatchEdit) bool { return ed.Parent != nil || ed.NewGroup != nil }) {
			return false
		}
	}
	return true
}

// organizeHolder is who holds a topic's field: the user (locked with no provenance), an extension, or "" (free).
func organizeHolder(t *kb.Topic, field string) string {
	if !slices.Contains(t.LockedFields, field) {
		return ""
	}
	if p, ok := t.Provenance[field]; ok && p.By != "" {
		return p.By
	}
	return kb.UserWriter
}

// organizeGroupingWaits: a grouping of the pipeline's still waits for the user: a later round proposes none on top.
func organizeGroupingWaits(batches []kb.TopicBatch) bool {
	return slices.ContainsFunc(batches, func(b kb.TopicBatch) bool {
		return b.State == kbwire.TopicBatchPending && b.By == kb.PipelineWriter &&
			slices.ContainsFunc(b.Edits, func(ed kb.TopicBatchEdit) bool { return ed.Parent != nil || ed.NewGroup != nil })
	})
}

// organizeWeeklyHits are the thresholds a topic's points hit: points directly at a level, subtopics under one, small
// subtopics in a big topic, levels too deep (each subtopic once, at the first level past the limit).
func organizeWeeklyHits(pts []kb.TopicPoint) []organizeWeeklyHit {
	var out []organizeWeeklyHit
	nodes := organizeNodes(pts)
	root, top := 0, 0
	for _, p := range pts {
		if len(p.Path) == 0 {
			root++
		}
	}
	children := map[string]int{}
	for _, nd := range nodes {
		if len(nd.path) == 1 {
			top++
		} else {
			children[strings.Join(nd.path[:len(nd.path)-1], "\x00")]++
		}
	}
	if root > organizeWeeklyDirect {
		out = append(out, organizeWeeklyHit{Code: string(kbwire.TopicHintManyPoints), Count: root})
	}
	if top > organizeWeeklyChildren {
		out = append(out, organizeWeeklyHit{Code: string(kbwire.TopicHintManySubtopics), Count: top})
	}
	for _, nd := range nodes {
		switch kids := children[strings.Join(nd.path, "\x00")]; {
		case len(nd.direct) > organizeWeeklyDirect:
			out = append(out, organizeWeeklyHit{Code: string(kbwire.TopicHintManyPoints), Path: nd.path, Count: len(nd.direct)})
		case kids > organizeWeeklyChildren:
			out = append(out, organizeWeeklyHit{Code: string(kbwire.TopicHintManySubtopics), Path: nd.path, Count: kids})
		case len(pts) >= organizeFoldFrom && nd.total < 2:
			out = append(out, organizeWeeklyHit{Code: string(kbwire.TopicHintSmallSubtopic), Path: nd.path, Count: nd.total})
		case len(nd.path) == organizeWeeklyDeep+1:
			out = append(out, organizeWeeklyHit{Code: string(kbwire.TopicHintDeepSubtopic), Path: nd.path, Count: len(nd.path)})
		}
	}
	return out
}

// organizeWeeklyInputs makes a round's inputs from the knowledge base as it is: which round it is (the first, or a
// later one), its limits, its topics (those that hit a threshold, the first round all of them, later ones only those
// that changed since the last round; the most hits first, up to the limit), every topic's fingerprint, and the files.
func (c *Component) organizeWeeklyInputs(e *kb.Engine, set kbOrganizingDoc, w *organizeWeekly, id string) (organizeWeeklyInput, error) {
	topics := e.Store.Topics()
	batches, err := e.AllTopicBatches()
	if err != nil {
		return organizeWeeklyInput{}, err
	}
	in := organizeWeeklyInput{first: organizeWeeklyFirst(topics, batches), prints: map[string]string{}, max: map[string]int{}}
	in.limits = set.weeklyLimits(in.first)
	kids := map[string]int{}
	for _, t := range topics {
		if t.Parent != "" {
			kids[t.Parent]++
		}
	}
	type pick struct {
		t    *kb.Topic
		pts  []kb.TopicPoint
		hits []organizeWeeklyHit
	}
	var picks []pick
	points := map[string][]kb.TopicPoint{}
	fresh := 0 // topics made since the last round
	for _, t := range topics {
		det, err := e.Get(kb.KindTopic, t.Slug, 0)
		if err != nil {
			continue
		}
		points[t.Slug] = det.Points
		in.prints[t.Slug], in.max[t.Slug] = det.Fingerprint, organizeMax(det.Points)
		mark, seen := w.Marks[t.Slug]
		if !in.first && !seen {
			fresh++
		}
		changed := in.first || !seen || organizeMax(det.Points) > mark.Max || organizeSum(t, det.Points) != mark.Sum
		if hits := organizeWeeklyHits(det.Points); len(hits) > 0 && changed {
			picks = append(picks, pick{t, det.Points, hits})
		}
	}
	sort.SliceStable(picks, func(i, j int) bool {
		if a, b := len(picks[i].hits), len(picks[j].hits); a != b {
			return a > b
		}
		if a, b := len(picks[i].pts), len(picks[j].pts); a != b {
			return a > b
		}
		return picks[i].t.Slug < picks[j].t.Slug
	})
	picks = picks[:min(len(picks), in.limits.Topics)]
	inRound := map[string]bool{}
	for _, p := range picks {
		in.topics = append(in.topics, p.t.Slug)
		inRound[p.t.Slug] = true
	}
	in.work = in.first && len(topics) > 1 || len(in.topics) > 0 || fresh > 0
	main, err := organizeWeeklyMainFiles(id, in.first, topics, kids, inRound, batches, in.limits.MainBytes)
	if err != nil {
		return organizeWeeklyInput{}, err
	}
	in.files = main
	for _, p := range picks {
		text := organizeWeeklyTopicFile(p.t, p.pts, p.hits, w.Marks[p.t.Slug], !in.first, in.limits.TopicBytes)
		in.files = append(in.files, organizeWeeklyFile{name: "topics/" + p.t.Slug + ".json", text: text})
	}
	return in, nil
}

// organizeWeeklyCatalogTopic is a topic as catalog.json lists it.
type organizeWeeklyCatalogTopic struct {
	Slug     string   `json:"slug"`
	Name     string   `json:"name"`
	Note     string   `json:"note,omitempty"`
	Aliases  []string `json:"aliases,omitempty"`
	Parent   string   `json:"parent,omitempty"`
	ParentBy string   `json:"parent_by,omitempty"` // who holds the parent: "user", an extension; none: free
	Points   int      `json:"points"`
	Children int      `json:"children,omitempty"`
	Group    bool     `json:"group,omitempty"`
	Round    bool     `json:"round,omitempty"`
}

// organizeWeeklyPair is a pair of topics candidates.json lists.
type organizeWeeklyPair struct {
	A      string `json:"a"`
	B      string `json:"b"`
	Kind   string `json:"kind"` // name: one's name or alias holds the other's; sources: most sources shared
	Detail string `json:"detail,omitempty"`
}

// organizeWeeklyProposal is a batch as proposals.json lists it: the edits across topics only.
type organizeWeeklyProposal struct {
	ID    string                       `json:"id"`
	State string                       `json:"state"`
	By    string                       `json:"by"`
	At    time.Time                    `json:"at"`
	Why   string                       `json:"why,omitempty"`
	Edits []organizeWeeklyProposalEdit `json:"edits"`
}

type organizeWeeklyProposalEdit struct {
	Topic     string         `json:"topic"`
	Parent    *string        `json:"parent,omitempty"`
	NewGroup  *kb.TopicGroup `json:"new_group,omitempty"`
	MergeInto string         `json:"merge_into,omitempty"`
}

// organizeWeeklyMainFiles are catalog.json, candidates.json and proposals.json, together at most limit bytes: the
// pairs and the proposals are cut first, then the catalog's lines and aliases; an error when even that does not fit.
func organizeWeeklyMainFiles(id string, first bool, topics []*kb.Topic, kids map[string]int, inRound map[string]bool,
	batches []kb.TopicBatch, limit int) ([]organizeWeeklyFile, error) {
	pairs := organizeWeeklyCandidates(topics)
	props := organizeWeeklyProposals(batches)
	for _, cut := range []struct{ pairs, props, note, aliases int }{
		{organizeWeeklyPairs, organizeWeeklyProposalsMost, 80, 5}, {20, 10, 80, 5}, {20, 10, 40, 2}, {0, 10, 40, 2},
		{0, 0, 30, 1}, {0, 0, 0, 0},
	} {
		var cat []organizeWeeklyCatalogTopic
		for _, t := range topics {
			ct := organizeWeeklyCatalogTopic{Slug: t.Slug, Name: organizeLine(t.Name, organizeSampleRunes),
				Parent: t.Parent, ParentBy: organizeHolder(t, "parent"), Points: t.Points, Children: kids[t.Slug],
				Group: slices.Contains(t.LockedFields, "group") || t.Points == 0, Round: inRound[t.Slug]}
			if cut.note > 0 {
				ct.Note = organizeLine(t.Note, cut.note)
			}
			for _, a := range t.Aliases[:min(len(t.Aliases), cut.aliases)] {
				ct.Aliases = append(ct.Aliases, organizeLine(a, organizeSampleRunes))
			}
			cat = append(cat, ct)
		}
		files := []organizeWeeklyFile{
			{"catalog.json", organizeJSON(map[string]any{"run": id, "first": first, "topics": cat})},
			{"candidates.json", organizeJSON(map[string]any{"pairs": pairs[:min(len(pairs), cut.pairs)], "left_out": max(0, len(pairs)-cut.pairs)})},
			{"proposals.json", organizeJSON(map[string]any{"batches": props[:min(len(props), cut.props)], "left_out": max(0, len(props)-cut.props)})},
		}
		size := 0
		for _, f := range files {
			size += len(f.text)
		}
		if size <= limit {
			return files, nil
		}
	}
	return nil, fmt.Errorf("the catalog of %d topics is over %d bytes", len(topics), limit)
}

// organizeJSON is v as indented JSON, for a model to read.
func organizeJSON(v any) string {
	raw, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return "{}"
	}
	return string(raw) + "\n"
}

// organizeWeeklyCandidates are the pairs found without a model: one's name or an alias inside the other's (letters
// and digits only, case folded, two at least), then the pairs that share most of the smaller one's sources, most
// shared first.
func organizeWeeklyCandidates(topics []*kb.Topic) []organizeWeeklyPair {
	byName, bySources := []organizeWeeklyPair{}, []organizeWeeklyPair{}
	norm := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, s)
	}
	names := func(t *kb.Topic) []string {
		var out []string
		for _, n := range append([]string{t.Name, t.Slug}, t.Aliases...) {
			if n := norm(n); len([]rune(n)) >= 2 {
				out = append(out, n)
			}
		}
		return out
	}
	type shared struct {
		pair  organizeWeeklyPair
		share float64
	}
	var share []shared
	for i, a := range topics {
		for _, b := range topics[i+1:] {
			found := false
			for _, x := range names(a) {
				for _, y := range names(b) {
					found = found || strings.Contains(x, y) || strings.Contains(y, x)
				}
			}
			if found {
				byName = append(byName, organizeWeeklyPair{A: a.Slug, B: b.Slug, Kind: "name"})
				continue
			}
			sa, sb := organizeSources(a), organizeSources(b)
			small := min(len(sa), len(sb))
			if small < 2 {
				continue
			}
			n := 0
			for s := range sa {
				if sb[s] {
					n++
				}
			}
			if f := float64(n) / float64(small); f >= organizeWeeklyShared {
				share = append(share, shared{organizeWeeklyPair{A: a.Slug, B: b.Slug, Kind: "sources",
					Detail: fmt.Sprintf("%d of %d sources shared", n, small)}, f})
			}
		}
	}
	sort.SliceStable(share, func(i, j int) bool { return share[i].share > share[j].share })
	for _, s := range share {
		bySources = append(bySources, s.pair)
	}
	return append(byName, bySources...)
}

// organizeSources are the entries a topic's points came from, projects and chats.
func organizeSources(t *kb.Topic) map[string]bool {
	out := map[string]bool{}
	for _, p := range t.Projects {
		out["projects/"+p] = true
	}
	for _, ch := range t.Chats {
		out["chats/"+ch] = true
	}
	return out
}

// organizeWeeklyProposals are the batches the session must know of, newest first: waiting for the user, rejected
// (proposed again only on new evidence), gone stale. Only their edits across topics.
func organizeWeeklyProposals(batches []kb.TopicBatch) []organizeWeeklyProposal {
	out := []organizeWeeklyProposal{}
	for _, b := range batches {
		switch b.State {
		case kbwire.TopicBatchPending, kbwire.TopicBatchRejected, kbwire.TopicBatchStale:
		default:
			continue
		}
		p := organizeWeeklyProposal{ID: string(b.ID), State: string(b.State), By: b.By, At: b.At, Why: organizeLine(b.Why, 200)}
		for _, ed := range b.Edits {
			if ed.Parent != nil || ed.NewGroup != nil || ed.MergeInto != "" {
				p.Edits = append(p.Edits, organizeWeeklyProposalEdit{Topic: ed.Topic, Parent: ed.Parent, NewGroup: ed.NewGroup, MergeInto: ed.MergeInto})
			}
		}
		if len(p.Edits) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// organizeWeeklyNode is a subtopic as a topic's file lists it.
type organizeWeeklyNode struct {
	Path   []string `json:"path"`
	Points int      `json:"points"`
}

// organizeWeeklyItem is a point as a topic's file lists it; New: it came in since the last round.
type organizeWeeklyItem struct {
	ID   string   `json:"id"`
	Kind string   `json:"kind,omitempty"`
	Path []string `json:"path,omitempty"`
	Text string   `json:"text"`
	New  bool     `json:"new,omitempty"`
}

// organizeWeeklyTopicDoc is topics/<slug>.json.
type organizeWeeklyTopicDoc struct {
	Slug      string               `json:"slug"`
	Name      string               `json:"name"`
	Note      string               `json:"note,omitempty"`
	Points    int                  `json:"points"`
	Subtopics []organizeWeeklyNode `json:"subtopics"`
	Hits      []organizeWeeklyHit  `json:"hits,omitempty"`
	Items     []organizeWeeklyItem `json:"items"`
	LeftOut   int                  `json:"left_out,omitempty"` // points not listed, to keep the file within its size
}

// organizeWeeklyTopicFile is a round topic's file, at most limit bytes. The first round lists every point; a later one
// (later) only the points new since the round before (mark), those at the topic's root and those directly under a
// subtopic that hits a threshold. To fit: shorter texts; later, only the new points, then the subtopics two levels
// deep; then the last points are left out, counted.
func organizeWeeklyTopicFile(t *kb.Topic, pts []kb.TopicPoint, hits []organizeWeeklyHit, mark organizeMark, later bool, limit int) string {
	hot := map[string]bool{}
	for _, h := range hits {
		hot[strings.Join(h.Path, "\x00")] = true
	}
	var items []organizeWeeklyItem
	for _, p := range pts {
		isNew := later && organizeNumber(p.ID) > mark.Max
		if later && !isNew && len(p.Path) > 0 && !hot[strings.Join(p.Path, "\x00")] {
			continue
		}
		items = append(items, organizeWeeklyItem{ID: p.ID, Kind: p.Kind, Path: p.Path, Text: p.Text, New: isNew})
	}
	nodes := organizeNodes(pts)
	build := func(text, depth int, onlyNew bool, keep int) (string, int) {
		doc := organizeWeeklyTopicDoc{Slug: t.Slug, Name: organizeLine(t.Name, organizeSampleRunes), Note: organizeLine(t.Note, 2*organizeSampleRunes),
			Points: len(pts), Hits: hits[:min(len(hits), organizeWeeklyHitsMost)], Subtopics: []organizeWeeklyNode{}, Items: []organizeWeeklyItem{}}
		for _, nd := range nodes {
			if len(nd.path) <= depth {
				doc.Subtopics = append(doc.Subtopics, organizeWeeklyNode{Path: nd.path, Points: nd.total})
			}
		}
		listed := 0
		for _, it := range items {
			if onlyNew && !it.New || listed >= keep {
				continue
			}
			it.Text = organizeLine(it.Text, text)
			doc.Items = append(doc.Items, it)
			listed++
		}
		doc.LeftOut = len(pts) - listed
		raw, _ := json.Marshal(doc)
		return string(raw) + "\n", listed
	}
	type level struct {
		text, depth int
		onlyNew     bool
	}
	levels := []level{{organizeWeeklyText, 1 << 10, false}, {60, 1 << 10, false}, {40, 1 << 10, false}}
	if later {
		levels = append(levels, level{40, 1 << 10, true}, level{40, 2, true})
	}
	var out string
	for _, lv := range levels {
		if out, _ = build(lv.text, lv.depth, lv.onlyNew, len(items)); len(out) <= limit {
			return out
		}
	}
	last := levels[len(levels)-1]
	for keep := len(items); keep > 0; keep = keep * 9 / 10 { // the last points left out, a tenth at a time
		if out, _ = build(last.text, last.depth, last.onlyNew, keep); len(out) <= limit {
			return out
		}
	}
	out, _ = build(last.text, 0, last.onlyNew, 0) // the topic and its thresholds only
	return out
}
