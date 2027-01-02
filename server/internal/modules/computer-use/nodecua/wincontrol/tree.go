package wincontrol

// tree.go builds the deterministic semantic tree from a Windows UI Automation snapshot: stable e_<short-hash> refs
// with sibling disambiguation, bounded UTF-8-safe role and text clipping, password and secure-ancestor redaction,
// element caps, and a monotonic dirty-diff tracker.

import (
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
	treeMaxElements   = 400
	treeMaxTextBytes  = 120
	treeMaxRoleBytes  = 64
	treeMaxPathBytes  = 300
	treeMaxTrackedKey = 128
	treeRefHashBytes  = 4
	treeCoordinateCap = 100000
)

// Microsoft UI Automation control type and property identifiers from UIAutomationClient.h. The control type range
// starts at 50000 and ends at 50040 (AppBar); unknown identifiers map to the custom role.
const (
	uiaButtonControlTypeID       = 50000
	uiaCalendarControlTypeID     = 50001
	uiaCheckBoxControlTypeID     = 50002
	uiaComboBoxControlTypeID     = 50003
	uiaEditControlTypeID         = 50004
	uiaHyperlinkControlTypeID    = 50005
	uiaImageControlTypeID        = 50006
	uiaListItemControlTypeID     = 50007
	uiaListControlTypeID         = 50008
	uiaMenuControlTypeID         = 50009
	uiaMenuBarControlTypeID      = 50010
	uiaMenuItemControlTypeID     = 50011
	uiaProgressBarControlTypeID  = 50012
	uiaRadioButtonControlTypeID  = 50013
	uiaScrollBarControlTypeID    = 50014
	uiaSliderControlTypeID       = 50015
	uiaSpinnerControlTypeID      = 50016
	uiaStatusBarControlTypeID    = 50017
	uiaTabControlTypeID          = 50018
	uiaTabItemControlTypeID      = 50019
	uiaTextControlTypeID         = 50020
	uiaToolBarControlTypeID      = 50021
	uiaToolTipControlTypeID      = 50022
	uiaTreeControlTypeID         = 50023
	uiaTreeItemControlTypeID     = 50024
	uiaCustomControlTypeID       = 50025
	uiaGroupControlTypeID        = 50026
	uiaThumbControlTypeID        = 50027
	uiaDataGridControlTypeID     = 50028
	uiaDataItemControlTypeID     = 50029
	uiaDocumentControlTypeID     = 50030
	uiaSplitButtonControlTypeID  = 50031
	uiaWindowControlTypeID       = 50032
	uiaPaneControlTypeID         = 50033
	uiaHeaderControlTypeID       = 50034
	uiaHeaderItemControlTypeID   = 50035
	uiaTableControlTypeID        = 50036
	uiaTitleBarControlTypeID     = 50037
	uiaSeparatorControlTypeID    = 50038
	uiaSemanticZoomControlTypeID = 50039
	uiaAppBarControlTypeID       = 50040

	uiaBoundingRectanglePropertyID = 30001
	uiaProcessIDPropertyID         = 30002
	uiaControlTypePropertyID       = 30003
	uiaNamePropertyID              = 30005
	uiaHasKeyboardFocusPropertyID  = 30008
	uiaIsEnabledPropertyID         = 30010
	uiaAutomationIDPropertyID      = 30011
	uiaClassNamePropertyID         = 30012
	uiaHelpTextPropertyID          = 30013
	uiaIsPasswordPropertyID        = 30019
	uiaIsOffscreenPropertyID       = 30022
	uiaIsValuePatternAvailableID   = 30043
	uiaValueIsReadOnlyPropertyID   = 30046
)

