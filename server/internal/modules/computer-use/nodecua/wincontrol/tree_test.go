package wincontrol

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSemanticTreeDeterministicRefsAndSiblingSuffixes(t *testing.T) {
	snapshot := treeSnapshot{
		App: "Example",
		Roots: []rawNode{
			{Role: "push button", Name: "Save", Identifier: "save", Enabled: true, X: 1, Y: 2, Width: 80, Height: 24},
			{Role: "push button", Name: "Save", Identifier: "save", Enabled: true, X: 1, Y: 2, Width: 80, Height: 24},
			{Role: "push button", Name: "Save", Identifier: "save", Enabled: true, X: 1, Y: 2, Width: 80, Height: 24},
		},
	}
	first, rootRef := buildSemanticTree(snapshot)
	second, _ := buildSemanticTree(snapshot)
	if len(first) != 3 || rootRef != first[0].Ref {
		t.Fatalf("built %d elements rootRef=%q", len(first), rootRef)
	}
	if first[0].Ref == first[1].Ref || first[0].Ref == first[2].Ref || first[1].Ref == first[2].Ref {
		t.Fatalf("duplicate refs: %+v", first)
	}
	if !strings.HasPrefix(first[0].Ref, "e_") || len(first[0].Ref) != 2+2*treeRefHashBytes {
		t.Fatalf("base ref format = %q", first[0].Ref)
	}
	if first[1].Ref != first[0].Ref+"_2" || first[2].Ref != first[0].Ref+"_3" {
		t.Fatalf("sibling suffixes = %q %q %q", first[0].Ref, first[1].Ref, first[2].Ref)
	}
	for i := range first {
		if first[i].Ref != second[i].Ref || first[i].Title != second[i].Title || first[i].X != second[i].X {
			t.Fatalf("build not deterministic at %d: %+v vs %+v", i, first[i], second[i])
		}
	}
}

func TestSemanticTreeIdentifierStabilityAndClipping(t *testing.T) {
	base := rawNode{Role: "push button", Name: "Save", Identifier: "save-btn", Path: "toolbar/save"}
	el1, _ := buildSemanticTree(treeSnapshot{Roots: []rawNode{base}})
	renamed := base
	renamed.Name = "Save document"
	el2, _ := buildSemanticTree(treeSnapshot{Roots: []rawNode{renamed}})
	if el1[0].Ref != el2[0].Ref {
		t.Fatalf("identifier-backed ref changed after label edit: %q vs %q", el1[0].Ref, el2[0].Ref)
	}
	anonymous := rawNode{Role: "push button", Name: "Open", Path: "toolbar/open"}
	other := anonymous
	other.Name = "Close"
	a, _ := buildSemanticTree(treeSnapshot{Roots: []rawNode{anonymous}})
	b, _ := buildSemanticTree(treeSnapshot{Roots: []rawNode{other}})
	if a[0].Ref == b[0].Ref {
		t.Fatalf("anonymous ref must include label: %q", a[0].Ref)
	}

	// A multi-byte role clipped at 64 bytes stays valid UTF-8 and keeps its password security classification from
	// the raw unbounded value.
	longRole := "button " + strings.Repeat("x", 80) + " password"
	raw := rawNode{Role: longRole, Name: strings.Repeat("label-", 40), Description: strings.Repeat("help-", 40), Identifier: strings.Repeat("id-", 40), X: 9999999, Y: -9999999}
	els, _ := buildSemanticTree(treeSnapshot{Roots: []rawNode{raw}})
	el := els[0]
	if len(string(el.Role)) > treeMaxRoleBytes || !utf8.ValidString(string(el.Role)) {
		t.Fatalf("role = %q (%d bytes)", el.Role, len(string(el.Role)))
	}
	if !el.Secure {
		t.Fatalf("password token past role bound lost Secure: %+v", el)
	}
	if len(el.Title) > treeMaxTextBytes || len(el.Help) > treeMaxTextBytes || len(el.Identifier) > treeMaxTextBytes {
		t.Fatalf("text fields exceed cap: title=%d help=%d id=%d", len(el.Title), len(el.Help), len(el.Identifier))
	}
	if el.X != treeCoordinateCap || el.Y != -treeCoordinateCap {
		t.Fatalf("coordinates not clamped: %d %d", el.X, el.Y)
	}

	unicodeRaw := rawNode{Role: "push button " + strings.Repeat("\u00e9", 80), Name: strings.Repeat("\u4e2d", 80), Description: strings.Repeat("\u00e9", 80)}
	uEls, _ := buildSemanticTree(treeSnapshot{Roots: []rawNode{unicodeRaw}})
	uEl := uEls[0]
	if len(string(uEl.Role)) > treeMaxRoleBytes || !utf8.ValidString(string(uEl.Role)) {
		t.Fatalf("unicode role invalid: %q", uEl.Role)
	}
	if len(uEl.Title) > treeMaxTextBytes || !utf8.ValidString(uEl.Title) || len(uEl.Help) > treeMaxTextBytes || !utf8.ValidString(uEl.Help) {
		t.Fatalf("unicode text invalid: %+v", uEl)
	}
}

