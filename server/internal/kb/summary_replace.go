package kb

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
)

// An explicit summary write (kb_update, HTTP PUT, an extension's kb.update) replaces the whole summary.md and, unless
// it says otherwise, locks it against the automatic rewrite. A one-turn recap sent as summary instead of log used to
// wipe a project's page that way with no copy left (#52592). So a replacement that would drop most of a page has to be
// confirmed, the version before an explicit replacement is kept, and summary_policy "auto" gives the page back.

// previousSummaryFile, beside summary.md, is the version the last explicit write replaced: one copy, sealed like
// summary.md, so copying it over summary.md restores it. The leading dot keeps it out of search, like .receipts.json.
const previousSummaryFile = ".summary.prev.md"

// summaryShrinkFloor is the size under which a page is short enough to be replaced by anything.
const summaryShrinkFloor = 1024

// ErrSummaryShrink refuses an unconfirmed write that would drop most of summary.md.
var ErrSummaryShrink = errors.New("summary replaces the whole summary.md, and this would drop most of it")

// summaryShrinks: next keeps under a quarter of old, or under half of it and none of its sections.
func summaryShrinks(old, next []byte) bool {
	old, next = bytes.TrimSpace(old), bytes.TrimSpace(next)
	if len(old) < summaryShrinkFloor {
		return false
	}
	return len(next) < len(old)/4 || len(next) < len(old)/2 && summarySections(old) > 1 && summarySections(next) == 0
}

func summarySections(text []byte) int {
	n := 0
	for line := range bytes.Lines(text) {
		if bytes.HasPrefix(line, []byte("## ")) {
			n++
		}
	}
	return n
}

// checkSummaryEdit refuses an explicit summary write before any of its update is applied: a refusal from the write
// itself would come after the metadata, leaving a locked summary that was never saved. confirmed skips only the shrink
// check, never the size cap.
func (s *Store) checkSummaryEdit(kind, id, summary string, confirmed bool) error {
	if summary == "" || kind != KindProject && kind != KindChat {
		return nil
	}
	next := replaySummaryBody(kind, summary)
	if len(next) > SummaryMaxBytes {
		return summaryTooLargeError(len(next))
	}
	// Strict also when confirmed: the write keeps a copy of what it replaces, and a link could lead outside the entry.
	old, _, err := s.readSummaryBytesStrict(kind, id)
	if err != nil {
		return err
	}
	if confirmed || !summaryShrinks(old, next) {
		return nil
	}
	instead := ""
	if kind == KindProject { // a chat takes no log
		instead = "Send progress as log instead. "
	}
	return fmt.Errorf("%w: %d bytes would become %d. Nothing was saved. %sTo replace the page anyway, send the same "+
		"update with confirm_shrink=true", ErrSummaryShrink, len(old), len(next), instead)
}

// keepPreviousSummary saves old, the text an explicit write is about to replace, over the copy kept before it. The
// caller holds metaMu and does not replace summary.md when this fails.
func (s *Store) keepPreviousSummary(kind, id string, old []byte) error {
	if kind != KindProject && kind != KindChat || len(bytes.TrimSpace(old)) == 0 {
		return nil
	}
	sealed, err := s.sealBlob(kind, id, "summary.md", old)
	if err != nil {
		return err
	}
	return writeFileRaw(s.path(kind, id, previousSummaryFile), sealed)
}

// PreviousSummaryPath is where the version the last explicit write replaced is kept, relative to the data directory;
// "" when there is none.
func (s *Store) PreviousSummaryPath(kind, id string) string {
	if !fileExists(s.path(kind, id, previousSummaryFile)) {
		return ""
	}
	return kind + "/" + SafeID(id) + "/" + previousSummaryFile
}

// SummaryLocked reports whether the automatic rewrite leaves the summary of a project or chat alone.
func (s *Store) SummaryLocked(kind, id string) bool {
	var t Tagging
	ok, err := s.readCodecJSON(s.entityPath(kind, id), &t)
	return err == nil && ok && taggingFieldLocked(&t, "summary")
}

// resumesSummary: the owner sets summary_policy to automatic, which also ends the lock an explicit summary left.
func (u UserUpdate) resumesSummary() bool {
	return u.SummaryPolicy != nil && *u.SummaryPolicy != summaryOff
}

// unlockSummary gives the summary back to the automatic rewrite, whoever held it, and reports whether it was held.
func unlockSummary(t *Tagging) bool {
	if !taggingFieldLocked(t, "summary") {
		return false
	}
	t.LockedFields = slices.DeleteFunc(t.LockedFields, func(f string) bool { return f == "summary" })
	delete(t.Provenance, "summary")
	if len(t.Provenance) == 0 {
		t.Provenance = nil
	}
	return true
}