var uiaControlTypeRoles = map[int]string{
	uiaButtonControlTypeID:       "push button",
	uiaCalendarControlTypeID:     "calendar",
	uiaCheckBoxControlTypeID:     "check box",
	uiaComboBoxControlTypeID:     "combo box",
	uiaEditControlTypeID:         "entry",
	uiaHyperlinkControlTypeID:    "link",
	uiaImageControlTypeID:        "image",
	uiaListItemControlTypeID:     "list item",
	uiaListControlTypeID:         "list",
	uiaMenuControlTypeID:         "menu",
	uiaMenuBarControlTypeID:      "menu bar",
	uiaMenuItemControlTypeID:     "menu item",
	uiaProgressBarControlTypeID:  "progress bar",
	uiaRadioButtonControlTypeID:  "radio button",
	uiaScrollBarControlTypeID:    "scroll bar",
	uiaSliderControlTypeID:       "slider",
	uiaSpinnerControlTypeID:      "spin button",
	uiaStatusBarControlTypeID:    "status bar",
	uiaTabControlTypeID:          "page tab list",
	uiaTabItemControlTypeID:      "page tab",
	uiaTextControlTypeID:         "text",
	uiaToolBarControlTypeID:      "tool bar",
	uiaToolTipControlTypeID:      "tool tip",
	uiaTreeControlTypeID:         "tree",
	uiaTreeItemControlTypeID:     "tree item",
	uiaCustomControlTypeID:       "custom",
	uiaGroupControlTypeID:        "group",
	uiaThumbControlTypeID:        "thumb",
	uiaDataGridControlTypeID:     "data grid",
	uiaDataItemControlTypeID:     "data item",
	uiaDocumentControlTypeID:     "document",
	uiaSplitButtonControlTypeID:  "split button",
	uiaWindowControlTypeID:       "window",
	uiaPaneControlTypeID:         "panel",
	uiaHeaderControlTypeID:       "header",
	uiaHeaderItemControlTypeID:   "header item",
	uiaTableControlTypeID:        "table",
	uiaTitleBarControlTypeID:     "title bar",
	uiaSeparatorControlTypeID:    "separator",
	uiaSemanticZoomControlTypeID: "semantic zoom",
	uiaAppBarControlTypeID:       "app bar",
}

// uiaRoleForControlType maps a UI Automation ControlType identifier to a stable semantic role. Unknown or
// unsupported identifiers fail closed to the non-interactive custom role.
func uiaRoleForControlType(id int) string {
	if role, ok := uiaControlTypeRoles[id]; ok {
		return role
	}
	return "custom"
}

var uiaInteractiveRoles = map[string]bool{
	"push button":   true,
	"check box":     true,
	"radio button":  true,
	"combo box":     true,
	"entry":         true,
	"password text": true,
	"link":          true,
	"list item":     true,
	"menu item":     true,
	"page tab":      true,
	"slider":        true,
	"spin button":   true,
	"scroll bar":    true,
	"text":          true,
	"tree item":     true,
	"data item":     true,
	"split button":  true,
}

func uiaRoleInteractive(role string) bool {
	return uiaInteractiveRoles[strings.ToLower(strings.TrimSpace(role))]
}

// uiaControlTypeSupportsValue reports whether a UI Automation control type can expose an editable ValuePattern.
// Text and document controls are intentionally excluded: they may be readable but are not settable value controls.
func uiaControlTypeSupportsValue(id int) bool {
	switch id {
	case uiaEditControlTypeID, uiaComboBoxControlTypeID, uiaSpinnerControlTypeID:
		return true
	default:
		return false
	}
}

// rawNode is one accessibility node from a platform tree source. Value is the node's text content when a source
// exposes it; it is never emitted into PersonaControlElement and is cleared from every field derived for secure
// nodes and secure subtrees.
type rawNode struct {
	Role        string
	Name        string
	Description string
	Identifier  string
	Value       string
	Enabled     bool
	Focused     bool
	Secure      bool
	Settable    bool
	X           int
	Y           int
	Width       int
	Height      int
	Path        string
	Children    []rawNode
}

// treeSnapshot is the accessibility tree source's answer for one target window or application.
type treeSnapshot struct {
	App      string
	PID      int
	WindowID int
	Window   *proto.PersonaControlWindow
	Roots    []rawNode
}

// normalizeRole trims and lowercases a role and bounds it at a UTF-8 boundary before hashing or emitting it.
func normalizeRole(role string) string {
	return clipText(strings.ToLower(strings.TrimSpace(role)), treeMaxRoleBytes)
}