func TestSemanticTreeElementCapAndChildren(t *testing.T) {
	var children []rawNode
	for i := 0; i < 450; i++ {
		children = append(children, rawNode{Role: "push button", Name: "Button", Path: "btn"})
	}
	root := rawNode{Role: "window", Name: "Main", Children: children}
	els, rootRef := buildSemanticTree(treeSnapshot{Roots: []rawNode{root}})
	if len(els) != treeMaxElements {
		t.Fatalf("element count = %d, want cap %d", len(els), treeMaxElements)
	}
	if rootRef != els[0].Ref {
		t.Fatalf("rootRef = %q, want %q", rootRef, els[0].Ref)
	}
	if len(els[0].Children) != treeMaxElements-1 {
		t.Fatalf("root children = %d, want %d", len(els[0].Children), treeMaxElements-1)
	}
}

func TestSemanticTreeSecureRoleAndAncestorRedaction(t *testing.T) {
	secretValue := "s3cr3t-value"
	secretChild := "child-secret-text"
	root := rawNode{
		Role: "password text", Name: "Password", Identifier: "pw", Value: secretValue, Enabled: true, Secure: false,
		Children: []rawNode{
			{Role: "text", Name: secretChild, Description: secretChild + "-desc", Identifier: secretChild + "-id", Value: secretChild, Enabled: true},
			{Role: "label", Name: "inner label", Children: []rawNode{
				{Role: "text", Name: secretChild + "-deep", Value: secretChild + "-deep", Enabled: true},
			}},
		},
	}
	els, _ := buildSemanticTree(treeSnapshot{Roots: []rawNode{root}})
	if len(els) != 4 {
		t.Fatalf("elements = %d: %+v", len(els), els)
	}
	for _, el := range els {
		if !el.Secure {
			t.Fatalf("secure subtree element not marked secure: %+v", el)
		}
	}
	if els[0].Title != "Password" || els[0].Identifier != "pw" {
		t.Fatalf("password node label metadata = %+v", els[0])
	}
	for _, el := range els[1:] {
		if el.Title != "" || el.Help != "" || el.Identifier != "" {
			t.Fatalf("secure descendant leaked text fields: %+v", el)
		}
	}
	raw, err := json.Marshal(els)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{secretValue, secretChild, secretChild + "-desc", secretChild + "-id", secretChild + "-deep"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("secure redaction leaked %q in %s", secret, raw)
		}
	}

	// A secure node whose label embeds its value must clear the label too.
	embedded := rawNode{Role: "password text", Name: "Value: " + secretValue, Value: secretValue}
	embeddedEls, _ := buildSemanticTree(treeSnapshot{Roots: []rawNode{embedded}})
	raw, _ = json.Marshal(embeddedEls)
	if strings.Contains(string(raw), secretValue) {
		t.Fatalf("embedded password value leaked in label: %s", raw)
	}
}

