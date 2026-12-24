package kb

// Transfers between two topics (whole-topic merges the user confirms, and points moved to another topic) span two
// topic directories. The private log keeps only what moved, not a copy of either topic: the moved points and
// candidates, and, for a merge, what recreates the removed source. Applying and undoing check each moved item by its
// content, so ordinary additions to either topic in between never stop them, and an item changed since stays where it
// is and is named. Forgetting a chat or a project takes its words out of the journal too (scrubTransfer).

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

const (
	transferMerge = "merge"
	transferMove  = "move"
)

// errTransferGone: the topic a transfer writes to is gone or made again, so it cannot be finished; the log settles
// the batch instead of keeping it applying.
var errTransferGone = errors.New("kb: transfer topic is gone")

// topicImage is a topic as a plan reads it: its metadata and its points file.
type topicImage struct {
	Meta Topic
	File topicFile
}

// transferPoint is one point that moved: its id at the destination (ID), the id it had at the source (From), where
// it sat at the source (Index), what was written at the destination (Point), and what it was at the source (Back).
type transferPoint struct {
	ID    string     `json:"id"`
	From  string     `json:"from"`
	Index int        `json:"index,omitempty"`
	Point TopicPoint `json:"point"`
	Back  TopicPoint `json:"back"`
}

// transferPending is one candidate that moved, and where it sat at the source.
type transferPending struct {
	Index int        `json:"index,omitempty"`
	Point TopicPoint `json:"point"`
}

// transferChild is a subtopic of the source a merge put under the destination.
type transferChild struct {
	Slug    string    `json:"slug"`
	Created time.Time `json:"created,omitzero"`
	Before  string    `json:"before"`
	After   string    `json:"after"`
}

// topicTransfer is what a batch moved. Everything kept here is what moved; the topics' unrelated content is never
// copied into the log.
type topicTransfer struct {
	Kind          string            `json:"kind"`
	Source        string            `json:"source"`
	Target        string            `json:"target"`
	SourceCreated time.Time         `json:"source_created,omitzero"`
	TargetCreated time.Time         `json:"target_created,omitzero"`
	Points        []transferPoint   `json:"points,omitempty"`
	Pending       []transferPending `json:"pending,omitempty"`
	// Merge only: the source's metadata, to recreate it on undo.
	SourceMeta *Topic `json:"source_meta,omitempty"`
	// Merge only: what the merge added to the destination's metadata, so an undo takes back only that.
	AddedAliases    []string        `json:"added_aliases,omitempty"`
	AddedPinned     string          `json:"added_pinned,omitempty"`
	AddedCategories []string        `json:"added_categories,omitempty"`
	ParentBefore    string          `json:"parent_before,omitempty"`
	ParentAfter     string          `json:"parent_after,omitempty"`
	Children        []transferChild `json:"children,omitempty"`
}

func (s *Store) transferImage(slug string) (topicImage, error) {
	t, ok := s.Topic(slug)
	if !ok || t.Slug != slug {
		return topicImage{}, ErrNotFound
	}
	f, err := s.topicFile(slug)
	if err != nil {
		return topicImage{}, err
	}
	if len(f.Points) != t.Points {
		return topicImage{}, ErrConflict
	}
	return topicImage{*t, f}, nil
}

func (i topicImage) fingerprint() string { return organizeFingerprint(&i.Meta, i.File.Points) }

func (i *topicImage) recount(now time.Time) {
	t := &i.Meta
	t.Points = len(i.File.Points)
	t.Projects, t.Chats = topicLinks(i.File.Points)
	t.Updated = now
	t.Waiting = len(i.File.Pending)
	t.Dirty = t.Waiting > 0
	if !t.Dirty {
		t.WaitingSince = time.Time{}
	} else if t.WaitingSince.IsZero() {
		t.WaitingSince = now
	}
}

func clonePoint(p TopicPoint) TopicPoint {
	out := p
	out.Path = slices.Clone(p.Path)
	out.Sources = slices.Clone(p.Sources)
	return out
}

// freshPointID is a point id nothing in used holds.
func freshPointID(next *int, used map[string]bool) string {
	if *next < 1 {
		*next = 1
	}
	for {
		id := fmt.Sprintf("p%d", *next)
		*next++
		if !used[id] {
			used[id] = true
			return id
		}
	}
}

// nextPointNumber is where a new id p<n> starts: past the file's Next and every id it holds.
func nextPointNumber(f topicFile) int {
	next := max(f.Next, 1)
	for _, pt := range f.Points {
		var n int
		if _, err := fmt.Sscanf(pt.ID, "p%d", &n); err == nil {
			next = max(next, n+1)
		}
	}
	return next
}

// writeImage writes a topic image straight: its points file, its summary and its metadata. Callers hold topicMu.
// A sensitive category decides who may read the topic, so when this write adds one it is written to the metadata
// first: a stop between the files then never leaves points a reader without the category could see.
func (s *Store) writeImage(slug string, t *Topic, f topicFile, now time.Time) error {
	if f.Points == nil {
		f.Points = []TopicPoint{}
	}
	if s.addsSensitiveCategories(slug, t) {
		if err := writeJSON(s.entityPath(KindTopic, slug), t); err != nil {
			return err
		}
	}
	if err := writeJSON(s.path(KindTopic, slug, topicPointsFile), f); err != nil {
		return err
	}
	if err := s.writeTopicSummary(t, f.Points); err != nil {
		return err
	}
	return writeJSON(s.entityPath(KindTopic, slug), t)
}

// addsSensitiveCategories reports whether the metadata on disk lacks a sensitive category t carries.
func (s *Store) addsSensitiveCategories(slug string, t *Topic) bool {
	want := normalizeSensitiveCategories(t.SensitiveCategories)
	if len(want) == 0 {
		return false
	}
	var cur Topic
	ok, err := readJSON(s.entityPath(KindTopic, slug), &cur)
	if !ok || err != nil {
		return true
	}
	have := normalizeSensitiveCategories(cur.SensitiveCategories)
	for _, c := range want {
		if !slices.Contains(have, c) {
			return true
		}
	}
	return false
}

// imageOutOfDate reports whether a topic's summary file or metadata no longer matches its points file: a previous
// write stopped between the three files. A recovery writing the topic again repairs it.
func (s *Store) imageOutOfDate(t *Topic, f topicFile) bool {
	projects, chats := topicLinks(f.Points)
	if t.Points != len(f.Points) || t.Waiting != len(f.Pending) || t.Dirty != (len(f.Pending) > 0) ||
		!slices.Equal(t.Projects, projects) || !slices.Equal(t.Chats, chats) {
		return true
	}
	old, err := os.ReadFile(s.path(KindTopic, t.Slug, "summary.md"))
	return err != nil || string(old) != topicSummary(t, f.Points)
}

func pointSourceGone(src TopicSource, chats, projects []string) bool {
	return src.Kind == KindChat && slices.Contains(chats, src.ID) || src.Kind == KindProject && slices.Contains(projects, src.ID)
}

func stripPointSources(p TopicPoint, chats, projects []string) (TopicPoint, bool) {
	kept := slices.DeleteFunc(slices.Clone(p.Sources), func(src TopicSource) bool { return pointSourceGone(src, chats, projects) })
	if len(kept) == len(p.Sources) {
		return p, false
	}
	p.Sources = kept
	return p, true
}