// roleHasPassword inspects the raw, unbounded role so a password token past the 64-byte wire cap still forces
// redaction.
func roleHasPassword(role string) bool {
	lower := strings.ToLower(role)
	if strings.Contains(lower, "password") || strings.Contains(lower, "passwd") {
		return true
	}
	tokens := strings.FieldsFunc(lower, func(r rune) bool {
		switch r {
		case ' ', '\t', '\n', '\r', '_', '-', '.', '/', ':':
			return true
		default:
			return false
		}
	})
	for _, token := range tokens {
		switch token {
		case "secret", "pin", "pinentry":
			return true
		}
	}
	return false
}

// clipText normalizes whitespace and bounds text to maxBytes at a UTF-8 rune boundary.
func clipText(s string, maxBytes int) string {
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

func clampCoordinate(v int) int {
	if v > treeCoordinateCap {
		return treeCoordinateCap
	}
	if v < -treeCoordinateCap {
		return -treeCoordinateCap
	}
	return v
}

func clampFloat(v, minVal, maxVal float64) float64 {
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

func sanitizeWindow(w *proto.PersonaControlWindow) *proto.PersonaControlWindow {
	if w == nil {
		return nil
	}
	return &proto.PersonaControlWindow{
		X:      clampFloat(w.X, -1000000, 1000000),
		Y:      clampFloat(w.Y, -1000000, 1000000),
		Width:  clampFloat(w.Width, 0, 1000000),
		Height: clampFloat(w.Height, 0, 1000000),
		Scale:  clampFloat(w.Scale, 1, 100),
	}
}

func treeRefBase(role, identifier, title, path string, secure bool) string {
	anchor := ""
	switch {
	case secure:
		anchor = identifier
	case identifier != "":
		anchor = identifier
	default:
		anchor = title
	}
	return strings.Join([]string{role, anchor, path}, "\x1f")
}

func treeBaseRef(base string) string {
	sum := sha256.Sum256([]byte(base))
	return "e_" + hex.EncodeToString(sum[:treeRefHashBytes])
}

type treeBuilder struct {
	elements []proto.PersonaControlElement
	usedBase map[string]int
}

// buildSemanticTree converts a snapshot into bounded PersonaControlElement values. Traversal is pre-order and
// deterministic; duplicate anchors are disambiguated in order with _2, _3, ... suffixes.
func buildSemanticTree(snapshot treeSnapshot) ([]proto.PersonaControlElement, string) {
	b := treeBuilder{usedBase: make(map[string]int, treeMaxElements)}
	for i := range snapshot.Roots {
		if len(b.elements) >= treeMaxElements {
			break
		}
		b.build(snapshot.Roots[i], "", false)
	}
	rootRef := ""
	if len(b.elements) > 0 {
		rootRef = b.elements[0].Ref
	}
	return b.elements, rootRef
}

func (b *treeBuilder) build(node rawNode, parentPath string, secureAncestor bool) []string {
	if len(b.elements) >= treeMaxElements {
		return nil
	}
	roleRaw := node.Role
	role := normalizeRole(roleRaw)
	secureSelf := node.Secure || roleHasPassword(roleRaw)
	secure := secureAncestor || secureSelf

	segmentRole := role
	if segmentRole == "" {
		segmentRole = "node"
	}
	path := node.Path
	if path == "" {
		if parentPath == "" {
			path = segmentRole
		} else {
			path = parentPath + "/" + segmentRole
		}
	}
	path = clipText(path, treeMaxPathBytes)

	if role == "" {
		var refs []string
		for i := range node.Children {
			if len(b.elements) >= treeMaxElements {
				break
			}
			refs = append(refs, b.build(node.Children[i], path, secure)...)
		}
		return refs
	}

	identifier := ""
	title := ""
	help := ""
	if !secureAncestor {
		identifier = clipText(node.Identifier, treeMaxTextBytes)
		title = clipText(node.Name, treeMaxTextBytes)
		if !secureSelf {
			help = clipText(node.Description, treeMaxTextBytes)
		}
	}
	if secureSelf && node.Value != "" {
		if title != "" && strings.Contains(title, node.Value) {
			title = ""
		}
		if identifier != "" && strings.Contains(identifier, node.Value) {
			identifier = ""
		}
	}

	base := treeBaseRef(treeRefBase(role, identifier, title, path, secure))
	n := b.usedBase[base] + 1
	b.usedBase[base] = n
	ref := base
	if n > 1 {
		ref = base + "_" + strconv.Itoa(n)
	}

	element := proto.PersonaControlElement{
		Ref:        ref,
		Role:       proto.ControlBatchElementRole(role),
		Title:      title,
		Identifier: identifier,
		Help:       help,
		Enabled:    node.Enabled,
		Focused:    node.Focused,
		Secure:     secure,
		Settable:   node.Settable && !secure,
		X:          clampCoordinate(node.X),
		Y:          clampCoordinate(node.Y),
		Width:      clampCoordinate(node.Width),
		Height:     clampCoordinate(node.Height),
	}
	idx := len(b.elements)
	b.elements = append(b.elements, element)

	var childRefs []string
	for i := range node.Children {
		if len(b.elements) >= treeMaxElements {
			break
		}
		childRefs = append(childRefs, b.build(node.Children[i], path, secure)...)
	}
	if len(childRefs) > 0 {
		b.elements[idx].Children = childRefs
	}
	return []string{ref}
}

func elementFingerprint(el proto.PersonaControlElement) string {
	type fingerprint struct {
		Role       proto.ControlBatchElementRole
		Title      string
		Identifier string
		Help       string
		Enabled    bool
		Focused    bool
		Secure     bool
		Settable   bool
		X          int
		Y          int
		Width      int
		Height     int
		Children   []string
	}
	raw, _ := json.Marshal(fingerprint{
		Role:       el.Role,
		Title:      el.Title,
		Identifier: el.Identifier,
		Help:       el.Help,
		Enabled:    el.Enabled,
		Focused:    el.Focused,
		Secure:     el.Secure,
		Settable:   el.Settable,
		X:          el.X,
		Y:          el.Y,
		Width:      el.Width,
		Height:     el.Height,
		Children:   el.Children,
	})
	return string(raw)
}

type treeHistoryEntry struct {
	revision     int64
	fingerprints map[string]string
	order        []string
}

// treeTracker keeps bounded per-target snapshot history and assigns a strictly monotonic revision to every snapshot.
// The counter is global across keys and survives Reset so tree_revision never moves backwards.
type treeTracker struct {
	mu           sync.Mutex
	max          int
	nextRevision int64
	entries      map[string]*treeHistoryEntry
	lru          []string
}

func newTreeTracker(maxEntries int) *treeTracker {
	if maxEntries <= 0 {
		maxEntries = treeMaxTrackedKey
	}
	return &treeTracker{max: maxEntries, entries: make(map[string]*treeHistoryEntry)}
}

func (t *treeTracker) touchLocked(key string) {
	for i, k := range t.lru {
		if k == key {
			t.lru = append(t.lru[:i], t.lru[i+1:]...)
			break
		}
	}
	t.lru = append(t.lru, key)
}

// Apply records one full snapshot for key and returns the new monotonic revision plus changed and removed refs.
func (t *treeTracker) Apply(key string, elements []proto.PersonaControlElement) (int64, []string, []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.nextRevision++
	revision := t.nextRevision
	prev := t.entries[key]

	fingerprints := make(map[string]string, len(elements))
	order := make([]string, 0, len(elements))
	var changed []string
	for _, el := range elements {
		if _, dup := fingerprints[el.Ref]; dup {
			continue
		}
		fp := elementFingerprint(el)
		fingerprints[el.Ref] = fp
		order = append(order, el.Ref)
		if prev == nil {
			changed = append(changed, el.Ref)
			continue
		}
		old, ok := prev.fingerprints[el.Ref]
		if !ok || old != fp {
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

	t.entries[key] = &treeHistoryEntry{revision: revision, fingerprints: fingerprints, order: order}
	t.touchLocked(key)
	for len(t.entries) > t.max && len(t.lru) > 0 {
		oldest := t.lru[0]
		t.lru = t.lru[1:]
		delete(t.entries, oldest)
	}
	return revision, changed, removed
}

// Reset clears tracked history without lowering the monotonic revision counter.
func (t *treeTracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entries = make(map[string]*treeHistoryEntry)
	t.lru = nil
}

// Revision returns the latest assigned revision.
func (t *treeTracker) Revision() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.nextRevision
}