func TestTreeTrackerMonotonicDirtyDiffAndBoundedLRU(t *testing.T) {
	tracker := newTreeTracker(2)
	el := func(ref, title string) proto.PersonaControlElement {
		return proto.PersonaControlElement{Ref: ref, Role: "push button", Title: title, Enabled: true}
	}
	rev1, changed, removed := tracker.Apply("k1", []proto.PersonaControlElement{el("e_a", "A"), el("e_b", "B")})
	if rev1 != 1 || len(changed) != 2 || len(removed) != 0 {
		t.Fatalf("first apply rev=%d changed=%v removed=%v", rev1, changed, removed)
	}
	rev2, changed, removed := tracker.Apply("k1", []proto.PersonaControlElement{el("e_a", "A"), el("e_b", "B")})
	if rev2 != 2 || len(changed) != 0 || len(removed) != 0 {
		t.Fatalf("unchanged apply rev=%d changed=%v removed=%v", rev2, changed, removed)
	}
	rev3, changed, removed := tracker.Apply("k1", []proto.PersonaControlElement{el("e_b", "B2"), el("e_c", "C")})
	if rev3 != 3 || strings.Join(changed, ",") != "e_b,e_c" || strings.Join(removed, ",") != "e_a" {
		t.Fatalf("dirty diff rev=%d changed=%v removed=%v", rev3, changed, removed)
	}
	rev4, _, _ := tracker.Apply("k2", []proto.PersonaControlElement{el("e_x", "X")})
	if rev4 != 4 {
		t.Fatalf("revision not globally monotonic: %d", rev4)
	}
	rev5, _, _ := tracker.Apply("k3", []proto.PersonaControlElement{el("e_y", "Y")})
	if rev5 != 5 {
		t.Fatalf("revision not monotonic after LRU: %d", rev5)
	}
	// k1 and k2 were evicted; k1 starts fresh but still gets a higher revision.
	rev6, changed, removed := tracker.Apply("k1", []proto.PersonaControlElement{el("e_a", "A")})
	if rev6 != 6 || len(changed) != 1 || len(removed) != 0 {
		t.Fatalf("evicted key apply rev=%d changed=%v removed=%v", rev6, changed, removed)
	}
	tracker.Reset()
	rev7, changed, _ := tracker.Apply("k1", []proto.PersonaControlElement{el("e_a", "A")})
	if rev7 != 7 || len(changed) != 1 {
		t.Fatalf("reset apply rev=%d changed=%v", rev7, changed)
	}
}

func TestRapidSemanticTreeRefDeterminismBoundsAndRedaction(t *testing.T) {
	roles := []string{"push button", "text", "password text", "button " + strings.Repeat("x", 80) + " password", "entry", "label", strings.Repeat("\u00e9", 100)}
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(0, 24).Draw(rt, "count")
		roots := make([]rawNode, 0, count)
		secrets := map[string]bool{}
		for i := 0; i < count; i++ {
			role := rapid.SampledFrom(roles).Draw(rt, "role")
			secureRoot := rapid.Bool().Draw(rt, "secure") || roleHasPassword(role)
			secret := "SECRET-" + rapid.StringMatching(`[a-zA-Z0-9]{6,12}`).Draw(rt, "secret")
			childSecret := "SECRET-CHILD-" + rapid.StringMatching(`[a-zA-Z0-9]{6,12}`).Draw(rt, "childsecret")
			name := rapid.SampledFrom([]string{"Save", "Open", strings.Repeat("\u4e2d", 50)}).Draw(rt, "name")
			desc := rapid.SampledFrom([]string{"", "hint"}).Draw(rt, "desc")
			ident := rapid.SampledFrom([]string{"", "id-1"}).Draw(rt, "ident")
			value := rapid.SampledFrom([]string{"", "plain"}).Draw(rt, "value")
			child := rawNode{Role: "text", Name: "child", Description: "child-desc", Identifier: "child-id", Value: "child-value", Enabled: true}
			if secureRoot {
				secrets[secret] = true
				secrets[childSecret] = true
				name = rapid.SampledFrom([]string{"Password", secret}).Draw(rt, "secname")
				value = secret
				desc = secret
				ident = rapid.SampledFrom([]string{"pw", ""}).Draw(rt, "secident")
				child = rawNode{Role: "text", Name: childSecret, Description: childSecret + "-d", Identifier: childSecret + "-i", Value: childSecret, Enabled: true}
			}
			node := rawNode{
				Role:        role,
				Name:        name,
				Description: desc,
				Identifier:  ident,
				Value:       value,
				Enabled:     rapid.Bool().Draw(rt, "enabled"),
				Focused:     rapid.Bool().Draw(rt, "focused"),
				Secure:      secureRoot,
				X:           rapid.IntRange(-200000, 200000).Draw(rt, "x"),
				Y:           rapid.IntRange(-200000, 200000).Draw(rt, "y"),
				Width:       rapid.IntRange(-10, 200000).Draw(rt, "w"),
				Height:      rapid.IntRange(-10, 200000).Draw(rt, "h"),
			}
			node.Children = []rawNode{child}
			roots = append(roots, node)
		}
		snapshot := treeSnapshot{Roots: roots}
		first, rootRef := buildSemanticTree(snapshot)
		second, _ := buildSemanticTree(snapshot)
		if len(first) > treeMaxElements {
			rt.Fatalf("elements %d exceed cap", len(first))
		}
		if len(first) != len(second) {
			rt.Fatalf("nondeterministic length %d vs %d", len(first), len(second))
		}
		seen := map[string]bool{}
		for i := range first {
			el := first[i]
			if el.Ref != second[i].Ref || el.Title != second[i].Title || el.Identifier != second[i].Identifier || el.Secure != second[i].Secure {
				rt.Fatalf("nondeterministic element %d", i)
			}
			if seen[el.Ref] {
				rt.Fatalf("duplicate ref %q", el.Ref)
			}
			seen[el.Ref] = true
			if !strings.HasPrefix(el.Ref, "e_") || len(el.Ref) < 2+2*treeRefHashBytes {
				rt.Fatalf("bad ref %q", el.Ref)
			}
			if len(string(el.Role)) > treeMaxRoleBytes || !utf8.ValidString(string(el.Role)) {
				rt.Fatalf("role exceeds cap or invalid utf8: %q", el.Role)
			}
			if len(el.Title) > treeMaxTextBytes || len(el.Help) > treeMaxTextBytes || len(el.Identifier) > treeMaxTextBytes {
				rt.Fatalf("text field exceeds cap: %+v", el)
			}
			if !utf8.ValidString(el.Title) || !utf8.ValidString(el.Help) || !utf8.ValidString(el.Identifier) {
				rt.Fatalf("text field invalid utf8: %+v", el)
			}
			if el.X > treeCoordinateCap || el.X < -treeCoordinateCap || el.Width > treeCoordinateCap || el.Width < -treeCoordinateCap {
				rt.Fatalf("coordinate not clamped: %+v", el)
			}
		}
		if len(first) > 0 && rootRef != first[0].Ref {
			rt.Fatalf("rootRef %q != first ref %q", rootRef, first[0].Ref)
		}
		raw, err := json.Marshal(first)
		if err != nil {
			rt.Fatal(err)
		}
		for secret := range secrets {
			if strings.Contains(string(raw), secret) {
				rt.Fatalf("semantic tree leaked secret %q", secret)
			}
		}
	})
}

