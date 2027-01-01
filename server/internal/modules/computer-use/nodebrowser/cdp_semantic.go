package nodebrowser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// cdpSemanticMaxElements bounds the number of interactive elements in one snapshot.
	cdpSemanticMaxElements = 400
	// cdpSemanticMaxTrackedKeys bounds the per-session/per-tab snapshot history kept for dirty diffs.
	cdpSemanticMaxTrackedKeys = 128
	// cdpSemanticMaxTextBytes bounds every free-text field emitted into the semantic tree.
	cdpSemanticMaxTextBytes = 120
	// cdpSemanticMaxRoleBytes bounds the role field, which is hashed into refs and copied into every element. ARIA
	// roles are short tokens; the cap also prevents a multi-kilobyte role attribute from inflating payloads/fingerprints.
	cdpSemanticMaxRoleBytes = 64
	// cdpSemanticMaxPathBytes bounds the deterministic DOM path used in a semantic ref anchor.
	cdpSemanticMaxPathBytes = 300
	// cdpSemanticRefHashBytes controls the short hash suffix length (8 hex characters).
	cdpSemanticRefHashBytes  = 4
	cdpSemanticCoordinateCap = 100000
)

// cdpSemanticRawWindow is the viewport geometry read by the snapshot expression.
type cdpSemanticRawWindow struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
	Scale  float64 `json:"scale"`
}

// cdpSemanticRawElement is one interactive element described by the in-page snapshot expression. It deliberately has
// no value field: password input values are never read or returned.
type cdpSemanticRawElement struct {
	RefIndex   int     `json:"n"`
	Role       string  `json:"role"`
	Title      string  `json:"title"`
	Identifier string  `json:"identifier"`
	Help       string  `json:"help"`
	Enabled    bool    `json:"enabled"`
	Focused    bool    `json:"focused"`
	Secure     bool    `json:"secure"`
	X          float64 `json:"x"`
	Y          float64 `json:"y"`
	Width      float64 `json:"width"`
	Height     float64 `json:"height"`
	Path       string  `json:"path"`
}

// cdpSemanticRaw is the structured payload collected by the in-page snapshot expression.
type cdpSemanticRaw struct {
	URL      string                  `json:"url"`
	Title    string                  `json:"title"`
	Elements []cdpSemanticRawElement `json:"elements"`
	Window   *cdpSemanticRawWindow   `json:"window"`
}

// cdpSemanticRawExpr reads the structured payload recorded by cdpSnapshotExpr on the target page.
const cdpSemanticRawExpr = `(globalThis.__personaSemanticRaw || null)`

// cdpSemanticKey identifies one tab inside one browser session for revision and dirty-diff tracking.
func cdpSemanticKey(session, alias string) string {
	if alias == "" {
		alias = "p1"
	}
	return session + "\x00" + alias
}

