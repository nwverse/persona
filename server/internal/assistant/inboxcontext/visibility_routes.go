package inboxcontext

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	visibleDoneMaxPages  = 200
	visibleDonePageFloor = 50
	visibleDaysPageSize  = 200
)

// ParseDoneDaysZone validates an IANA timezone name for GET /api/v1/inbox/done/days.
// Rejects empty and "Local" so day buckets always reflect an explicit client timezone.
func ParseDoneDaysZone(tz string) (*time.Location, bool) {
	if tz == "" || tz == "Local" || len(tz) > 64 {
		return nil, false
	}
	loc, err := time.LoadLocation(tz)
	return loc, err == nil
}

// CountDoneDays buckets done timestamps by calendar day in loc, newest day first.
func CountDoneDays[D any](times []time.Time, loc *time.Location, makeDay func(day string, count int) D) []D {
	counts := map[string]int{}
	for _, at := range times {
		counts[at.In(loc).Format(time.DateOnly)]++
	}
	keys := make([]string, 0, len(counts))
	for day := range counts {
		keys = append(keys, day)
	}
	slices.SortFunc(keys, func(a, b string) int { return strings.Compare(b, a) })
	out := make([]D, 0, len(keys))
	for _, day := range keys {
		out = append(out, makeDay(day, counts[day]))
	}
	return out
}

// CollectVisibleDone pages through a done-history source and keeps only items allowed by keep,
// up to limit items, returning the next cursor without exposing hidden item IDs when full.
func CollectVisibleDone[T any](
	limit int,
	before time.Time,
	beforeID string,
	fetch func(before time.Time, beforeID string, fetchLimit int) (items []T, lastAt time.Time, lastID string, rawCount int, err error),
	keep func(*T) bool,
	itemKey func(*T) (time.Time, string),
) (kept []T, nextAt time.Time, nextID string, hasNext bool, err error) {
	kept = []T{}
	if limit <= 0 {
		return kept, time.Time{}, "", false, nil
	}
	fetchLimit := max(limit, visibleDonePageFloor)
	curBefore, curBeforeID := before, beforeID
	for range visibleDoneMaxPages {
		batch, lastAt, lastID, rawCount, err := fetch(curBefore, curBeforeID, fetchLimit)
		if err != nil {
			return nil, time.Time{}, "", false, err
		}
		for i := range batch {
			if !keep(&batch[i]) {
				continue
			}
			kept = append(kept, batch[i])
			if len(kept) == limit {
				at, id := itemKey(&batch[i])
				return kept, at, id, true, nil
			}
		}
		if rawCount < fetchLimit || lastAt.IsZero() {
			return kept, time.Time{}, "", false, nil
		}
		curBefore, curBeforeID = lastAt, lastID
	}
	return kept, time.Time{}, "", false, nil
}

// CollectVisibleDoneTimes walks a done-history source and collects DoneAt timestamps of visible items.
func CollectVisibleDoneTimes[T any](
	fetch func(before time.Time, beforeID string, fetchLimit int) (items []T, lastAt time.Time, lastID string, rawCount int, err error),
	keep func(*T) bool,
	doneAt func(*T) *time.Time,
) ([]time.Time, error) {
	var times []time.Time
	var curBefore time.Time
	var curBeforeID string
	for range visibleDoneMaxPages {
		batch, lastAt, lastID, rawCount, err := fetch(curBefore, curBeforeID, visibleDaysPageSize)
		if err != nil {
			return nil, err
		}
		for i := range batch {
			if !keep(&batch[i]) {
				continue
			}
			if at := doneAt(&batch[i]); at != nil {
				times = append(times, *at)
			}
		}
		if rawCount < visibleDaysPageSize || lastAt.IsZero() {
			return times, nil
		}
		curBefore, curBeforeID = lastAt, lastID
	}
	return times, nil
}

// FilterInboxTree enforces ai_visible filtering on an inbox tree response: if the target inbox item
// is hidden, returns visible=false; otherwise drops hidden children and hidden inbox ancestors.
func FilterInboxTree[T any, A any](
	hasTarget bool,
	targetVisible bool,
	children []T,
	childVisible func(*T) bool,
	ancestors []A,
	ancestorVisible func(*A) bool,
) (visible bool, keptChildren []T, keptAncestors []A) {
	if hasTarget && !targetVisible {
		return false, nil, nil
	}
	keptChildren = make([]T, 0, len(children))
	for i := range children {
		if childVisible(&children[i]) {
			keptChildren = append(keptChildren, children[i])
		}
	}
	keptAncestors = make([]A, 0, len(ancestors))
	for i := range ancestors {
		if ancestorVisible(&ancestors[i]) {
			keptAncestors = append(keptAncestors, ancestors[i])
		}
	}
	return true, keptChildren, keptAncestors
}