// scrubTransfer takes forgotten sources out of the journal: points and candidates keep only their other sources and
// go when none is left, so an undo can never bring forgotten words back. It reports whether it changed anything.
func scrubTransfer(p *topicTransfer, chats, projects []string) bool {
	if p == nil || len(chats)+len(projects) == 0 {
		return false
	}
	changed := false
	var points []transferPoint
	for _, it := range p.Points {
		var a, b bool
		it.Point, a = stripPointSources(it.Point, chats, projects)
		it.Back, b = stripPointSources(it.Back, chats, projects)
		if a || b {
			changed = true
		}
		if len(it.Point.Sources) > 0 && len(it.Back.Sources) > 0 {
			points = append(points, it)
		}
	}
	if len(points) != len(p.Points) {
		p.Points = points
	}
	var pending []transferPending
	for _, it := range p.Pending {
		pt, ch := stripPointSources(it.Point, chats, projects)
		if ch {
			changed = true
		}
		if len(pt.Sources) > 0 {
			it.Point = pt
			pending = append(pending, it)
		}
	}
	if len(pending) != len(p.Pending) {
		p.Pending = pending
	}
	if m := p.SourceMeta; m != nil {
		chatsN, projectsN := slices.Clone(m.Chats), slices.Clone(m.Projects)
		m.Chats = slices.DeleteFunc(m.Chats, func(v string) bool { return slices.Contains(chats, v) })
		m.Projects = slices.DeleteFunc(m.Projects, func(v string) bool { return slices.Contains(projects, v) })
		if len(chatsN) != len(m.Chats) || len(projectsN) != len(m.Projects) {
			changed = true
		}
	}
	return changed
}

// scrubUndoPlan takes forgotten sources out of an undo plan the same way: points and candidates keep only their other
// sources and go when none is left. It reports whether it changed anything.
func scrubUndoPlan(u *topicUndoPlan, chats, projects []string) bool {
	if u == nil || len(chats)+len(projects) == 0 {
		return false
	}
	changed := false
	var points []undoPoint
	for _, it := range u.Points {
		var a, b bool
		it.Point, a = stripPointSources(it.Point, chats, projects)
		it.Back, b = stripPointSources(it.Back, chats, projects)
		if a || b {
			changed = true
		}
		if len(it.Point.Sources) > 0 && len(it.Back.Sources) > 0 {
			points = append(points, it)
		}
	}
	if len(points) != len(u.Points) {
		u.Points = points
	}
	var pending []undoPending
	for _, it := range u.Pending {
		pt, ch := stripPointSources(it.Point, chats, projects)
		if ch {
			changed = true
		}
		if len(pt.Sources) > 0 {
			it.Point = pt
			pending = append(pending, it)
		}
	}
	if len(pending) != len(u.Pending) {
		u.Pending = pending
	}
	if m := u.SourceMeta; m != nil {
		chatsN, projectsN := slices.Clone(m.Chats), slices.Clone(m.Projects)
		m.Chats = slices.DeleteFunc(m.Chats, func(v string) bool { return slices.Contains(chats, v) })
		m.Projects = slices.DeleteFunc(m.Projects, func(v string) bool { return slices.Contains(projects, v) })
		if len(chatsN) != len(m.Chats) || len(projectsN) != len(m.Projects) {
			changed = true
		}
	}
	return changed
}