// cdpClipText normalizes whitespace and bounds text to maxBytes at a UTF-8 boundary.
func cdpClipText(s string, maxBytes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// cdpNormalizeRole trims and lowercases a role attribute (which may be a whitespace-separated token list) and bounds
// it at a UTF-8 boundary before it is hashed into a ref or copied into PersonaControlElement.Role.
func cdpNormalizeRole(role string) string {
	return cdpClipText(strings.ToLower(strings.TrimSpace(role)), cdpSemanticMaxRoleBytes)
}

// cdpRoleHasPassword reports whether the raw role attribute contains a password token. It inspects the unbounded
// value so role truncation never weakens the secure fallback.
func cdpRoleHasPassword(role string) bool {
	for _, token := range strings.Fields(strings.ToLower(role)) {
		if token == "password" {
			return true
		}
	}
	return false
}

// cdpSemanticRefBase is the deterministic anchor for a semantic ref: role, accessible label or stable identifier,
// and DOM path. Elements with a stable identifier keep their ref across label edits; anonymous elements include the
// accessible label. Ephemeral numeric indices are never part of the anchor.
func cdpSemanticRefBase(e cdpSemanticRawElement) string {
	role := cdpNormalizeRole(e.Role)
	ident := cdpClipText(e.Identifier, cdpSemanticMaxTextBytes)
	path := cdpClipText(e.Path, cdpSemanticMaxPathBytes)
	if ident != "" {
		return strings.Join([]string{role, ident, path}, "\x1f")
	}
	return strings.Join([]string{role, cdpClipText(e.Title, cdpSemanticMaxTextBytes), path}, "\x1f")
}

// cdpSemanticBaseRef hashes a semantic anchor into the short e_<hex> form.
func cdpSemanticBaseRef(base string) string {
	sum := sha256.Sum256([]byte(base))
	return "e_" + hex.EncodeToString(sum[:cdpSemanticRefHashBytes])
}

func cdpClampInt(v float64) int {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	r := math.Round(v)
	if r > cdpSemanticCoordinateCap {
		r = cdpSemanticCoordinateCap
	} else if r < -cdpSemanticCoordinateCap {
		r = -cdpSemanticCoordinateCap
	}
	return int(r)
}

func cdpClampFloat(v, minVal, maxVal float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return minVal
	}
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

func cdpSemanticWindow(raw *cdpSemanticRawWindow) *proto.PersonaControlWindow {
	if raw == nil {
		return nil
	}
	scale := cdpClampFloat(raw.Scale, 1, 100)
	return &proto.PersonaControlWindow{
		X:      cdpClampFloat(raw.X, -1000000, 1000000),
		Y:      cdpClampFloat(raw.Y, -1000000, 1000000),
		Width:  cdpClampFloat(raw.Width, 0, 1000000),
		Height: cdpClampFloat(raw.Height, 0, 1000000),
		Scale:  scale,
	}
}

// cdpBuildSemanticElements converts raw elements into bounded proto.PersonaControlElement values with stable semantic
// refs and returns semantic ref -> legacy numeric index for in-page resolution. Duplicate anchors are disambiguated
// deterministically in DOM order with a _2, _3, ... suffix.
func cdpBuildSemanticElements(raw cdpSemanticRaw) ([]proto.PersonaControlElement, map[string]int) {
	limit := len(raw.Elements)
	if limit > cdpSemanticMaxElements {
		limit = cdpSemanticMaxElements
	}
	elements := make([]proto.PersonaControlElement, 0, limit)
	refToIndex := make(map[string]int, limit)
	usedBase := make(map[string]int, limit)
	for i := 0; i < limit; i++ {
		re := raw.Elements[i]
		role := cdpNormalizeRole(re.Role)
		if role == "" {
			continue
		}
		baseRef := cdpSemanticBaseRef(cdpSemanticRefBase(re))
		n := usedBase[baseRef] + 1
		usedBase[baseRef] = n
		ref := baseRef
		if n > 1 {
			ref = baseRef + "_" + strconv.Itoa(n)
		}
		secure := re.Secure || cdpRoleHasPassword(re.Role)
		el := proto.PersonaControlElement{
			Ref:        ref,
			Role:       proto.ControlBatchElementRole(role),
			Title:      cdpClipText(re.Title, cdpSemanticMaxTextBytes),
			Identifier: cdpClipText(re.Identifier, cdpSemanticMaxTextBytes),
			Help:       cdpClipText(re.Help, cdpSemanticMaxTextBytes),
			Enabled:    re.Enabled,
			Focused:    re.Focused,
			Secure:     secure,
			X:          cdpClampInt(re.X),
			Y:          cdpClampInt(re.Y),
			Width:      cdpClampInt(re.Width),
			Height:     cdpClampInt(re.Height),
		}
		elements = append(elements, el)
		if re.RefIndex > 0 {
			refToIndex[ref] = re.RefIndex
		}
	}
	return elements, refToIndex
}

// cdpSetSemanticRefsExpr installs the semantic ref -> element map on the target page using the legacy numeric
// __personaRefs map created by the same snapshot.
func cdpSetSemanticRefsExpr(refToIndex map[string]int) string {
	m, _ := json.Marshal(refToIndex)
	return `(function(m) {
  const out = Object.create(null);
  const refs = globalThis.__personaRefs || {};
  for (const k of Object.keys(m || {})) {
    const el = refs[m[k]];
    if (el) out[k] = el;
  }
  globalThis.__personaSemanticRefs = out;
  return true;
})(` + string(m) + `)`
}

// cdpSemanticElementFingerprint captures every semantic field except the stable ref so unchanged elements are not
// reported as changed.
func cdpSemanticElementFingerprint(el proto.PersonaControlElement) string {
	type fingerprint struct {
		Role       proto.ControlBatchElementRole
		Title      string
		Identifier string
		Help       string
		Enabled    bool
		Focused    bool
		Secure     bool
		X          int
		Y          int
		Width      int
		Height     int
	}
	raw, _ := json.Marshal(fingerprint{
		Role:       el.Role,
		Title:      el.Title,
		Identifier: el.Identifier,
		Help:       el.Help,
		Enabled:    el.Enabled,
		Focused:    el.Focused,
		Secure:     el.Secure,
		X:          el.X,
		Y:          el.Y,
		Width:      el.Width,
		Height:     el.Height,
	})
	return string(raw)
}

type cdpSemanticHistoryEntry struct {
	revision     int64
	fingerprints map[string]string
	order        []string
}

// cdpSemanticTracker keeps a bounded LRU of per-session/per-tab snapshots for monotonic revisions and dirty diffs.
// evictedRevFloor remembers the highest revision removed by LRU eviction or reset so a key that reappears never
// goes backwards.
type cdpSemanticTracker struct {
	mu              sync.Mutex
	max             int
	entries         map[string]*cdpSemanticHistoryEntry
	lruOrder        []string
	evictedRevFloor int64
}

func newCDPSemanticTracker(maxEntries int) *cdpSemanticTracker {
	if maxEntries <= 0 {
		maxEntries = cdpSemanticMaxTrackedKeys
	}
	return &cdpSemanticTracker{
		max:     maxEntries,
		entries: map[string]*cdpSemanticHistoryEntry{},
	}
}

var cdpSemanticHistory = newCDPSemanticTracker(cdpSemanticMaxTrackedKeys)

func (t *cdpSemanticTracker) reset() {
	t.mu.Lock()
	for _, entry := range t.entries {
		if entry.revision > t.evictedRevFloor {
			t.evictedRevFloor = entry.revision
		}
	}
	t.entries = map[string]*cdpSemanticHistoryEntry{}
	t.lruOrder = nil
	t.mu.Unlock()
}

func (t *cdpSemanticTracker) touchLocked(key string) {
	for i, k := range t.lruOrder {
		if k == key {
			t.lruOrder = append(t.lruOrder[:i], t.lruOrder[i+1:]...)
			break
		}
	}
	t.lruOrder = append(t.lruOrder, key)
}

// cdpSemanticCandidate is the uncommitted result of diffing one snapshot against the last committed baseline. The
// baseline is deliberately not mutated until the clipped payload has been assembled, so entries dropped by output
// clipping keep their previous state and are re-reported on a later snapshot.
type cdpSemanticCandidate struct {
	key          string
	revision     int64
	fingerprints map[string]string
	order        []string
	changed      []string
	removed      []string
	prev         *cdpSemanticHistoryEntry
}

// cdpSemanticDelivery describes the semantic entries that survived output clipping and were actually sent in the
// final result. Counts are prefix lengths of the candidate's element/changed/removed lists.
type cdpSemanticDelivery struct {
	present  bool
	elements int
	changed  int
	removed  int
}

func (t *cdpSemanticTracker) prepare(key string, elements []proto.PersonaControlElement) *cdpSemanticCandidate {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.prepareLocked(key, elements)
}

// prepareLocked computes the candidate; the caller must hold t.mu.
func (t *cdpSemanticTracker) prepareLocked(key string, elements []proto.PersonaControlElement) *cdpSemanticCandidate {
	prev := t.entries[key]
	var revision int64
	if prev != nil {
		revision = prev.revision + 1
	} else {
		revision = t.evictedRevFloor + 1
	}
	fingerprints := make(map[string]string, len(elements))
	order := make([]string, 0, len(elements))
	var changed []string
	for _, el := range elements {
		fp := cdpSemanticElementFingerprint(el)
		if _, dup := fingerprints[el.Ref]; dup {
			continue
		}
		fingerprints[el.Ref] = fp
		order = append(order, el.Ref)
		if prev == nil {
			changed = append(changed, el.Ref)
			continue
		}
		oldFP, ok := prev.fingerprints[el.Ref]
		if !ok || oldFP != fp {
			changed = append(changed, el.Ref)
		}
	}
	var removed []string
	if prev != nil {
		for _, ref := range prev.order {
			if _, still := fingerprints[ref]; !still {
				removed = append(removed, ref)
			}
		}
	}
	var prevCopy *cdpSemanticHistoryEntry
	if prev != nil {
		prevCopy = &cdpSemanticHistoryEntry{
			revision:     prev.revision,
			fingerprints: make(map[string]string, len(prev.fingerprints)),
			order:        append([]string(nil), prev.order...),
		}
		for ref, fp := range prev.fingerprints {
			prevCopy.fingerprints[ref] = fp
		}
	}
	return &cdpSemanticCandidate{
		key:          key,
		revision:     revision,
		fingerprints: fingerprints,
		order:        order,
		changed:      changed,
		removed:      removed,
		prev:         prevCopy,
	}
}

// commit advances the baseline using only the entries present in the delivered payload. Element records and changed
// refs update fingerprints to the candidate value; delivered removed refs are deleted. Everything omitted from the
// payload retains its previous baseline state, so a later snapshot recomputes and re-reports it. When no semantic tree
// was delivered (for example the text-only clipping fallback), the baseline is left untouched.
func (t *cdpSemanticTracker) commit(cand *cdpSemanticCandidate, delivery cdpSemanticDelivery) {
	if cand == nil || !delivery.present {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.commitLocked(cand, delivery)
}

// commitLocked advances the baseline; the caller must hold t.mu.
func (t *cdpSemanticTracker) commitLocked(cand *cdpSemanticCandidate, delivery cdpSemanticDelivery) {
	fps := make(map[string]string)
	if cand.prev != nil {
		for ref, fp := range cand.prev.fingerprints {
			fps[ref] = fp
		}
	}
	nElem := delivery.elements
	if nElem < 0 {
		nElem = 0
	} else if nElem > len(cand.order) {
		nElem = len(cand.order)
	}
	for i := 0; i < nElem; i++ {
		ref := cand.order[i]
		fps[ref] = cand.fingerprints[ref]
	}
	nChanged := delivery.changed
	if nChanged < 0 {
		nChanged = 0
	} else if nChanged > len(cand.changed) {
		nChanged = len(cand.changed)
	}
	for i := 0; i < nChanged; i++ {
		ref := cand.changed[i]
		if fp, ok := cand.fingerprints[ref]; ok {
			fps[ref] = fp
		}
	}
	nRemoved := delivery.removed
	if nRemoved < 0 {
		nRemoved = 0
	} else if nRemoved > len(cand.removed) {
		nRemoved = len(cand.removed)
	}
	for i := 0; i < nRemoved; i++ {
		delete(fps, cand.removed[i])
	}

	// Reconstruct order with current DOM order for live baseline refs, then retained previous-only refs whose
	// removal was not delivered. Every baseline ref appears exactly once.
	seen := make(map[string]bool, len(fps))
	order := make([]string, 0, len(fps))
	for _, ref := range cand.order {
		if _, ok := fps[ref]; ok && !seen[ref] {
			order = append(order, ref)
			seen[ref] = true
		}
	}
	if cand.prev != nil {
		for _, ref := range cand.prev.order {
			if _, ok := fps[ref]; ok && !seen[ref] {
				order = append(order, ref)
				seen[ref] = true
			}
		}
	}

	t.entries[cand.key] = &cdpSemanticHistoryEntry{revision: cand.revision, fingerprints: fps, order: order}
	t.touchLocked(cand.key)
	for len(t.entries) > t.max && len(t.lruOrder) > 0 {
		oldest := t.lruOrder[0]
		t.lruOrder = t.lruOrder[1:]
		if evicted := t.entries[oldest]; evicted != nil && evicted.revision > t.evictedRevFloor {
			t.evictedRevFloor = evicted.revision
		}
		delete(t.entries, oldest)
	}
}

// apply prepares and fully commits one snapshot atomically. It is the unclipped path used by unit tests and callers that
// always deliver the complete tree.
func (t *cdpSemanticTracker) apply(key string, elements []proto.PersonaControlElement) (revision int64, changed, removed []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	cand := t.prepareLocked(key, elements)
	t.commitLocked(cand, cdpSemanticDelivery{
		present:  true,
		elements: len(cand.order),
		changed:  len(cand.changed),
		removed:  len(cand.removed),
	})
	return cand.revision, cand.changed, cand.removed
}

// cdpSnapshotLockEntry is a reference-counted per-(session, tab) mutex. Entries are forgotten when the last
// in-flight snapshot unlocks, so the lock table stays bounded without holding any tracker map lock across CDP RPCs.
type cdpSnapshotLockEntry struct {
	mu   sync.Mutex
	refs int
}

// cdpSnapshotLockSet serializes the multi-step snapshot / semantic-tree / semantic-ref-install sequence per tab so
// concurrent Look and page.snapshot() calls never interleave text, semantic data or __personaRefs.
type cdpSnapshotLockSet struct {
	mu      sync.Mutex
	entries map[string]*cdpSnapshotLockEntry
}

func newCDPSnapshotLockSet() *cdpSnapshotLockSet {
	return &cdpSnapshotLockSet{entries: map[string]*cdpSnapshotLockEntry{}}
}

var cdpSnapshotLocks = newCDPSnapshotLockSet()

// lock acquires the mutex for key and returns the matching unlock function. The map mutex is never held while
// waiting for the per-key mutex.
func (l *cdpSnapshotLockSet) lock(key string) func() {
	l.mu.Lock()
	entry := l.entries[key]
	if entry == nil {
		entry = &cdpSnapshotLockEntry{}
		l.entries[key] = entry
	}
	entry.refs++
	l.mu.Unlock()
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 && l.entries[key] == entry {
			delete(l.entries, key)
		}
		l.mu.Unlock()
	}
}

func (l *cdpSnapshotLockSet) dropKey(key string) {
	l.mu.Lock()
	if entry := l.entries[key]; entry != nil && entry.refs == 0 {
		delete(l.entries, key)
	}
	l.mu.Unlock()
}

func (l *cdpSnapshotLockSet) dropSession(session string) {
	prefix := session + "\x00"
	l.mu.Lock()
	for key, entry := range l.entries {
		if entry.refs == 0 && strings.HasPrefix(key, prefix) {
			delete(l.entries, key)
		}
	}
	l.mu.Unlock()
}

func (l *cdpSnapshotLockSet) reset() {
	l.mu.Lock()
	for key, entry := range l.entries {
		if entry.refs == 0 {
			delete(l.entries, key)
		}
	}
	l.mu.Unlock()
}

func (l *cdpSnapshotLockSet) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

// cdpSemanticTrack carries the uncommitted dirty-diff candidate for one tracked Look across output clipping. The
// per-tab snapshot lock remains held until the caller commits the delivered entries and releases the handle, so a
// concurrent snapshot cannot prepare against a partially committed baseline.
type cdpSemanticTrack struct {
	cand   *cdpSemanticCandidate
	unlock func()
}

// commit advances the tracker baseline to exactly the entries present in the final clipped payload.
func (h *cdpSemanticTrack) commit(delivery cdpSemanticDelivery) {
	if h == nil || h.cand == nil {
		return
	}
	cdpSemanticHistory.commit(h.cand, delivery)
}

// release unlocks the per-tab snapshot sequence. It must be called exactly once after the payload is assembled and
// committed (or discarded on an error path).
func (h *cdpSemanticTrack) release() {
	if h == nil || h.unlock == nil {
		return
	}
	h.unlock()
	h.unlock = nil
}

// cdpSemanticDeliveryFromOutput reads the semantic_tree lists that survived clipJSON in the final wire output. Counting
// the actual delivered prefixes (rather than the pre-clip candidate) guarantees the baseline matches what the model saw.
func cdpSemanticDeliveryFromOutput(out []byte) cdpSemanticDelivery {
	var top struct {
		Tree *struct {
			Elements []json.RawMessage `json:"elements"`
			Changed  []json.RawMessage `json:"changed"`
			Removed  []json.RawMessage `json:"removed"`
		} `json:"semantic_tree"`
	}
	if err := json.Unmarshal(out, &top); err != nil || top.Tree == nil {
		return cdpSemanticDelivery{}
	}
	return cdpSemanticDelivery{
		present:  true,
		elements: len(top.Tree.Elements),
		changed:  len(top.Tree.Changed),
		removed:  len(top.Tree.Removed),
	}
}

// cdpSnapshotAndSemantic runs the backward-compatible text snapshot expression and, when the page exposes the
// structured payload, builds the semantic tree and prepares (but does not commit) the per-tab dirty diff. It falls
// back to parsing the legacy snapshot lines when the structured payload is unavailable so Look still emits an additive
// semantic_tree and semantic refs stay resolvable. The whole sequence stays serialized per (session, tab) until the
// returned track handle is released. Callers must commit the clipped delivery and then release; track=false yields a
// nil candidate and only serializes the evaluation sequence.
func cdpSnapshotAndSemantic(ctx context.Context, client *cdpClient, tabSID, session, alias string, full, track bool) (string, *proto.PersonaControlTree, *cdpSemanticTrack, error) {
	key := cdpSemanticKey(session, alias)
	unlock := cdpSnapshotLocks.lock(key)
	text, err := cdpEvalString(ctx, client, tabSID, cdpSnapshotExpr(full))
	if err != nil {
		unlock()
		return "", nil, nil, err
	}
	tree, cand := cdpCollectSemanticTree(ctx, client, tabSID, key, text, track)
	return text, tree, &cdpSemanticTrack{cand: cand, unlock: unlock}, nil
}

// cdpParseSnapshotLines builds fallback raw elements from legacy "[ref=N] role \"label\"" snapshot lines.
func cdpParseSnapshotLines(text string) cdpSemanticRaw {
	var raw cdpSemanticRaw
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "[ref=") {
			continue
		}
		closeIdx := strings.Index(line, "] ")
		if closeIdx <= len("[ref=") {
			continue
		}
		n, err := strconv.Atoi(line[len("[ref="):closeIdx])
		if err != nil || n <= 0 {
			continue
		}
		rest := strings.TrimSpace(line[closeIdx+2:])
		if rest == "" {
			continue
		}
		role := rest
		tail := ""
		if sp := strings.IndexByte(rest, ' '); sp >= 0 {
			role = rest[:sp]
			tail = strings.TrimSpace(rest[sp+1:])
		}
		role = strings.ToLower(strings.TrimSpace(role))
		if role == "" {
			continue
		}
		title := ""
		if strings.HasPrefix(tail, `"`) {
			dec := json.NewDecoder(strings.NewReader(tail))
			var decoded string
			if err := dec.Decode(&decoded); err == nil {
				title = decoded
			}
		}
		secure := role == "password"
		raw.Elements = append(raw.Elements, cdpSemanticRawElement{
			RefIndex: n,
			Role:     role,
			Title:    title,
			Enabled:  true,
			Secure:   secure,
		})
	}
	return raw
}