func TestRapidSecureAncestorRedaction(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		secret := "TOPSECRET-" + rapid.StringMatching(`[a-zA-Z0-9]{8,16}`).Draw(rt, "secret")
		depth := rapid.IntRange(1, 4).Draw(rt, "depth")
		var build func(level int) rawNode
		build = func(level int) rawNode {
			node := rawNode{
				Role:        rapid.SampledFrom([]string{"text", "label", "panel", "entry"}).Draw(rt, "role"),
				Name:        secret + "-name",
				Description: secret + "-desc",
				Identifier:  secret + "-id",
				Value:       secret + "-value",
				Enabled:     true,
			}
			if level < depth {
				node.Children = []rawNode{build(level + 1)}
			}
			return node
		}
		root := build(0)
		root.Role = rapid.SampledFrom([]string{"password text", "password", "secret"}).Draw(rt, "rootrole")
		root.Name = "Password"
		root.Description = ""
		root.Identifier = ""
		root.Value = secret + "-root"
		els, _ := buildSemanticTree(treeSnapshot{Roots: []rawNode{root}})
		if len(els) == 0 {
			rt.Fatal("no elements built")
		}
		for _, el := range els {
			if !el.Secure {
				rt.Fatalf("secure ancestor subtree element not secure: %+v", el)
			}
		}
		raw, err := json.Marshal(els)
		if err != nil {
			rt.Fatal(err)
		}
		if strings.Contains(string(raw), secret) {
			rt.Fatalf("secure ancestor leaked %q: %s", secret, raw)
		}
	})
}

