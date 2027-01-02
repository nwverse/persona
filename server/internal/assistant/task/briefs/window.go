package briefs

// ColdPromotion is one archived to-do's decoded brief and its link, ready to promote into the hot book.
type ColdPromotion struct {
	todoID string
	entry  *Entry
	link   TaskBriefLink
}

// NewColdPromotion builds one archived promotion row.
func NewColdPromotion(todoID string, entry *Entry, link TaskBriefLink) ColdPromotion {
	return ColdPromotion{todoID: todoID, entry: entry, link: link}
}

// HistoryPublisher is the book-side publisher for one filtered history batch. The briefs book calls it once per row,
// in order, while its state lock is held. It must not call back into this Book: the lock is not reentrant.
type HistoryPublisher interface {
	PublishPromoted(todoID string)
}

// InstallHistory installs the cold entries and links of one filtered batch while holding the state lock, acquired
// non-blockingly in the same position as before (after the caller's reports lock). It returns false without running
// the publisher when the lock is busy.
func (b *Book) InstallHistory(rows []ColdPromotion, publisher HistoryPublisher) bool {
	if !b.mu.TryLock() {
		return false
	}
	defer b.mu.Unlock()
	b.init()
	for _, row := range rows {
		if row.entry != nil {
			if b.briefs[row.link.Brief] == nil {
				b.briefs[row.link.Brief] = row.entry
			}
			b.links[row.todoID] = row.link
		}
		publisher.PublishPromoted(row.todoID)
	}
	return true
}

// HistoryPrune is one sweep batch's transition section. PruneHistory acquires writeMu then mu and binds the batch;
// ForgetRetired removes only that batch's links while the section is held, and Unlock releases the locks in reverse.
type HistoryPrune struct {
	b    *Book
	ids  []string
	held bool
}

// PruneHistory tries writeMu then mu for the batch and binds its ids. On failure it releases any lock it took and the
// returned section is not held.
func (b *Book) PruneHistory(ids []string) (*HistoryPrune, bool) {
	if !b.writeMu.TryLock() {
		return nil, false
	}
	if !b.mu.TryLock() {
		b.writeMu.Unlock()
		return nil, false
	}
	return &HistoryPrune{b: b, ids: ids, held: true}, true
}

// ForgetRetired removes this batch's links and, when a brief has no link left, the brief itself. It runs inside the
// sweep section while it is held; it takes no lock and cannot name another batch.
func (p *HistoryPrune) ForgetRetired() {
	if p == nil || !p.held {
		// The sweep window only calls this after PruneHistory acquired the section.
		panic("briefs.HistoryPrune.ForgetRetired called without the sweep lock")
	}
	for _, id := range p.ids {
		p.b.forgetLocked(id)
	}
}

// Unlock releases mu then writeMu.
func (p *HistoryPrune) Unlock() {
	if p == nil || !p.held {
		return
	}
	p.held = false
	p.b.mu.Unlock()
	p.b.writeMu.Unlock()
}

func (b *Book) forgetLocked(id string) {
	brief := b.links[id].Brief
	delete(b.links, id)
	if brief == "" {
		return
	}
	for _, l := range b.links {
		if l.Brief == brief {
			return
		}
	}
	delete(b.briefs, brief)
}