// cdpCollectSemanticTree builds the tree and installs semantic refs for the tab. When track is true it prepares the
// per-tab revision and dirty diff against the committed baseline but does not commit it; the caller commits only the
// entries that survive output clipping. Script page.snapshot() calls pass track=false so their discarded observations
// cannot hide future Changed/Removed refs.
func cdpCollectSemanticTree(ctx context.Context, client *cdpClient, tabSID, key, snapshotText string, track bool) (*proto.PersonaControlTree, *cdpSemanticCandidate) {
	rawVal, err := cdpEval(ctx, client, tabSID, cdpSemanticRawExpr, false)
	var raw cdpSemanticRaw
	haveRaw := false
	trimmed := strings.TrimSpace(string(rawVal))
	if err == nil && trimmed != "" && trimmed != "null" && json.Unmarshal(rawVal, &raw) == nil {
		haveRaw = true
	}
	if !haveRaw {
		raw = cdpParseSnapshotLines(snapshotText)
	}
	elements, refToIndex := cdpBuildSemanticElements(raw)
	var revision int64
	var changed, removed []string
	var cand *cdpSemanticCandidate
	if track {
		cand = cdpSemanticHistory.prepare(key, elements)
		revision = cand.revision
		changed = cand.changed
		removed = cand.removed
	}
	if len(refToIndex) > 0 {
		_, _ = cdpEval(ctx, client, tabSID, cdpSetSemanticRefsExpr(refToIndex), false)
	}
	tree := &proto.PersonaControlTree{
		App:      "browser",
		Revision: revision,
		Elements: elements,
		Removed:  removed,
		Changed:  changed,
		Window:   cdpSemanticWindow(raw.Window),
	}
	return tree, cand
}