func TestUIAControlTypeIDsAndPasswordProperty(t *testing.T) {
	ids := map[int]int{
		uiaButtonControlTypeID:       50000,
		uiaCalendarControlTypeID:     50001,
		uiaCheckBoxControlTypeID:     50002,
		uiaComboBoxControlTypeID:     50003,
		uiaEditControlTypeID:         50004,
		uiaHyperlinkControlTypeID:    50005,
		uiaImageControlTypeID:        50006,
		uiaListItemControlTypeID:     50007,
		uiaListControlTypeID:         50008,
		uiaMenuControlTypeID:         50009,
		uiaMenuBarControlTypeID:      50010,
		uiaMenuItemControlTypeID:     50011,
		uiaProgressBarControlTypeID:  50012,
		uiaRadioButtonControlTypeID:  50013,
		uiaScrollBarControlTypeID:    50014,
		uiaSliderControlTypeID:       50015,
		uiaSpinnerControlTypeID:      50016,
		uiaStatusBarControlTypeID:    50017,
		uiaTabControlTypeID:          50018,
		uiaTabItemControlTypeID:      50019,
		uiaTextControlTypeID:         50020,
		uiaToolBarControlTypeID:      50021,
		uiaToolTipControlTypeID:      50022,
		uiaTreeControlTypeID:         50023,
		uiaTreeItemControlTypeID:     50024,
		uiaCustomControlTypeID:       50025,
		uiaGroupControlTypeID:        50026,
		uiaThumbControlTypeID:        50027,
		uiaDataGridControlTypeID:     50028,
		uiaDataItemControlTypeID:     50029,
		uiaDocumentControlTypeID:     50030,
		uiaSplitButtonControlTypeID:  50031,
		uiaWindowControlTypeID:       50032,
		uiaPaneControlTypeID:         50033,
		uiaHeaderControlTypeID:       50034,
		uiaHeaderItemControlTypeID:   50035,
		uiaTableControlTypeID:        50036,
		uiaTitleBarControlTypeID:     50037,
		uiaSeparatorControlTypeID:    50038,
		uiaSemanticZoomControlTypeID: 50039,
		uiaAppBarControlTypeID:       50040,
	}
	for got, want := range ids {
		if got != want {
			t.Fatalf("UI Automation control type id = %d, want %d", got, want)
		}
	}
	if uiaIsPasswordPropertyID != 30019 {
		t.Fatalf("UIA_IsPasswordPropertyId = %d, want 30019", uiaIsPasswordPropertyID)
	}
	for _, tc := range []struct {
		propertyID uint32
		want       uint32
	}{
		{uiaBoundingRectanglePropertyID, 30001},
		{uiaProcessIDPropertyID, 30002},
		{uiaControlTypePropertyID, 30003},
		{uiaNamePropertyID, 30005},
		{uiaHasKeyboardFocusPropertyID, 30008},
		{uiaIsEnabledPropertyID, 30010},
		{uiaAutomationIDPropertyID, 30011},
		{uiaClassNamePropertyID, 30012},
		{uiaHelpTextPropertyID, 30013},
		{uiaIsPasswordPropertyID, 30019},
		{uiaIsOffscreenPropertyID, 30022},
		{uiaIsValuePatternAvailableID, 30043},
		{uiaValueIsReadOnlyPropertyID, 30046},
	} {
		if tc.propertyID != tc.want {
			t.Fatalf("UI Automation property id = %d, want %d", tc.propertyID, tc.want)
		}
	}
	// Every documented ControlType identifier from 50000 through 50041 must map to a non-empty role, with the
	// undefined identifier 50041 failing closed to custom.
	for id := 50000; id <= 50041; id++ {
		if role := uiaRoleForControlType(id); role == "" {
			t.Fatalf("control type %d mapped to an empty role", id)
		}
	}
	for _, tc := range []struct {
		id   int
		role string
	}{
		{uiaButtonControlTypeID, "push button"},
		{uiaEditControlTypeID, "entry"},
		{uiaTextControlTypeID, "text"},
		{uiaTreeItemControlTypeID, "tree item"},
		{uiaSplitButtonControlTypeID, "split button"},
		{uiaAppBarControlTypeID, "app bar"},
		{50041, "custom"},
		{0, "custom"},
		{49999, "custom"},
		{50042, "custom"},
	} {
		if got := uiaRoleForControlType(tc.id); got != tc.role {
			t.Fatalf("uiaRoleForControlType(%d) = %q, want %q", tc.id, got, tc.role)
		}
	}
	if !uiaRoleInteractive("push button") || !uiaRoleInteractive("password text") || uiaRoleInteractive("window") {
		t.Fatal("interactive role classification mismatch")
	}
	if !uiaControlTypeSupportsValue(uiaEditControlTypeID) || !uiaControlTypeSupportsValue(uiaComboBoxControlTypeID) ||
		!uiaControlTypeSupportsValue(uiaSpinnerControlTypeID) {
		t.Fatal("editable UIA control types not classified as value-capable")
	}
	for _, id := range []int{uiaTextControlTypeID, uiaDocumentControlTypeID, uiaButtonControlTypeID} {
		if uiaControlTypeSupportsValue(id) {
			t.Fatalf("non-editable UIA control type %d classified as value-capable", id)
		}
	}
	els, _ := buildSemanticTree(treeSnapshot{Roots: []rawNode{
		{Role: "entry", Name: "Name", Identifier: "name", Enabled: true, Settable: true},
		{Role: "text", Name: "Read only", Identifier: "ro", Enabled: true},
		{Role: "entry", Name: "Password", Identifier: "pw", Secure: true, Settable: true},
	}})
	if len(els) != 3 || !els[0].Settable || els[1].Settable || els[2].Settable {
		t.Fatalf("settable propagation = %+v", els)
	}
}