// CheckExtensionItemAccess enforces fail-closed ai_visible checks on single-item routes for extension
// callers: unreadable config or lookup errors write 503, excluded items write 404 without mutating state.
func CheckExtensionItemAccess(
	w http.ResponseWriter,
	r *http.Request,
	loadCfg func(context.Context) (*assistantwire.InboxVisibilityConfig, error),
	providers func(*assistantwire.InboxVisibilityConfig) map[string]bool,
	unavailErr, noItemErr error,
	check func(id string, cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) (visible bool, err error),
) bool {
	if !IsExtensionRequest(r) {
		return true
	}
	cfg, allowed, ok := AIVisibleFilterConfig(w, r.Context(), true, loadCfg, providers, unavailErr)
	if !ok {
		return false
	}
	visible, err := check(r.PathValue("id"), cfg, allowed)
	if err != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, unavailErr)
		return false
	}
	if !visible {
		apierr.Write(w, http.StatusNotFound, noItemErr)
		return false
	}
	return true
}

// CheckExtensionSuggestionConfirm refuses extension tokens trying to confirm a reply suggestion.
func CheckExtensionSuggestionConfirm(w http.ResponseWriter, r *http.Request, action, confirmAction string, forbiddenErr error) bool {
	if action == confirmAction && IsExtensionRequest(r) {
		apierr.Write(w, http.StatusForbidden, forbiddenErr)
		return false
	}
	return true
}

// ParseDoneQuery parses limit, before, and before_id query parameters for GET /api/v1/inbox/done.
func ParseDoneQuery(v url.Values, defaultLimit, maxLimit int, errLimit, errCursor error) (limit int, before time.Time, beforeID string, err error) {
	limit = defaultLimit
	if raw := v.Get("limit"); raw != "" {
		n, parseErr := strconv.Atoi(raw)
		if parseErr != nil || n < 1 || n > maxLimit {
			return limit, time.Time{}, "", errLimit
		}
		limit = n
	}
	switch raw := v.Get("before"); {
	case raw != "":
		at, parseErr := time.Parse(time.RFC3339Nano, raw)
		if parseErr != nil {
			return limit, time.Time{}, "", errCursor
		}
		before, beforeID = at, v.Get("before_id")
	case v.Get("before_id") != "":
		return limit, time.Time{}, "", errCursor
	}
	return limit, before, beforeID, nil
}

// DoneBefore reports whether an item done at at with id comes after (older than) before/beforeID in done-history order.
func DoneBefore(at time.Time, id string, before time.Time, beforeID string) bool {
	return at.Before(before) || (at.Equal(before) && id < beforeID)
}

// SelectDoneItems filters, orders newest-done-first, and caps a slice of done items to limit.
func SelectDoneItems[T any](items []T, limit int, before time.Time, beforeID string, keep func(T) bool, doneAt func(T) time.Time, idOf func(T) string) []T {
	var out []T
	for _, it := range items {
		if !keep(it) {
			continue
		}
		if !before.IsZero() && !DoneBefore(doneAt(it), idOf(it), before, beforeID) {
			continue
		}
		out = append(out, it)
	}
	slices.SortFunc(out, func(x, y T) int {
		if DoneBefore(doneAt(x), idOf(x), doneAt(y), idOf(y)) {
			return 1
		}
		if DoneBefore(doneAt(y), idOf(y), doneAt(x), idOf(x)) {
			return -1
		}
		return 0
	})
	return out[:min(len(out), limit)]
}

// CheckParentRef validates an inbox parent kind and id.
func CheckParentRef(kind, id string, maxID int, errKind, errID error) error {
	if kind != "inbox" && kind != "todo" && kind != "session" && kind != "agent" {
		return errKind
	}
	if id == "" || len(id) > maxID || strings.TrimSpace(id) != id || strings.IndexFunc(id, unicode.IsControl) >= 0 {
		return errID
	}
	if kind == "agent" {
		source, key, ok := strings.Cut(id, ":")
		if !ok || source == "" || key == "" {
			return errID
		}
	}
	return nil
}

// CheckParentFits checks that hanging item id under parent does not create a cycle or exceed maxDepth.
func CheckParentFits(id, parent string, maxDepth int, nextParent func(cur string) (kind, nextID string, hasParent bool), errCycle, errDeep error) error {
	depth := 1
	for cur, seen := parent, map[string]bool{}; ; depth++ {
		if cur == id || seen[cur] {
			return errCycle
		}
		seen[cur] = true
		if depth > maxDepth {
			return errDeep
		}
		kind, nextID, ok := nextParent(cur)
		if !ok {
			break
		}
		if kind != "inbox" {
			depth++
			break
		}
		cur = nextID
	}
	if depth > maxDepth {
		return errDeep
	}
	return nil
}