// clipJSONWithSemanticTree shrinks a result that has an additive semantic_tree until it fits the clipJSON budget,
// keeping the result valid JSON. It returns nil when no semantic_tree is present or it cannot fit.
func clipJSONWithSemanticTree(r map[string]any) []byte {
	treeRaw, ok := r["semantic_tree"]
	if !ok {
		return nil
	}
	tree, ok := treeRaw.(map[string]any)
	if !ok {
		return nil
	}
	snapshot, hasSnapshot := r["snapshot"].(string)
	elements, _ := tree["elements"].([]any)
	changed, _ := tree["changed"].([]any)
	removed, _ := tree["removed"].([]any)
	base := make(map[string]any, len(r))
	for k, v := range r {
		base[k] = v
	}
	try := func(nElem, nChanged, nRemoved int, snap string) ([]byte, bool) {
		t := make(map[string]any, len(tree))
		for k, v := range tree {
			t[k] = v
		}
		if nElem < len(elements) {
			if nElem == 0 {
				delete(t, "elements")
			} else {
				t["elements"] = elements[:nElem]
			}
		}
		if nChanged < len(changed) {
			if nChanged == 0 {
				delete(t, "changed")
			} else {
				t["changed"] = changed[:nChanged]
			}
		}
		if nRemoved < len(removed) {
			if nRemoved == 0 {
				delete(t, "removed")
			} else {
				t["removed"] = removed[:nRemoved]
			}
		}
		base["semantic_tree"] = t
		if hasSnapshot {
			base["snapshot"] = snap
		}
		out, err := json.Marshal(base)
		if err != nil || len(out) > browserMost+200 {
			return nil, false
		}
		return out, true
	}
	// Keep the full snapshot text and dirty-diff lists first, shrinking the element list to the largest prefix
	// that fits.
	lo, hi := 0, len(elements)
	var best []byte
	for lo <= hi {
		mid := (lo + hi) / 2
		if out, ok := try(mid, len(changed), len(removed), snapshot); ok {
			best = out
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best != nil {
		return best
	}
	// With no elements kept, trim the changed list, then removed list.
	bestChanged := 0
	lo, hi = 0, len(changed)
	for lo <= hi {
		mid := (lo + hi) / 2
		if _, ok := try(0, mid, len(removed), snapshot); ok {
			bestChanged = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if out, ok := try(0, bestChanged, len(removed), snapshot); ok {
		return out
	}
	bestRemoved := 0
	lo, hi = 0, len(removed)
	for lo <= hi {
		mid := (lo + hi) / 2
		if _, ok := try(0, 0, mid, snapshot); ok {
			bestRemoved = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if out, ok := try(0, 0, bestRemoved, snapshot); ok {
		return out
	}
	// Finally shrink the snapshot text itself.
	bestSnap := -1
	lo, hi = 0, len(snapshot)
	for lo <= hi {
		mid := (lo + hi) / 2
		if _, ok := try(0, 0, 0, clipOutput(snapshot, mid)); ok {
			bestSnap = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if bestSnap >= 0 {
		if out, ok := try(0, 0, 0, clipOutput(snapshot, bestSnap)); ok {
			return out
		}
	}
	return nil
}