// scrubLogTransfers scrubs every transfer and undo plan in the log. Callers hold topicMu.
func (e *Engine) scrubLogTransfers(chats, projects []string) error {
	l, err := e.readOrganizeLog()
	if err != nil {
		return err
	}
	changed := false
	for i := range l.Batches {
		if scrubTransfer(l.Batches[i].Transfer, chats, projects) {
			changed = true
		}
		if scrubUndoPlan(l.Batches[i].UndoPlan, chats, projects) {
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if l.Batches == nil {
		l.Batches = []organizeBatch{}
	}
	return writeJSON(e.Store.organizePath(), l)
}

// settleOrganizing settles what a stop left applying in the organizing log before an ordinary write (the daily
// merge, forgetting) changes a topic: a transfer or undo a stop left unfinished is finished (or put back) here, while
// nothing else writes those topics. Nothing is read once the log is known settled, until a transfer starts again
// (organizeSettled). It returns the topics of a batch that could not be settled now, which the caller leaves alone.
// Callers hold applyMu and topicMu.
func (e *Engine) settleOrganizing(now time.Time) (map[string]TopicBatchID, error) {
	if e.Store.organizeSettled.Load() {
		return nil, nil
	}
	l, dirty, err := e.organizeTransfersRecovered(now)
	if err != nil {
		return nil, err
	}
	if dirty {
		if err := e.Store.writeOrganize(l, now); err != nil {
			return l.waiting, err
		}
	}
	if len(l.waiting) == 0 {
		e.Store.organizeSettled.Store(true)
	}
	return l.waiting, nil
}

// pointContentFingerprint is a point's content as a moved candidate is checked against: its kind and text (candidates
// have no id, and a path does not make one another candidate).
func pointContentFingerprint(p TopicPoint) string {
	return fingerprintOf(struct {
		Kind string `json:"k"`
		Text string `json:"t"`
	}{p.Kind, p.Text})
}

func sortedIndexed[T any](items []T, index func(T) int) []T {
	out := slices.Clone(items)
	slices.SortStableFunc(out, func(a, b T) int { return index(a) - index(b) })
	return out
}

// insertAt places p back at its original index in points, or at the end when that index is past the list now.
func insertAt(points []TopicPoint, p TopicPoint, idx int) []TopicPoint {
	if idx < 0 {
		idx = 0
	}
	if idx > len(points) {
		idx = len(points)
	}
	points = append(points, TopicPoint{})
	copy(points[idx+1:], points[idx:])
	points[idx] = p
	return points
}

// buildMergePlan plans merging src into dst: every point and candidate of the source moves, the source's name and
// aliases join the destination's aliases, its links and confirmed facts are added, its subtopics move under the
// destination, and the source is removed.
func buildMergePlan(src, dst topicImage, all []*Topic) *topicTransfer {
	p := &topicTransfer{Kind: transferMerge, Source: src.Meta.Slug, Target: dst.Meta.Slug,
		SourceCreated: src.Meta.Created.UTC(), TargetCreated: dst.Meta.Created.UTC()}
	used := map[string]bool{}
	next := nextPointNumber(dst.File)
	for _, pt := range dst.File.Points {
		used[pt.ID] = true
	}
	for i, pt := range src.File.Points {
		back := pt
		pt = clonePoint(pt)
		if used[pt.ID] || pt.ID == "" {
			pt.ID = freshPointID(&next, used)
		} else {
			used[pt.ID] = true
		}
		p.Points = append(p.Points, transferPoint{ID: pt.ID, From: back.ID, Index: i, Point: pt, Back: back})
	}
	for i, pt := range src.File.Pending {
		p.Pending = append(p.Pending, transferPending{Index: i, Point: pt})
	}
	meta := src.Meta
	p.SourceMeta = &meta
	dstAliases := map[string]bool{}
	for _, a := range dst.Meta.Aliases {
		dstAliases[a] = true
	}
	for _, a := range append([]string{src.Meta.Name}, src.Meta.Aliases...) {
		if a != "" && !dstAliases[a] {
			dstAliases[a] = true
			p.AddedAliases = append(p.AddedAliases, a)
		}
	}
	if src.Meta.Pinned != "" {
		if dst.Meta.Pinned == "" {
			p.AddedPinned = src.Meta.Pinned
		} else {
			p.AddedPinned = "\n" + src.Meta.Pinned
		}
	}
	had := map[string]bool{}
	for _, c := range dst.Meta.SensitiveCategories {
		had[c] = true
	}
	for _, c := range mergeSensitiveCategories(dst.Meta.SensitiveCategories, src.Meta.SensitiveCategories) {
		if !had[c] {
			had[c] = true
			p.AddedCategories = append(p.AddedCategories, c)
		}
	}
	parents := TopicParents(all)
	if closesCycle(src.Meta.Slug, dst.Meta.Slug, parents) { // the destination would sit under itself: keep the source's parent
		p.ParentBefore, p.ParentAfter = dst.Meta.Parent, src.Meta.Parent
	}
	for _, child := range all {
		if child.Parent == src.Meta.Slug && child.Slug != dst.Meta.Slug {
			p.Children = append(p.Children, transferChild{Slug: child.Slug, Created: child.Created.UTC(), Before: src.Meta.Slug, After: dst.Meta.Slug})
		}
	}
	return p
}

// buildMovePlan plans moving the named points of src to dst under path.
func buildMovePlan(src, dst topicImage, ids []TopicPointID, path []string) (*topicTransfer, []TopicPoint, bool) {
	want := map[string]bool{}
	for _, id := range ids {
		want[string(id)] = true
	}
	p := &topicTransfer{Kind: transferMove, Source: src.Meta.Slug, Target: dst.Meta.Slug,
		SourceCreated: src.Meta.Created.UTC(), TargetCreated: dst.Meta.Created.UTC()}
	// The destination carries the source's sensitive categories while it holds the moved points, as a merge does:
	// who may read the destination must cover what it now holds.
	had := map[string]bool{}
	for _, c := range dst.Meta.SensitiveCategories {
		had[c] = true
	}
	for _, c := range mergeSensitiveCategories(dst.Meta.SensitiveCategories, src.Meta.SensitiveCategories) {
		if !had[c] {
			had[c] = true
			p.AddedCategories = append(p.AddedCategories, c)
		}
	}
	used := map[string]bool{}
	next := nextPointNumber(dst.File)
	for _, pt := range dst.File.Points {
		used[pt.ID] = true
	}
	var moved []TopicPoint
	for i, pt := range src.File.Points {
		if !want[pt.ID] {
			continue
		}
		delete(want, pt.ID)
		back := pt
		pt = clonePoint(pt)
		pt.Path = slices.Clone(path)
		if used[pt.ID] || pt.ID == "" {
			pt.ID = freshPointID(&next, used)
		} else {
			used[pt.ID] = true
		}
		moved = append(moved, pt)
		p.Points = append(p.Points, transferPoint{ID: pt.ID, From: back.ID, Index: i, Point: pt, Back: back})
	}
	if len(want) > 0 || len(moved) == 0 {
		return nil, nil, false
	}
	return p, moved, true
}

// writeTargetAdds writes the destination of a transfer: the moved points and candidates not there yet, the merge's
// metadata additions, and its subtopics. It reports whether the destination changed. Callers hold topicMu.
func (e *Engine) writeTargetAdds(p *topicTransfer, now time.Time) (bool, error) {
	s := e.Store
	dst, ok := s.Topic(p.Target)
	if !ok || !dst.Created.UTC().Equal(p.TargetCreated) {
		return false, errTransferGone
	}
	df, err := s.topicFile(p.Target)
	if err != nil {
		return false, err
	}
	changed := false
	used := map[string]bool{}
	next := max(df.Next, 1)
	for _, pt := range df.Points {
		used[pt.ID] = true
		var n int
		if _, err := fmt.Sscanf(pt.ID, "p%d", &n); err == nil {
			next = max(next, n+1)
		}
	}
	next = max(next, nextPointNumber(df))
	// The destination's points file is written whole in one go: if any moved point is there unchanged, the transfer
	// wrote the destination already and every planned id in it is the moved point's own (edited since, or not).
	// When none is there, it was not written yet: a point holding a planned id is another one that took the id.
	written := slices.ContainsFunc(p.Points, func(it transferPoint) bool {
		j := slices.IndexFunc(df.Points, func(v TopicPoint) bool { return v.ID == it.ID })
		return j >= 0 && fingerprintOf(df.Points[j]) == fingerprintOf(it.Point)
	})
	for i := range p.Points {
		it := &p.Points[i]
		if j := slices.IndexFunc(df.Points, func(v TopicPoint) bool { return v.ID == it.ID }); j >= 0 {
			if written {
				continue // the moved point written already, edited since or not
			}
			// Another point took the id. Never take it for the moved point: keep the moved point under a free id. A
			// copy more is better than one lost.
			it.ID = freshPointID(&next, used)
			it.Point.ID = it.ID
			df.Points = append(df.Points, it.Point)
			changed = true
			continue
		}
		used[it.ID] = true
		df.Points = append(df.Points, it.Point)
		var n int
		if _, err := fmt.Sscanf(it.ID, "p%d", &n); err == nil {
			next = max(next, n+1)
		}
		changed = true
	}
	if changed {
		df.Next = max(df.Next, next)
	}
	// Candidates have no id: match by content, counting copies.
	counts := func(list []TopicPoint) map[string]int {
		out := map[string]int{}
		for _, v := range list {
			out[pointContentFingerprint(v)]++
		}
		return out
	}
	planC, dstC := map[string]int{}, counts(df.Pending)
	for _, it := range p.Pending {
		planC[pointContentFingerprint(it.Point)]++
	}
	missing := map[string]int{}
	for fp, n := range planC {
		if n > dstC[fp] {
			missing[fp] = n - dstC[fp]
		}
	}
	for _, it := range p.Pending {
		fp := pointContentFingerprint(it.Point)
		if missing[fp] > 0 {
			df.Pending = append(df.Pending, it.Point)
			missing[fp]--
			changed = true
		}
	}
	if p.Kind == transferMerge {
		// Metadata additions, each only when not there already.
		for _, a := range p.AddedAliases {
			if a != "" && !slices.Contains(dst.Aliases, a) {
				dst.Aliases = append(dst.Aliases, a)
				changed = true
			}
		}
		if p.AddedPinned != "" {
			if p.AddedPinned[0] == '\n' {
				if !strings.HasSuffix(dst.Pinned, p.AddedPinned) {
					dst.Pinned += p.AddedPinned
					changed = true
				}
			} else if dst.Pinned == "" {
				dst.Pinned = p.AddedPinned
				changed = true
			}
		}
	}
	// Sensitive categories are add-only for every transfer: the destination carries the source's categories while
	// it holds moved points, and an undo does not take them back (as the rest of the store treats them).
	for _, c := range p.AddedCategories {
		if !slices.Contains(dst.SensitiveCategories, c) {
			dst.SensitiveCategories = mergeSensitiveCategories(dst.SensitiveCategories, []string{c})
			changed = true
		}
	}
	if p.Kind == transferMerge {
		if p.ParentAfter != p.ParentBefore && dst.Parent == p.ParentBefore {
			dst.Parent = p.ParentAfter
			changed = true
		}
	}
	if changed || s.imageOutOfDate(dst, df) {
		img := topicImage{*dst, df}
		img.recount(now)
		dst = &img.Meta
		if err := s.writeImage(p.Target, dst, img.File, now); err != nil {
			return false, err
		}
		e.index(KindTopic, dst.Slug, dst.Name, dst.Tagging, dst.Note, dst.Updated)
		s.notify(KindTopic, dst.Slug, "metadata")
	}
	if p.Kind == transferMerge {
		ch, err := e.syncChildren(p)
		if err != nil {
			return changed, err
		}
		changed = changed || ch
	}
	return changed, nil
}

// syncChildren sets each recorded subtopic's parent to the destination when it still has the recorded parent and is
// the same topic (when the transfer left it there).
func (e *Engine) syncChildren(p *topicTransfer) (bool, error) {
	s := e.Store
	changed := false
	for _, c := range p.Children {
		t, ok := s.Topic(c.Slug)
		if !ok || !c.Created.IsZero() && !t.Created.UTC().Equal(c.Created) {
			continue
		}
		if t.Parent == c.After {
			continue
		}
		if t.Parent != c.Before {
			continue // changed since: leave it
		}
		if c.After != "" && closesCycle(t.Slug, c.After, TopicParents(s.Topics())) {
			continue
		}
		if err := s.editTopicParent(t.Slug, func(parent *string, tg *Tagging) { *parent = c.After }); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// takeFromSource removes from the source the points and candidates the plan moved (those still as they were), and for
// a merge removes the source topic once nothing is left. It returns what was taken this time. Callers hold topicMu.
func (e *Engine) takeFromSource(p *topicTransfer, now time.Time) (taken bool, err error) {
	s := e.Store
	if p.Kind != transferMerge {
		src, ok := s.Topic(p.Source)
		if !ok || !src.Created.UTC().Equal(p.SourceCreated) {
			return false, nil
		}
		sf, err := s.topicFile(p.Source)
		if err != nil {
			return false, err
		}
		byFrom := map[string]transferPoint{}
		for _, it := range p.Points {
			byFrom[it.From] = it
		}
		var kept []TopicPoint
		for _, pt := range sf.Points {
			it, ok := byFrom[pt.ID]
			if ok && fingerprintOf(pt) == fingerprintOf(it.Back) {
				taken = true
				continue
			}
			kept = append(kept, pt)
		}
		if !taken && !s.imageOutOfDate(src, sf) {
			return false, nil
		}
		sf.Points = kept
		img := topicImage{*src, sf}
		img.recount(now)
		if err := s.writeImage(p.Source, &img.Meta, img.File, now); err != nil {
			return false, err
		}
		e.index(KindTopic, src.Slug, src.Name, src.Tagging, src.Note, src.Updated)
		return true, nil
	}
	src, ok := s.Topic(p.Source)
	if !ok {
		return false, nil // removed already (or gone)
	}
	if !src.Created.UTC().Equal(p.SourceCreated) {
		return false, nil
	}
	sf, err := s.topicFile(p.Source)
	if err != nil {
		return false, err
	}
	left := sf
	byFrom := map[string]transferPoint{}
	for _, it := range p.Points {
		byFrom[it.From] = it
	}
	var keptPoints []TopicPoint
	for _, pt := range sf.Points {
		it, ok := byFrom[pt.ID]
		if ok && fingerprintOf(pt) == fingerprintOf(it.Back) {
			taken = true
			continue
		}
		keptPoints = append(keptPoints, pt)
	}
	left.Points = keptPoints
	planC := map[string]int{}
	for _, it := range p.Pending {
		planC[pointContentFingerprint(it.Point)]++
	}
	var keptPending []TopicPoint
	for _, pt := range sf.Pending {
		fp := pointContentFingerprint(pt)
		if planC[fp] > 0 {
			planC[fp]--
			taken = true
			continue
		}
		keptPending = append(keptPending, pt)
	}
	left.Pending = keptPending
	if len(left.Points) == 0 && len(left.Pending) == 0 {
		if !taken && len(sf.Points) == 0 && len(sf.Pending) == 0 {
			taken = true // an empty source is still taken away by the merge
		}
		if err := os.RemoveAll(s.path(KindTopic, p.Source)); err != nil {
			return taken, err
		}
		e.unindex(KindTopic, []string{p.Source})
		s.SearchIndexPurge()
		s.notify(KindTopic, p.Source, "metadata")
		return taken, nil
	}
	if !taken && !s.imageOutOfDate(src, left) {
		return false, nil
	}
	if err := s.writeImage(p.Source, src, left, now); err != nil {
		return false, err
	}
	return true, nil
}

// finishTransfer writes what is still missing of a transfer and marks the batch applied (or undone when it is a
// reverse). It is safe to run again after a stop: only what is not written yet is written, matched by content, so
// ordinary changes made in between never leave the batch applying. Callers hold applyMu and topicMu.
func (e *Engine) finishTransfer(b *organizeBatch, now time.Time) error {
	p := b.Transfer
	if p == nil {
		return nil
	}
	// First take source items that match what was planned; any point or candidate of a merge that arrived after
	// the plan is planned now and moves along.
	if err := e.extendMergePlan(p); err != nil {
		return err
	}
	if _, err := e.writeTargetAdds(p, now); err != nil {
		if errors.Is(err, errTransferGone) {
			// The destination was removed or made again while this write waited: finish nothing more, leave the
			// source as it is, and settle the batch so neither topic stays blocked.
			e.logf("organizing batch %s: %s while it was being written; it turns stale and is left as it is", b.ID, err)
			b.State, b.Decided, b.Inflight, b.Transfer = kbwire.TopicBatchStale, now, nil, nil
			return nil
		}
		return err
	}
	if _, err := e.takeFromSource(p, now); err != nil {
		return err
	}
	// A merge moves subtopics that appeared after the plan too.
	if p.Kind == transferMerge {
		if err := e.addNewChildren(p); err != nil {
			return err
		}
	}
	b.State, b.Decided, b.Inflight = kbwire.TopicBatchApplied, now, nil
	return nil
}

// extendMergePlan adds to the plan any point or candidate the source holds now that is not planned yet.
func (e *Engine) extendMergePlan(p *topicTransfer) error {
	if p.Kind != transferMerge {
		return nil
	}
	s := e.Store
	src, ok := s.Topic(p.Source)
	if !ok || !src.Created.UTC().Equal(p.SourceCreated) {
		return nil
	}
	sf, err := s.topicFile(p.Source)
	if err != nil {
		return err
	}
	from := map[string]bool{}
	for _, it := range p.Points {
		from[it.From] = true
	}
	if missing := len(sf.Points); missing > 0 {
		color := func(v TopicPoint) string { return fingerprintOf(v) }
		planned := map[string]int{}
		for _, it := range p.Points {
			planned[color(it.Back)]++
		}
		current := map[string]int{}
		for _, pt := range sf.Points {
			current[color(pt)]++
		}
		// Points already planned and still in the source are on their way; only content beyond that is new.
		extra := map[string]int{}
		for c, n := range current {
			if n > planned[c] {
				extra[c] = n - planned[c]
			}
		}
		if len(extra) > 0 {
			// The destination's ids make place for them when written (writeTargetAdds).
			for i, pt := range sf.Points {
				c := color(pt)
				if extra[c] > 0 && !from[pt.ID] {
					extra[c]--
					from[pt.ID] = true
					back := pt
					cp := clonePoint(pt)
					p.Points = append(p.Points, transferPoint{ID: cp.ID, From: back.ID, Index: i, Point: cp, Back: back})
				}
			}
		}
	}
	planC := map[string]int{}
	for _, it := range p.Pending {
		planC[pointContentFingerprint(it.Point)]++
	}
	currentC := map[string]int{}
	for _, pt := range sf.Pending {
		currentC[pointContentFingerprint(pt)]++
	}
	for i, pt := range sf.Pending {
		fp := pointContentFingerprint(pt)
		if planC[fp] > 0 {
			planC[fp]--
			continue
		}
		p.Pending = append(p.Pending, transferPending{Index: i, Point: pt})
	}
	return nil
}

// addNewChildren records subtopics of the source that the plan does not name yet.
func (e *Engine) addNewChildren(p *topicTransfer) error {
	s := e.Store
	seen := map[string]bool{}
	for _, c := range p.Children {
		seen[c.Slug] = true
	}
	for _, t := range s.Topics() {
		if t.Parent == p.Source && t.Slug != p.Target && !seen[t.Slug] {
			p.Children = append(p.Children, transferChild{Slug: t.Slug, Created: t.Created.UTC(), Before: p.Source, After: p.Target})
		}
	}
	return nil
}

// commitTransfer records the transfer plan as applying before touching any topic, writes it, and marks it applied.
func (e *Engine) commitTransfer(l *organizeLog, b *organizeBatch, p *topicTransfer, now time.Time) error {
	b.Transfer = p
	b.Inflight = &organizeInflight{Resume: b.State}
	b.State, b.Decided = kbwire.TopicBatchApplying, now
	e.Store.organizeSettled.Store(false) // a stop from here on leaves a write for the next ordinary one to settle
	id := b.ID
	if err := e.Store.writeOrganize(*l, now); err != nil {
		return err
	}
	b = l.find(id)
	if err := e.finishTransfer(b, now); err != nil {
		// Left applying on disk: the next call finishes what is missing (finishTransfer is idempotent).
		return errors.Join(err, e.Store.writeOrganize(*l, now))
	}
	return e.Store.writeOrganize(*l, now)
}

// undoPoint is one moved point an undo puts back: what the destination holds now (ID, Point) and what goes back to
// the source (Back, at Index).
type undoPoint struct {
	ID    string     `json:"id"`
	Point TopicPoint `json:"point"`
	Back  TopicPoint `json:"back"`
	Index int        `json:"index,omitempty"`
}

// undoPending is one moved candidate an undo puts back.
type undoPending struct {
	Point TopicPoint `json:"point"`
	Index int        `json:"index,omitempty"`
}

// topicUndoPlan is recorded before an undo writes any topic: the same order as the transfer, source first, then the
// destination, so a stop in between is finished by the next call. Everything in it was checked by content when the
// undo was planned; later edits are skipped when it runs.
type topicUndoPlan struct {
	Kind            string          `json:"kind"`
	Source          string          `json:"source"`
	Target          string          `json:"target"`
	SourceCreated   time.Time       `json:"source_created,omitzero"`
	TargetCreated   time.Time       `json:"target_created,omitzero"`
	Recreate        bool            `json:"recreate,omitempty"`
	SourceMeta      *Topic          `json:"source_meta,omitempty"`
	Points          []undoPoint     `json:"points,omitempty"`
	Pending         []undoPending   `json:"pending,omitempty"`
	AddedAliases    []string        `json:"added_aliases,omitempty"`
	AddedPinned     string          `json:"added_pinned,omitempty"`
	AddedCategories []string        `json:"added_categories,omitempty"`
	ParentBefore    string          `json:"parent_before,omitempty"`
	ParentAfter     string          `json:"parent_after,omitempty"`
	Children        []transferChild `json:"children,omitempty"`
}

// isTransferBatch: b is a transfer batch (a merge or a cross-topic move).
func (b *organizeBatch) isTransferBatch() bool { return b.merge() != nil || b.moveAcrossEdit() != nil }

// transferUndoneKind is the operation kind an undone transfer batch reports.
func (b *organizeBatch) transferUndoneKind() TopicOpKind { return b.transferOpKind() }

func (u *topicUndoPlan) opKind() TopicOpKind { return opKindOf(u.Kind) }

func opKindOf(kind string) TopicOpKind {
	if kind == transferMove {
		return kbwire.TopicOpMoveAcross
	}
	return kbwire.TopicOpMergeInto
}

// transferOpKind names a batch's transfer edit: move_across for a cross-topic move, merge_into for a merge.
func (b *organizeBatch) transferOpKind() TopicOpKind {
	if b.moveAcrossEdit() != nil {
		return kbwire.TopicOpMoveAcross
	}
	return kbwire.TopicOpMergeInto
}

// planUndo reads both topics and works out what an undo puts back, without writing anything: the moved items still
// as the transfer wrote them, the merge's metadata additions still present and its subtopics for which it is still
// the one that moved them. Items changed since, or gone, are named in ops. nil plan: nothing can be put back.
// Callers hold applyMu and topicMu.
func (e *Engine) planUndo(p *topicTransfer, now time.Time) (*topicUndoPlan, []TopicOpResult, error) {
	s := e.Store
	kind := opKindOf(p.Kind)
	var ops []TopicOpResult
	recreate := p.Kind == transferMerge
	if recreate {
		if pathExists(s.path(KindTopic, p.Source)) {
			ops = append(ops, transferSkipped(kind, p.Source, "topic exists again; source cannot be restored"))
			return nil, ops, nil
		}
	} else {
		src, ok := s.Topic(p.Source)
		if !ok || !src.Created.UTC().Equal(p.SourceCreated) {
			ops = append(ops, transferSkipped(kind, p.Source, "topic gone or made again"))
			return nil, ops, nil
		}
		if _, err := s.topicFile(p.Source); err != nil { // read now: a broken source stops the undo before any write
			return nil, nil, err
		}
	}
	dst, ok := s.Topic(p.Target)
	if !ok || !dst.Created.UTC().Equal(p.TargetCreated) {
		ops = append(ops, transferSkipped(kind, p.Target, "topic gone or made again"))
		return nil, ops, nil
	}
	df, err := s.topicFile(p.Target)
	if err != nil {
		return nil, nil, err
	}
	u := &topicUndoPlan{Kind: p.Kind, Source: p.Source, Target: p.Target,
		SourceCreated: p.SourceCreated, TargetCreated: p.TargetCreated, Recreate: recreate,
		SourceMeta: p.SourceMeta, AddedAliases: p.AddedAliases, AddedPinned: p.AddedPinned,
		AddedCategories: p.AddedCategories, ParentBefore: p.ParentBefore, ParentAfter: p.ParentAfter,
		Children: p.Children}
	for _, it := range p.Points {
		j := slices.IndexFunc(df.Points, func(v TopicPoint) bool { return v.ID == it.ID })
		switch {
		case j < 0:
			ops = append(ops, transferSkipped(kind, p.Target, "point changed or gone: "+it.ID))
		case fingerprintOf(df.Points[j]) != fingerprintOf(it.Point):
			ops = append(ops, transferSkipped(kind, p.Target, "point changed: "+it.ID))
		default:
			u.Points = append(u.Points, undoPoint{ID: it.ID, Point: it.Point, Back: it.Back, Index: it.Index})
		}
	}
	for _, it := range p.Pending {
		fp := pointContentFingerprint(it.Point)
		j := slices.IndexFunc(df.Pending, func(v TopicPoint) bool { return pointContentFingerprint(v) == fp })
		if j < 0 {
			ops = append(ops, transferSkipped(kind, p.Target, "candidate changed or gone"))
			continue
		}
		u.Pending = append(u.Pending, undoPending{Point: it.Point, Index: it.Index})
	}
	if len(u.Points)+len(u.Pending) == 0 {
		ops = append(ops, transferSkipped(kind, p.Target, "nothing could be put back"))
		return nil, ops, nil
	}
	return u, ops, nil
}

// runUndoPlan runs a recorded undo plan: it reads both sides first, then writes the source, reverts subtopics, and
// only then takes the items out of the destination. It is idempotent: what an earlier try wrote already is skipped.
// Callers hold applyMu and topicMu.
func (e *Engine) runUndoPlan(u *topicUndoPlan, now time.Time) (restored int, ops []TopicOpResult, err error) {
	s := e.Store
	kind := u.opKind()
	// Read both sides before writing either.
	var srcMeta *Topic
	var srcFile topicFile
	srcExists := false
	if t, ok := s.Topic(u.Source); ok && t.Created.UTC().Equal(u.SourceCreated) {
		srcExists = true
		f, err := s.topicFile(u.Source)
		if err != nil {
			return 0, nil, err
		}
		srcMeta, srcFile = t, f
	} else if !(u.Recreate && (!pathExists(s.path(KindTopic, u.Source)) || !pathExists(s.entityPath(KindTopic, u.Source)))) {
		// A topic made again is another, and an undo leaves it; a directory an earlier try started to write and
		// stopped before its metadata (the recreation in progress) is written whole again.
		ops = append(ops, transferSkipped(kind, u.Source, "topic gone or made again"))
		for _, it := range u.Points {
			ops = append(ops, transferSkipped(kind, u.Target, "point stays: source cannot be restored: "+it.ID))
		}
		return 0, ops, nil
	}
	dst, ok := s.Topic(u.Target)
	if !ok || !dst.Created.UTC().Equal(u.TargetCreated) {
		ops = append(ops, transferSkipped(kind, u.Target, "topic gone or made again"))
		return 0, ops, nil
	}
	df, err := s.topicFile(u.Target)
	if err != nil {
		return 0, nil, err
	}
	// The source first.
	srcChanged := false
	if !srcExists {
		meta := Topic{}
		if u.SourceMeta != nil {
			meta = *u.SourceMeta
		}
		meta.Slug = u.Source
		meta.Created = u.SourceCreated
		if meta.Created.IsZero() {
			meta.Created = now
		}
		srcMeta = &meta
		srcFile = topicFile{Next: 1}
		srcChanged = true
	}
	for _, it := range sortedIndexed(u.Points, func(v undoPoint) int { return v.Index }) {
		if j := slices.IndexFunc(srcFile.Points, func(v TopicPoint) bool { return v.ID == it.Back.ID }); j >= 0 &&
			fingerprintOf(srcFile.Points[j]) == fingerprintOf(it.Back) {
			continue // already back (an earlier attempt wrote it)
		}
		srcFile.Points = insertAt(srcFile.Points, it.Back, it.Index)
		var n int
		if _, e2 := fmt.Sscanf(it.Back.ID, "p%d", &n); e2 == nil {
			srcFile.Next = max(srcFile.Next, n+1)
		}
		srcChanged = true
	}
	backC := map[string]int{}
	for _, v := range srcFile.Pending {
		backC[pointContentFingerprint(v)]++
	}
	for _, it := range sortedIndexed(u.Pending, func(v undoPending) int { return v.Index }) {
		fp := pointContentFingerprint(it.Point)
		if backC[fp] > 0 {
			backC[fp]--
			continue
		}
		idx := min(it.Index, len(srcFile.Pending))
		srcFile.Pending = append(srcFile.Pending, TopicPoint{})
		copy(srcFile.Pending[idx+1:], srcFile.Pending[idx:])
		srcFile.Pending[idx] = it.Point
		srcChanged = true
	}
	if srcChanged || srcExists && s.imageOutOfDate(srcMeta, srcFile) {
		img := topicImage{Meta: *srcMeta, File: srcFile}
		img.recount(now)
		if err := s.writeImage(u.Source, &img.Meta, img.File, now); err != nil {
			return 0, ops, err
		}
		e.index(KindTopic, img.Meta.Slug, img.Meta.Name, img.Meta.Tagging, img.Meta.Note, img.Meta.Updated)
		s.notify(KindTopic, u.Source, "metadata")
	}
	// Subtopics the merge moved go back to the source, when the merge's parent is still the one there.
	for i := len(u.Children) - 1; i >= 0; i-- {
		c := u.Children[i]
		t, ok := s.Topic(c.Slug)
		if !ok || !c.Created.IsZero() && !t.Created.UTC().Equal(c.Created) {
			ops = append(ops, transferSkipped(kind, c.Slug, "child gone or made again"))
			continue
		}
		if t.Parent != c.After {
			ops = append(ops, transferSkipped(kind, c.Slug, "child changed"))
			continue
		}
		if c.Before != "" && (c.Before == t.Slug || closesCycle(t.Slug, c.Before, TopicParents(s.Topics()))) {
			ops = append(ops, transferSkipped(kind, c.Slug, "child parent would close a cycle"))
			continue
		}
		if err := s.editTopicParent(c.Slug, func(parent *string, tg *Tagging) { *parent = c.Before }); err != nil {
			return restored, ops, err
		}
		restored++
	}
	// Then the destination loses what goes back, and a merge loses whatever additions are still there.
	targetChanged := false
	for _, it := range u.Points {
		j := slices.IndexFunc(df.Points, func(v TopicPoint) bool { return v.ID == it.ID })
		if j < 0 || fingerprintOf(df.Points[j]) != fingerprintOf(it.Point) {
			ops = append(ops, transferSkipped(kind, u.Target, "point changed: "+it.ID))
			continue
		}
		df.Points = slices.Delete(df.Points, j, j+1)
		targetChanged = true
		restored++
	}
	for _, it := range u.Pending {
		fp := pointContentFingerprint(it.Point)
		j := slices.IndexFunc(df.Pending, func(v TopicPoint) bool { return pointContentFingerprint(v) == fp })
		if j < 0 {
			ops = append(ops, transferSkipped(kind, u.Target, "candidate changed or gone"))
			continue
		}
		df.Pending = slices.Delete(df.Pending, j, j+1)
		targetChanged = true
		restored++
	}
	if u.Kind == transferMerge {
		ch := revertMergeMeta(u, dst, &ops)
		targetChanged = targetChanged || ch
	}
	if targetChanged || s.imageOutOfDate(dst, df) {
		img := topicImage{Meta: *dst, File: df}
		img.recount(now)
		if err := s.writeImage(u.Target, &img.Meta, img.File, now); err != nil {
			return restored, ops, err
		}
		e.index(KindTopic, img.Meta.Slug, img.Meta.Name, img.Meta.Tagging, img.Meta.Note, img.Meta.Updated)
		s.notify(KindTopic, u.Target, "metadata")
	}
	return restored, ops, nil
}

// revertMergeMeta takes back the merge's metadata additions from the destination, only the values the merge added and
// only when they are still there; later edits stay. Sensitive categories are not taken back: like the rest of the
// store, they are add-only across merges and an undo leaves them (dedupe.go), because points left in the destination
// and categories found there since still need them. It reports whether anything changed.
func revertMergeMeta(u *topicUndoPlan, dst *Topic, ops *[]TopicOpResult) bool {
	changed := false
	for _, a := range u.AddedAliases {
		if j := slices.Index(dst.Aliases, a); j >= 0 {
			dst.Aliases = slices.Delete(dst.Aliases, j, j+1)
			changed = true
		}
	}
	if u.AddedPinned != "" && strings.HasSuffix(dst.Pinned, u.AddedPinned) {
		if u.AddedPinned[0] == '\n' {
			dst.Pinned = dst.Pinned[:len(dst.Pinned)-len(u.AddedPinned)]
		} else if dst.Pinned == u.AddedPinned {
			dst.Pinned = ""
		}
		changed = true
	}
	if u.ParentAfter != u.ParentBefore && dst.Parent == u.ParentAfter {
		dst.Parent = u.ParentBefore
		changed = true
	}
	return changed
}

// finishUndo runs the recorded undo plan and marks the batch undone. Callers hold applyMu and topicMu.
func (e *Engine) finishUndo(b *organizeBatch, now time.Time) ([]TopicOpResult, error) {
	var ops []TopicOpResult
	if b.UndoPlan == nil {
		return ops, nil
	}
	_, ops, err := e.runUndoPlan(b.UndoPlan, now)
	if err != nil {
		return ops, err
	}
	b.State, b.Decided, b.Inflight = kbwire.TopicBatchUndone, now, nil
	b.Transfer, b.UndoPlan = nil, nil
	return ops, nil
}

// undoTransfer is the user's undo of an applied transfer: it plans first (reading both topics), records the plan as
// applying, then runs it - source first, destination after. Unchanged items go back, changed or new ones stay and are
// named. When nothing at all can be put back the batch stays applied, to try again.
func (e *Engine) undoTransfer(l *organizeLog, b *organizeBatch, now time.Time) (TopicOrganizeResult, error) {
	p := b.Transfer
	res := TopicOrganizeResult{Batch: b.ID, Ops: []TopicOpResult{}}
	if p == nil {
		return res, ErrConflict
	}
	kind := opKindOf(p.Kind)
	u, ops, err := e.planUndo(p, now)
	res.Ops = append(res.Ops, ops...)
	if err != nil {
		return res, err
	}
	if u == nil {
		return res, e.Store.writeOrganize(*l, now)
	}
	id := b.ID
	b.UndoPlan = u
	b.Inflight = &organizeInflight{Resume: kbwire.TopicBatchApplied}
	b.State, b.Decided = kbwire.TopicBatchApplying, now
	e.Store.organizeSettled.Store(false) // a stop from here on leaves a write for the next ordinary one to settle
	if err := e.Store.writeOrganize(*l, now); err != nil {
		return res, err
	}
	live := l.find(id)
	ran, err := e.finishUndo(live, now)
	res.Ops = append(res.Ops, ran...)
	if err != nil {
		return res, errors.Join(err, e.Store.writeOrganize(*l, now))
	}
	res.Ops = append(res.Ops, TopicOpResult{Topic: b.Edits[0].Topic, Op: kind, Outcome: kbwire.TopicOpUndone})
	return res, e.Store.writeOrganize(*l, now)
}

func transferSkipped(kind TopicOpKind, slug, why string) TopicOpResult {
	return TopicOpResult{Topic: slug, Op: kind, Outcome: kbwire.TopicOpSkipped, Reason: kbwire.TopicOpChanged, Detail: why}
}

// confirmMerge applies a pending merge proposal as the user confirmed it. New points or candidates in either topic
// while it waited move along; what must still hold is that both are the same topics with the same parent and holder,
// and that together they stay within maxTopicPoints.
func (e *Engine) confirmMerge(l *organizeLog, b *organizeBatch, now time.Time) (TopicOrganizeResult, error) {
	m := b.merge()
	s := e.Store
	r := TopicOrganizeResult{Batch: b.ID, Ops: []TopicOpResult{{Topic: m.Topic, Op: kbwire.TopicOpMergeInto, Outcome: TopicOpApplied}}}
	if err := l.waits(m.Topic, m.MergeInto); err != nil {
		return r, err
	}
	src, a := s.transferImage(m.Topic)
	dst, z := s.transferImage(m.MergeInto)
	if a != nil && !errors.Is(a, ErrNotFound) {
		return r, a
	}
	if z != nil && !errors.Is(z, ErrNotFound) {
		return r, z
	}
	stale := func() (TopicOrganizeResult, error) {
		b.State, b.Decided = kbwire.TopicBatchStale, now
		r.Stale = true
		r.Ops[0].Outcome, r.Ops[0].Reason = TopicOpDropped, kbwire.TopicOpStale
		return r, s.writeOrganize(*l, now)
	}
	if a != nil || z != nil || len(b.Edits) != 1 || m.Topic == m.MergeInto ||
		treeFingerprint(&src.Meta) != b.SourceTree || treeFingerprint(&dst.Meta) != b.TargetTree ||
		len(src.File.Points)+len(dst.File.Points) > maxTopicPoints {
		return stale()
	}
	all := s.Topics()
	p := buildMergePlan(src, dst, all)
	b.Applier = UserWriter
	return r, e.commitTransfer(l, b, p, now)
}

// selectedPointsFP fingerprints the named points as they are in points, and says whether all are there.
func selectedPointsFP(points []TopicPoint, ids []TopicPointID) (string, bool) {
	want := map[string]bool{}
	for _, id := range ids {
		want[string(id)] = true
	}
	var got []TopicPoint
	for _, pt := range points {
		if want[pt.ID] {
			got = append(got, pt)
			delete(want, pt.ID)
		}
	}
	if len(want) > 0 || len(got) == 0 {
		return "", false
	}
	return fingerprintOf(got), true
}

// sourceFingerprint is the source topic's fingerprint now, or "" when it is gone.
func (e *Engine) sourceFingerprint(slug string) string {
	if t, ok := e.Store.Topic(slug); ok {
		if f, err := e.Store.topicFile(slug); err == nil {
			return organizeFingerprint(t, f.Points)
		}
	}
	return ""
}

// moveAcross plans moving selected points of src to the topic m.Target names, under To. A direct write checks both
// fingerprints; a pending one records the selected points' content and both topics' tree fingerprints, so a new point
// or candidate in either topic while it waits does not stop the user's confirmation. A dry run answers without
// writing anything, pending or not.
func (e *Engine) moveAcross(l *organizeLog, src topicImage, o TopicOrganize, call organizeCall) (TopicOrganizeResult, error) {
	m := o.MoveAcross
	if m == nil || m.Target == "" || m.ExpectedTargetFingerprint == "" || len(m.IDs) == 0 {
		return TopicOrganizeResult{}, fmt.Errorf("%w: move_across needs target, expected_target_fingerprint and ids", ErrInvalidOrganize)
	}
	if len(o.MovePoints)+len(o.RenamePath)+len(o.FoldPath) > 0 || o.Parent != nil || o.Batch != "" {
		return TopicOrganizeResult{}, fmt.Errorf("%w: a cross-topic move goes alone", ErrInvalidOrganize)
	}
	s := e.Store
	res := TopicOrganizeResult{DryRun: o.DryRun, Ops: []TopicOpResult{{Topic: src.Meta.Slug, Op: kbwire.TopicOpMoveAcross, Outcome: TopicOpApplied}}}
	drop := func(reason TopicOpReason, stale bool) (TopicOrganizeResult, error) {
		res.Ops[0].Outcome, res.Ops[0].Reason = kbwire.TopicOpDropped, reason
		res.Stale = stale
		return res, nil
	}
	if m.Target == src.Meta.Slug {
		return drop(TopicOpMergeSelf, false)
	}
	if err := l.waits(m.Target); err != nil {
		return res, err
	}
	dst, err := s.transferImage(m.Target)
	if errors.Is(err, ErrNotFound) {
		return drop(TopicOpMergeMissing, false)
	}
	if err != nil {
		return res, err
	}
	if dst.fingerprint() != m.ExpectedTargetFingerprint {
		return drop(kbwire.TopicOpStale, true)
	}
	path, bad := checkTopicPath(m.To)
	if bad != "" {
		return drop(kbwire.TopicOpBadPath, false)
	}
	fp, ok := selectedPointsFP(src.File.Points, m.IDs)
	if !ok {
		return drop(kbwire.TopicOpPointNotFound, false)
	}
	if len(dst.File.Points)+len(m.IDs) > maxTopicPoints {
		return drop(TopicOpTooManyPoints, false)
	}
	if o.DryRun {
		return res, nil
	}
	edit := TopicBatchEdit{Topic: src.Meta.Slug, TreeFingerprint: treeFingerprint(&src.Meta),
		MoveAcross: &kbwire.TopicBatchMoveAcross{Target: dst.Meta.Slug, IDs: m.IDs, To: path}}
	if o.Pending {
		if l.pendingBy(call.writer) >= maxPendingPerWriter {
			return res, fmt.Errorf("%w: %d batches of this writer wait for the user already (at most %d)", ErrInvalidOrganize, l.pendingBy(call.writer), maxPendingPerWriter)
		}
		b := organizeBatch{SourceTree: treeFingerprint(&src.Meta), TargetTree: treeFingerprint(&dst.Meta), Target: dst.Meta.Slug, MovePointsFP: fp,
			TopicBatch: TopicBatch{ID: newBatchID(call.now), By: call.writer, At: call.now, Why: oneLine(o.Why), State: kbwire.TopicBatchPending,
				Edits: []TopicBatchEdit{edit}}}
		l.Batches = append(l.Batches, b)
		res.Ops[0].Outcome = TopicOpPending
		res.Batch = b.ID
		res.Fingerprint = src.fingerprint()
		return res, e.Store.writeOrganize(*l, call.now)
	}
	p, moved, ok := buildMovePlan(src, dst, m.IDs, path)
	if !ok || len(moved) == 0 {
		return drop(kbwire.TopicOpPointNotFound, false)
	}
	b := organizeBatch{SourceTree: treeFingerprint(&src.Meta), TargetTree: treeFingerprint(&dst.Meta), Target: dst.Meta.Slug, MovePointsFP: fp,
		TopicBatch: TopicBatch{ID: newBatchID(call.now), By: call.writer, At: call.now, Why: oneLine(o.Why), State: kbwire.TopicBatchApplied,
			Edits: []TopicBatchEdit{edit}}, Applier: call.writer}
	l.Batches = append(l.Batches, b)
	live := l.find(b.ID)
	if err := e.commitTransfer(l, live, p, call.now); err != nil {
		return res, err
	}
	res.Batch = b.ID
	res.Fingerprint = e.sourceFingerprint(src.Meta.Slug)
	return res, nil
}

// confirmMove applies a pending cross-topic move as the user confirmed it: the selected points must still be in the
// source unchanged, the destination the same topic, and its room enough. New points or candidates elsewhere do not
// matter.
func (e *Engine) confirmMove(l *organizeLog, b *organizeBatch, now time.Time) (TopicOrganizeResult, error) {
	s := e.Store
	r := TopicOrganizeResult{Batch: b.ID, Ops: []TopicOpResult{}}
	ed := b.moveAcrossEdit()
	if len(b.Edits) != 1 || ed == nil || b.Target == "" {
		return r, ErrInvalidOrganize
	}
	mv := ed.MoveAcross
	stale := func() (TopicOrganizeResult, error) {
		b.State, b.Decided = kbwire.TopicBatchStale, now
		r.Stale = true
		r.Ops = append(r.Ops, TopicOpResult{Topic: ed.Topic, Op: kbwire.TopicOpMoveAcross, Outcome: kbwire.TopicOpDropped, Reason: kbwire.TopicOpStale})
		return r, s.writeOrganize(*l, now)
	}
	if err := l.waits(ed.Topic, b.Target); err != nil {
		return r, err
	}
	src, err := s.transferImage(ed.Topic)
	if errors.Is(err, ErrNotFound) {
		return stale()
	}
	if err != nil {
		return r, err
	}
	dst, err := s.transferImage(b.Target)
	if errors.Is(err, ErrNotFound) {
		return stale()
	}
	if err != nil {
		return r, err
	}
	fp, ok := selectedPointsFP(src.File.Points, mv.IDs)
	path, bad := checkTopicPath(mv.To)
	if !ok || bad != "" || mv.Target != b.Target || treeFingerprint(&src.Meta) != b.SourceTree || treeFingerprint(&dst.Meta) != b.TargetTree ||
		fp != b.MovePointsFP || len(dst.File.Points)+len(mv.IDs) > maxTopicPoints {
		return stale()
	}
	p, moved, ok := buildMovePlan(src, dst, mv.IDs, path)
	if !ok || len(moved) == 0 {
		return stale()
	}
	b.Applier = UserWriter
	if err := e.commitTransfer(l, b, p, now); err != nil {
		return r, err
	}
	r.Ops = append(r.Ops, TopicOpResult{Topic: ed.Topic, Op: kbwire.TopicOpMoveAcross, Outcome: TopicOpApplied})
	r.Fingerprint = e.sourceFingerprint(ed.Topic)
	return r, nil
}