// SortTreeChildren orders tree children by StartedAt ascending, breaking ties by ID ascending.
func SortTreeChildren[T any](children []T, startedAt func(T) time.Time, idOf func(T) string) {
	slices.SortStableFunc(children, func(a, b T) int {
		if d := startedAt(a).Compare(startedAt(b)); d != 0 {
			return d
		}
		return strings.Compare(idOf(a), idOf(b))
	})
}

// ServeInboxDone handles GET /api/v1/inbox/done with fail-closed ai_visible filtering for extension callers.
func ServeInboxDone[Q any, P any](
	w http.ResponseWriter, r *http.Request,
	inboxUp func(http.ResponseWriter, *http.Request) bool,
	loadCfg func(context.Context) (*assistantwire.InboxVisibilityConfig, error),
	providers func(*assistantwire.InboxVisibilityConfig) map[string]bool,
	parseQuery func(url.Values) (Q, error),
	loadPage func(context.Context, Q, bool, *assistantwire.InboxVisibilityConfig, map[string]bool) (P, error),
	project func(http.ResponseWriter, *http.Request, P) bool,
	logErr func(error),
	unavailErr error,
) {
	if !inboxUp(w, r) {
		return
	}
	extVis := IsExtensionRequest(r)
	visCfg, allowed, ok := AIVisibleFilterConfig(w, r.Context(), extVis, loadCfg, providers, unavailErr)
	if !ok {
		return
	}
	q, err := parseQuery(r.URL.Query())
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	page, err := loadPage(r.Context(), q, extVis, visCfg, allowed)
	if err != nil {
		logErr(err)
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, unavailErr)
		return
	}
	if project(w, r, page) {
		apierr.WriteJSON(w, page)
	}
}

// ServeInboxDoneDays handles GET /api/v1/inbox/done/days with fail-closed ai_visible filtering for extension callers.
func ServeInboxDoneDays[D any](
	w http.ResponseWriter, r *http.Request,
	inboxUp func(http.ResponseWriter, *http.Request) bool,
	loadCfg func(context.Context) (*assistantwire.InboxVisibilityConfig, error),
	providers func(*assistantwire.InboxVisibilityConfig) map[string]bool,
	loadDays func(context.Context, string, *time.Location, bool, bool, *assistantwire.InboxVisibilityConfig, map[string]bool) ([]D, error),
	makeResp func(tz string, days []D) any,
	logErr func(error),
	zoneErr, unavailErr error,
) {
	if !inboxUp(w, r) {
		return
	}
	extVis := IsExtensionRequest(r)
	visCfg, allowed, ok := AIVisibleFilterConfig(w, r.Context(), extVis, loadCfg, providers, unavailErr)
	if !ok {
		return
	}
	tz := r.URL.Query().Get("tz")
	loc, valid := ParseDoneDaysZone(tz)
	if !valid {
		apierr.Write(w, http.StatusBadRequest, zoneErr)
		return
	}
	days, err := loadDays(r.Context(), tz, loc, r.URL.Query().Get("sources") == "all", extVis, visCfg, allowed)
	if err != nil {
		logErr(err)
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, unavailErr)
		return
	}
	apierr.WriteJSON(w, makeResp(tz, days))
}

// ServeInboxTree handles GET /api/v1/inbox/tree/{kind}/{id...} with fail-closed ai_visible filtering for extensions.
func ServeInboxTree[Tree any](
	w http.ResponseWriter, r *http.Request,
	inboxUp func(http.ResponseWriter, *http.Request) bool,
	loadCfg func(context.Context) (*assistantwire.InboxVisibilityConfig, error),
	providers func(*assistantwire.InboxVisibilityConfig) map[string]bool,
	loadTree func(kind, id string) (Tree, error),
	filterExt func(Tree, *assistantwire.InboxVisibilityConfig, map[string]bool) (Tree, bool),
	project func(http.ResponseWriter, *http.Request, Tree) bool,
	isNotFound func(error) bool,
	unavailErr, noItemErr error,
) {
	if !inboxUp(w, r) {
		return
	}
	extVis := IsExtensionRequest(r)
	visCfg, allowed, ok := AIVisibleFilterConfig(w, r.Context(), extVis, loadCfg, providers, unavailErr)
	if !ok {
		return
	}
	t, err := loadTree(r.PathValue("kind"), r.PathValue("id"))
	if err == nil && extVis {
		var visible bool
		if t, visible = filterExt(t, visCfg, allowed); !visible {
			err = noItemErr
		}
	}
	switch {
	case isNotFound(err):
		apierr.Write(w, http.StatusNotFound, err)
	case err != nil:
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		if project(w, r, t) {
			apierr.WriteJSON(w, t)
		}
	}
}
