package sessioncache

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// ListRevisionHeader names the revision a `since` read reached, on its 304 as on its 200 (#53191).
const ListRevisionHeader = "X-Persona-List-Revision"

// CountsTagHeader is the validator of a with_counts page's counts, without their revision. A `since` read that sends
// the tag of the counts it holds in CountsMatchHeader gets its page without `counts` when they are still the same: a
// working Agent's new line changes its row, rarely the counts (#53191).
const (
	CountsTagHeader   = "X-Persona-Counts-Tag"
	CountsMatchHeader = "X-Persona-Counts-Match"
)

// WritePage writes a paged list read: the page, with its counts when with_counts asked for them (and their tag in
// CountsTagHeader) and the space order when with_space_order did. A `since` read's first page also gets a weak ETag over its body without the revisions,
// so the same delta at a newer revision (nothing in this view changed: the same rows, removals, total and counts) has
// the same tag. A client that sends the tag of the delta it last applied, while it still stands at that delta's
// revision, gets a 304 with the new revision in ListRevisionHeader: applying the same delta again would change nothing.
// A `since` read whose CountsMatchHeader names the current counts gets the page without them. First pages and cursor
// pages are written as before.
func WritePage(w http.ResponseWriter, r *http.Request, opts sessionlist.Options, page sessionlist.Page, counts *sessionlist.Counts, withSpaceOrder bool, order func() []SpaceRef) {
	var spaces []SpaceRef
	if withSpaceOrder {
		spaces = order()
	}
	h := w.Header()
	var blankCounts *sessionlist.Counts
	countsTag := ""
	if counts != nil {
		c := *counts
		c.Revision = ""
		blankCounts = &c
		countsTag = deltaETag(blankCounts)
		h.Set(CountsTagHeader, countsTag)
	}
	if opts.Since == "" || opts.Cursor != "" {
		writeBody(w, pageBody(page, counts, withSpaceOrder, spaces))
		return
	}
	blank := page
	blank.Revision = ""
	tag := deltaETag(pageBody(blank, blankCounts, withSpaceOrder, spaces))
	h.Set("ETag", tag)
	h.Set("Cache-Control", "private, no-store") // the client keeps its own validator; a browser copy would hold an old revision
	h.Set(ListRevisionHeader, page.Revision)
	if inm := r.Header.Values("If-None-Match"); len(inm) > 0 && assistantwire.WeakETagMatches(inm, tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if countsTag != "" && r.Header.Get(CountsMatchHeader) == countsTag {
		counts = nil // the client's counts are these: the page goes without them
	}
	writeBody(w, pageBody(page, counts, withSpaceOrder, spaces))
}

func pageBody(page sessionlist.Page, counts *sessionlist.Counts, withSpaceOrder bool, spaces []SpaceRef) any {
	switch {
	case withSpaceOrder:
		return spaceOrderedPage{Page: page, Counts: counts, SpaceOrder: spaces}
	case counts != nil:
		return sessionlist.PageWithCounts{Page: page, Counts: *counts}
	default:
		return page
	}
}

func writeBody(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(body)
}

// deltaETag is W/"sd1-<32 hex>" over the body as json.Encoder writes it.
func deltaETag(body any) string {
	var b bytes.Buffer
	_ = json.NewEncoder(&b).Encode(body)
	sum := sha256.Sum256(b.Bytes())
	return `W/"sd1-` + hex.EncodeToString(sum[:16]) + `"`
}
