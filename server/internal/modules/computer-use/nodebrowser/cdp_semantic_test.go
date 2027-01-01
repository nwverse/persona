package nodebrowser

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dop251/goja"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

var cdpSemanticRefPattern = regexp.MustCompile(`^e_[0-9a-f]{8}(_[0-9]+)?$`)

func cdpTestRawElement(n int, role, title, ident, path string) cdpSemanticRawElement {
	return cdpSemanticRawElement{
		RefIndex:   n,
		Role:       role,
		Title:      title,
		Identifier: ident,
		Enabled:    true,
		X:          10,
		Y:          20,
		Width:      30,
		Height:     40,
		Path:       path,
	}
}

func cdpTestRawSpecs(specs []cdpSemanticRawElement) cdpSemanticRaw {
	return cdpSemanticRaw{
		Elements: specs,
		Window:   &cdpSemanticRawWindow{X: 4, Y: 8, Width: 1280, Height: 800, Scale: 2},
	}
}

func cdpTestRefs(elements []proto.PersonaControlElement) []string {
	refs := make([]string, len(elements))
	for i, el := range elements {
		refs[i] = el.Ref
	}
	return refs
}

func cdpTestTreeElements(raw cdpSemanticRaw) ([]proto.PersonaControlElement, map[string]int) {
	return cdpBuildSemanticElements(raw)
}

func TestCDPSemanticRefsStableDeterministicAndMapped(t *testing.T) {
	base := []cdpSemanticRawElement{
		cdpTestRawElement(1, "button", "Save", "save", "body:1/button:1#save"),
		cdpTestRawElement(2, "link", "Docs", "", "body:1/a:1"),
		cdpTestRawElement(3, "textbox", "Email", "email", "body:1/input:1#email"),
	}
	rawA := cdpTestRawSpecs(base)
	rawAShuffledNumeric := cdpTestRawSpecs([]cdpSemanticRawElement{
		{RefIndex: 41, Role: base[0].Role, Title: base[0].Title, Identifier: base[0].Identifier, Enabled: true, X: 10, Y: 20, Width: 30, Height: 40, Path: base[0].Path},
		{RefIndex: 42, Role: base[1].Role, Title: base[1].Title, Identifier: base[1].Identifier, Enabled: true, X: 10, Y: 20, Width: 30, Height: 40, Path: base[1].Path},
		{RefIndex: 43, Role: base[2].Role, Title: base[2].Title, Identifier: base[2].Identifier, Enabled: true, X: 10, Y: 20, Width: 30, Height: 40, Path: base[2].Path},
	})
	first, firstMap := cdpTestTreeElements(rawA)
	second, secondMap := cdpTestTreeElements(rawA)
	renumbered, renumberedMap := cdpTestTreeElements(rawAShuffledNumeric)
	if got, want := cdpTestRefs(first), cdpTestRefs(second); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("refs not stable across identical re-snapshots: %v vs %v", got, want)
	}
	if got, want := cdpTestRefs(first), cdpTestRefs(renumbered); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("refs must not depend on ephemeral numeric indices: %v vs %v", got, want)
	}
	if len(firstMap) != len(first) || len(secondMap) != len(second) || len(renumberedMap) != len(renumbered) {
		t.Fatalf("ref maps incomplete: %v %v %v", firstMap, secondMap, renumberedMap)
	}
	seen := map[string]bool{}
	for _, el := range first {
		if !cdpSemanticRefPattern.MatchString(el.Ref) {
			t.Fatalf("ref %q does not match e_<short-hash>", el.Ref)
		}
		if seen[el.Ref] {
			t.Fatalf("duplicate ref %q", el.Ref)
		}
		seen[el.Ref] = true
		if !el.Enabled || el.X != 10 || el.Y != 20 || el.Width != 30 || el.Height != 40 {
			t.Fatalf("mapped fields wrong for %+v", el)
		}
	}
	if firstMap[first[0].Ref] != 1 || firstMap[first[1].Ref] != 2 || firstMap[first[2].Ref] != 3 {
		t.Fatalf("refToIndex = %v", firstMap)
	}
	if renumberedMap[renumbered[0].Ref] != 41 {
		t.Fatalf("renumbered refToIndex = %v", renumberedMap)
	}

	// Duplicate siblings with identical anchors are disambiguated deterministically with a numeric suffix.
	dupes := cdpTestRawSpecs([]cdpSemanticRawElement{
		cdpTestRawElement(1, "button", "Add to cart", "", "body:1/button:1"),
		cdpTestRawElement(2, "button", "Add to cart", "", "body:1/button:1"),
		cdpTestRawElement(3, "button", "Add to cart", "", "body:1/button:1"),
	})
	dupElems, _ := cdpTestTreeElements(dupes)
	if len(dupElems) != 3 {
		t.Fatalf("duplicate elements length = %d", len(dupElems))
	}
	baseRef := strings.Split(dupElems[0].Ref, "_")[0] + "_" + strings.Split(dupElems[0].Ref, "_")[1]
	if dupElems[0].Ref != baseRef || dupElems[1].Ref != baseRef+"_2" || dupElems[2].Ref != baseRef+"_3" {
		t.Fatalf("duplicate refs = %q %q %q, want %s, %s_2, %s_3", dupElems[0].Ref, dupElems[1].Ref, dupElems[2].Ref, baseRef, baseRef, baseRef)
	}
	dupAgain, _ := cdpTestTreeElements(dupes)
	if got, want := cdpTestRefs(dupElems), cdpTestRefs(dupAgain); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("duplicate disambiguation not deterministic: %v vs %v", got, want)
	}

	// Same label but distinct DOM paths are distinct anchors (no suffix needed).
	siblings := cdpTestRawSpecs([]cdpSemanticRawElement{
		cdpTestRawElement(1, "button", "Delete", "", "body:1/li:nth-child(1)/button:1"),
		cdpTestRawElement(2, "button", "Delete", "", "body:1/li:nth-child(2)/button:1"),
	})
	siblingElems, _ := cdpTestTreeElements(siblings)
	if siblingElems[0].Ref == siblingElems[1].Ref {
		t.Fatalf("distinct DOM paths collided: %q", siblingElems[0].Ref)
	}
	if strings.Contains(siblingElems[1].Ref, "_") && strings.Count(siblingElems[1].Ref, "_") > 1 {
		t.Fatalf("distinct siblings must not use collision suffix: %q", siblingElems[1].Ref)
	}

	// Role/label/identifier/path each contribute to the anchor; identified elements keep their ref when the label
	// changes, while anonymous elements include their accessible label.
	variants := []cdpSemanticRawElement{
		cdpTestRawElement(1, "button", "Submit", "", "body:1/button:1"),
		cdpTestRawElement(1, "link", "Submit", "", "body:1/button:1"),
		cdpTestRawElement(1, "button", "Send", "", "body:1/button:1"),
		cdpTestRawElement(1, "button", "Submit", "submit", "body:1/button:1"),
		cdpTestRawElement(1, "button", "Submit", "send", "body:1/button:1"),
		cdpTestRawElement(1, "button", "Submit", "", "body:1/button:2"),
	}
	last := ""
	for _, v := range variants {
		els, _ := cdpTestTreeElements(cdpTestRawSpecs([]cdpSemanticRawElement{v}))
		if len(els) != 1 {
			t.Fatalf("variant produced %d elements", len(els))
		}
		if els[0].Ref == last {
			t.Fatalf("anchor variant collided with previous ref %q", els[0].Ref)
		}
		last = els[0].Ref
	}
	identified := cdpTestRawElement(1, "button", "Save", "save", "body:1/button:1#save")
	renamed := identified
	renamed.Title = "Save changes"
	a, _ := cdpTestTreeElements(cdpTestRawSpecs([]cdpSemanticRawElement{identified}))
	b, _ := cdpTestTreeElements(cdpTestRawSpecs([]cdpSemanticRawElement{renamed}))
	if a[0].Ref != b[0].Ref {
		t.Fatalf("identified element ref changed with label: %q vs %q", a[0].Ref, b[0].Ref)
	}
	anonymous := cdpTestRawElement(1, "button", "Save", "", "body:1/button:1")
	anonymousRenamed := anonymous
	anonymousRenamed.Title = "Save changes"
	c, _ := cdpTestTreeElements(cdpTestRawSpecs([]cdpSemanticRawElement{anonymous}))
	d, _ := cdpTestTreeElements(cdpTestRawSpecs([]cdpSemanticRawElement{anonymousRenamed}))
	if c[0].Ref == d[0].Ref {
		t.Fatalf("anonymous element label change kept ref %q", c[0].Ref)
	}
}

func TestCDPSemanticElementMappingAndCaps(t *testing.T) {
	raw := cdpTestRawSpecs([]cdpSemanticRawElement{
		{
			RefIndex: 1, Role: "password", Title: "Password", Identifier: "pw", Help: "hint",
			Enabled: true, Focused: true, Secure: true, X: 1.4, Y: 2.6, Width: -3, Height: 4.5,
			Path: "body:1/input:1#pw",
		},
		{
			RefIndex: 2, Role: "password", Title: strings.Repeat("a", 500), Identifier: strings.Repeat("b", 500),
			Help: strings.Repeat("c", 500), Enabled: false, X: 200000, Y: -200000, Width: 9999999, Height: 0,
			Path: strings.Repeat("d", 700),
		},
	})
	elems, _ := cdpTestTreeElements(raw)
	if len(elems) != 2 {
		t.Fatalf("elements len = %d", len(elems))
	}
	if !elems[0].Secure || !elems[0].Focused || !elems[0].Enabled {
		t.Fatalf("first element flags = %+v", elems[0])
	}
	if elems[0].X != 1 || elems[0].Y != 3 || elems[0].Width != -3 || elems[0].Height != 5 {
		t.Fatalf("first element geometry = %+v", elems[0])
	}
	if !elems[1].Secure {
		t.Fatalf("password role must force Secure even when raw Secure is false")
	}
	if elems[1].Enabled {
		t.Fatalf("disabled element mapped enabled true")
	}
	if len(elems[1].Title) > cdpSemanticMaxTextBytes || len(elems[1].Identifier) > cdpSemanticMaxTextBytes || len(elems[1].Help) > cdpSemanticMaxTextBytes {
		t.Fatalf("text fields not bounded: %d %d %d", len(elems[1].Title), len(elems[1].Identifier), len(elems[1].Help))
	}
	if elems[1].X != cdpSemanticCoordinateCap || elems[1].Y != -cdpSemanticCoordinateCap {
		t.Fatalf("coordinates not clamped: %d %d", elems[1].X, elems[1].Y)
	}

	// Empty roles are skipped and the element list is bounded.
	emptyElems, _ := cdpTestTreeElements(cdpTestRawSpecs([]cdpSemanticRawElement{cdpTestRawElement(1, "", "ignored", "", "body:1/div:1")}))
	if len(emptyElems) != 0 {
		t.Fatalf("empty role element was not skipped: %+v", emptyElems)
	}
	many := make([]cdpSemanticRawElement, 0, cdpSemanticMaxElements+24)
	for i := 0; i < cdpSemanticMaxElements+24; i++ {
		many = append(many, cdpTestRawElement(i+1, "button", fmt.Sprintf("B%d", i), "", fmt.Sprintf("body:1/button:%d", i+1)))
	}
	elems, _ = cdpTestTreeElements(cdpTestRawSpecs(many))
	if len(elems) != cdpSemanticMaxElements {
		t.Fatalf("element count = %d, want cap %d", len(elems), cdpSemanticMaxElements)
	}
	if elems[0].Role != "button" {
		t.Fatalf("first bounded element wrong: %+v", elems[0])
	}

	win := cdpSemanticWindow(&cdpSemanticRawWindow{X: -5, Y: 7, Width: 0, Height: -1, Scale: 0})
	if win == nil || win.X != -5 || win.Y != 7 || win.Width != 0 || win.Height != 0 || win.Scale != 1 {
		t.Fatalf("window sanitization = %+v", win)
	}
	win = cdpSemanticWindow(&cdpSemanticRawWindow{X: 10, Y: 20, Width: 1280, Height: 800, Scale: 2})
	if win == nil || *win != (proto.PersonaControlWindow{X: 10, Y: 20, Width: 1280, Height: 800, Scale: 2}) {
		t.Fatalf("window mapping = %+v", win)
	}
	if cdpSemanticWindow(nil) != nil {
		t.Fatal("nil window must stay nil")
	}
}

func TestCDPSemanticRoleIsBoundedBeforeHashAndWire(t *testing.T) {
	cases := []struct {
		name string
		role string
	}{
		{"ascii multi kilobyte", "button " + strings.Repeat("x", 4096)},
		{"multibyte boundary", "button " + strings.Repeat("\u00e9", 4096)},
		{"emoji rune boundary", "button " + strings.Repeat("\U0001f600", 4096)},
		{"token list with password", "button password " + strings.Repeat("y", 4096)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := cdpSemanticRaw{Elements: []cdpSemanticRawElement{{
				RefIndex: 1, Role: tc.role, Title: "Label", Identifier: "id-1",
				Enabled: true, Path: "body:1/button:1#id-1",
			}}}
			elems, _ := cdpBuildSemanticElements(raw)
			if len(elems) != 1 {
				t.Fatalf("elements = %d, want 1", len(elems))
			}
			el := elems[0]
			if len(el.Role) > cdpSemanticMaxRoleBytes {
				t.Fatalf("wire role bytes = %d, cap %d", len(el.Role), cdpSemanticMaxRoleBytes)
			}
			if !utf8.ValidString(string(el.Role)) {
				t.Fatalf("role is not valid UTF-8: %q", el.Role)
			}
			if n := utf8.RuneCountInString(string(el.Role)); n > cdpSemanticMaxRoleBytes {
				t.Fatalf("wire role runes = %d, cap %d", n, cdpSemanticMaxRoleBytes)
			}
			// The ref anchor must hash only the bounded role.
			base := cdpSemanticRefBase(raw.Elements[0])
			rolePart, _, _ := strings.Cut(base, "\x1f")
			if len(rolePart) > cdpSemanticMaxRoleBytes {
				t.Fatalf("hashed role bytes = %d, cap %d", len(rolePart), cdpSemanticMaxRoleBytes)
			}
			// The fingerprint copies the same bounded role.
			fp := cdpSemanticElementFingerprint(el)
			var fpFields struct {
				Role string `json:"Role"`
			}
			if err := json.Unmarshal([]byte(fp), &fpFields); err != nil {
				t.Fatalf("fingerprint unmarshal: %v", err)
			}
			if fpFields.Role != string(el.Role) {
				t.Fatalf("fingerprint role %q != wire role %q", fpFields.Role, el.Role)
			}
			if len(fp) > 2048 {
				t.Fatalf("fingerprint length %d still inflated by role", len(fp))
			}
			// Security detection must inspect the raw role before truncation.
			if strings.Contains(tc.role, "password") && !el.Secure {
				t.Fatalf("password token in raw role was lost after bounding: %+v", el)
			}
		})
	}

	// Standard and short token-list roles are preserved exactly after normalization.
	raw := cdpSemanticRaw{Elements: []cdpSemanticRawElement{
		{RefIndex: 1, Role: "BUTTON", Title: "A", Path: "p1"},
		{RefIndex: 2, Role: " button  password ", Title: "B", Path: "p2"},
	}}
	elems, _ := cdpBuildSemanticElements(raw)
	if elems[0].Role != "button" {
		t.Fatalf("standard role = %q, want button", elems[0].Role)
	}
	if elems[1].Role != "button password" || !elems[1].Secure {
		t.Fatalf("token-list role = %q secure=%v, want %q secure=true", elems[1].Role, elems[1].Secure, "button password")
	}
}

// TestCDPSemanticRolePasswordTokenAfterBound proves secure-role detection scans the raw, unbounded role attribute
// even when the password token lies past the 64-byte wire/hash cap. The emitted Role must be bounded and omit the
// token, while Secure stays true.
func TestCDPSemanticRolePasswordTokenAfterBound(t *testing.T) {
	// 87 bytes of prefix precede the password token, well past the 64-byte normalization cap.
	rawRole := "button " + strings.Repeat("x", 80) + " password"
	if !strings.Contains(rawRole, " password") {
		t.Fatal("test fixture must place a password token after the bounded prefix")
	}
	raw := cdpSemanticRaw{Elements: []cdpSemanticRawElement{{
		RefIndex: 1, Role: rawRole, Title: "Label", Identifier: "id-1",
		Enabled: true, Path: "body:1/button:1#id-1",
	}}}
	elems, _ := cdpBuildSemanticElements(raw)
	if len(elems) != 1 {
		t.Fatalf("elements = %d, want 1", len(elems))
	}
	el := elems[0]
	if len(el.Role) > cdpSemanticMaxRoleBytes {
		t.Fatalf("bounded role bytes = %d, cap %d", len(el.Role), cdpSemanticMaxRoleBytes)
	}
	if strings.Contains(string(el.Role), "password") {
		t.Fatalf("emitted role %q must not contain the past-bound password token", el.Role)
	}
	if !el.Secure {
		t.Fatalf("Secure = false; raw role token past the bound must still be detected before truncation: %q", rawRole)
	}
	// The fingerprint carries the bounded role and the Secure flag, never the long raw token.
	fp := cdpSemanticElementFingerprint(el)
	if strings.Contains(fp, "password") {
		t.Fatalf("fingerprint leaked the past-bound role token: %s", fp)
	}
	if !strings.Contains(fp, `"Secure":true`) {
		t.Fatalf("fingerprint missing Secure=true: %s", fp)
	}
}

func TestCDPSemanticTrackerRevisionsAndDirtyDiff(t *testing.T) {
	tracker := newCDPSemanticTracker(8)
	save := cdpSemanticRawElement{RefIndex: 1, Role: "button", Title: "Save", Identifier: "save", Enabled: true, X: 1, Y: 2, Width: 3, Height: 4, Path: "body:1/button:1#save"}
	docs := cdpSemanticRawElement{RefIndex: 2, Role: "link", Title: "Docs", Path: "body:1/a:1"}
	email := cdpSemanticRawElement{RefIndex: 3, Role: "textbox", Title: "Email", Identifier: "email", Enabled: true, Path: "body:1/input:1#email"}

	build := func(specs ...cdpSemanticRawElement) []proto.PersonaControlElement {
		els, _ := cdpTestTreeElements(cdpTestRawSpecs(specs))
		return els
	}
	refOf := func(spec cdpSemanticRawElement) string {
		els, _ := cdpTestTreeElements(cdpTestRawSpecs([]cdpSemanticRawElement{spec}))
		return els[0].Ref
	}
	saveRef, docsRef, emailRef := refOf(save), refOf(docs), refOf(email)

	type step struct {
		name        string
		key         string
		elements    []proto.PersonaControlElement
		wantRev     int64
		wantChanged []string
		wantRemoved []string
	}
	saveDisabled := save
	saveDisabled.Enabled = false
	steps := []step{
		{"initial", "sess\x00p1", build(save, docs), 1, []string{saveRef, docsRef}, nil},
		{"unchanged", "sess\x00p1", build(save, docs), 2, nil, nil},
		{"attribute change and add", "sess\x00p1", build(saveDisabled, docs, email), 3, []string{saveRef, emailRef}, nil},
		{"remove only", "sess\x00p1", build(saveDisabled, email), 4, nil, []string{docsRef}},
		{"re-add stable ref", "sess\x00p1", build(saveDisabled, email, docs), 5, []string{docsRef}, nil},
		{"other tab independent", "sess\x00p2", build(docs), 1, []string{docsRef}, nil},
		{"other session independent", "other\x00p1", build(email), 1, []string{emailRef}, nil},
		{"back to first tab", "sess\x00p1", build(saveDisabled, email, docs), 6, nil, nil},
	}
	for _, tc := range steps {
		rev, changed, removed := tracker.apply(tc.key, tc.elements)
		if rev != tc.wantRev {
			t.Fatalf("%s: revision = %d, want %d", tc.name, rev, tc.wantRev)
		}
		if strings.Join(changed, ",") != strings.Join(tc.wantChanged, ",") {
			t.Fatalf("%s: changed = %v, want %v", tc.name, changed, tc.wantChanged)
		}
		if strings.Join(removed, ",") != strings.Join(tc.wantRemoved, ",") {
			t.Fatalf("%s: removed = %v, want %v", tc.name, removed, tc.wantRemoved)
		}
	}

	// Geometry/title changes also mark the element changed.
	rev, changed, removed := tracker.apply("geom\x00p1", build(save))
	if rev != 1 || len(changed) != 1 || len(removed) != 0 {
		t.Fatalf("geom initial = rev %d changed %v removed %v", rev, changed, removed)
	}
	moved := save
	moved.X = 99
	rev, changed, removed = tracker.apply("geom\x00p1", build(moved))
	if rev != 2 || strings.Join(changed, ",") != saveRef || len(removed) != 0 {
		t.Fatalf("geom move = rev %d changed %v removed %v", rev, changed, removed)
	}
}

func TestCDPSemanticTrackerBoundedLRU(t *testing.T) {
	tracker := newCDPSemanticTracker(3)
	elem := proto.PersonaControlElement{Ref: "e_aaaaaaaa", Role: "button", Title: "A", Enabled: true}
	for _, key := range []string{"a", "b", "c"} {
		tracker.apply(key, []proto.PersonaControlElement{elem})
	}
	if len(tracker.entries) != 3 {
		t.Fatalf("entries = %d", len(tracker.entries))
	}
	// Touch "a" so "b" becomes the least recently used entry.
	if rev, _, _ := tracker.apply("a", []proto.PersonaControlElement{elem}); rev != 2 {
		t.Fatalf("touch a revision = %d", rev)
	}
	bRev := tracker.entries["b"].revision
	tracker.apply("d", []proto.PersonaControlElement{elem})
	if len(tracker.entries) != 3 {
		t.Fatalf("entries after eviction = %d", len(tracker.entries))
	}
	if _, ok := tracker.entries["b"]; ok {
		t.Fatal("least recently used entry b was not evicted")
	}
	revAfterEvict, _, _ := tracker.apply("b", []proto.PersonaControlElement{elem})
	if revAfterEvict <= bRev {
		t.Fatalf("evicted b reappeared at revision %d, want > %d", revAfterEvict, bRev)
	}
	if len(tracker.entries) > 3 {
		t.Fatalf("tracker exceeded bound: %d", len(tracker.entries))
	}
	revBeforeReset, _, _ := tracker.apply("a", []proto.PersonaControlElement{elem})
	revBeforeReset, _, _ = tracker.apply("a", []proto.PersonaControlElement{elem})
	tracker.reset()
	if len(tracker.entries) != 0 || len(tracker.lruOrder) != 0 {
		t.Fatalf("reset left state: %d entries, %d order", len(tracker.entries), len(tracker.lruOrder))
	}
	if tracker.evictedRevFloor < revBeforeReset {
		t.Fatalf("reset floor = %d, want >= %d", tracker.evictedRevFloor, revBeforeReset)
	}
	revAfterReset, _, _ := tracker.apply("fresh", []proto.PersonaControlElement{elem})
	if revAfterReset <= revBeforeReset {
		t.Fatalf("post-reset revision %d did not retain monotonic floor above %d", revAfterReset, revBeforeReset)
	}
}

func TestCDPSemanticTrackerConcurrentRevisionsRace(t *testing.T) {
	tracker := newCDPSemanticTracker(64)
	const workers = 12
	const perWorker = 40
	var wg sync.WaitGroup
	// Distinct keys must each see a strictly increasing 1..N sequence.
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			key := fmt.Sprintf("worker-%d", w)
			elem := proto.PersonaControlElement{Ref: "e_bbbbbbbb", Role: "button", Title: "B", Enabled: true}
			for i := 1; i <= perWorker; i++ {
				rev, _, _ := tracker.apply(key, []proto.PersonaControlElement{elem})
				if rev != int64(i) {
					t.Errorf("worker %d iteration %d revision = %d", w, i, rev)
					return
				}
			}
		}(w)
	}
	// One shared key must receive each revision exactly once across concurrent snapshots.
	const sharedTotal = workers * perWorker
	revs := make(chan int64, sharedTotal)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			elem := proto.PersonaControlElement{Ref: "e_cccccccc", Role: "button", Title: "C", Enabled: true}
			for i := 0; i < perWorker; i++ {
				rev, _, _ := tracker.apply("shared", []proto.PersonaControlElement{elem})
				revs <- rev
			}
		}()
	}
	wg.Wait()
	close(revs)
	seen := map[int64]bool{}
	for rev := range revs {
		if seen[rev] {
			t.Fatalf("duplicate revision %d for shared key", rev)
		}
		seen[rev] = true
	}
	for i := int64(1); i <= sharedTotal; i++ {
		if !seen[i] {
			t.Fatalf("missing revision %d for shared key", i)
		}
	}
}

func cdpDeliveryState(t *testing.T, titles []string) []proto.PersonaControlElement {
	t.Helper()
	specs := make([]cdpSemanticRawElement, len(titles))
	for i, title := range titles {
		specs[i] = cdpTestRawElement(i+1, "button", title,
			fmt.Sprintf("id-%d", i),
			fmt.Sprintf("body:1/button:%d#id-%d", i+1, i))
	}
	elems, _ := cdpTestTreeElements(cdpTestRawSpecs(specs))
	return elems
}

// TestCDPSemanticTrackerCommitOnlyDeliveredEntries proves the baseline advances only for refs present in the
// delivered payload: clipped changed/removed/element entries retain prior state and are re-reported on the next
// snapshot, while delivered entries advance and do not spuriously re-trigger.
func TestCDPSemanticTrackerCommitOnlyDeliveredEntries(t *testing.T) {
	key := "delivery\x00p1"
	baseTitles := []string{"A", "B", "C"}

	t.Run("changed prefix clipped re-reports tail", func(t *testing.T) {
		tracker := newCDPSemanticTracker(8)
		base := cdpDeliveryState(t, baseTitles)
		if rev, _, _ := tracker.apply(key, base); rev != 1 {
			t.Fatalf("baseline revision = %d, want 1", rev)
		}
		refs := cdpTestRefs(base)

		cur := cdpDeliveryState(t, []string{"A", "B2", "C2"})
		cand := tracker.prepare(key, cur)
		if len(cand.changed) != 2 || cand.changed[0] != refs[1] || cand.changed[1] != refs[2] {
			t.Fatalf("candidate changed = %v, want [%s %s]", cand.changed, refs[1], refs[2])
		}
		// Tight output cap: no element records and only the first changed ref is delivered.
		tracker.commit(cand, cdpSemanticDelivery{present: true, changed: 1})

		next := tracker.prepare(key, cur)
		if next.revision != 3 {
			t.Fatalf("next revision = %d, want 3", next.revision)
		}
		if strings.Join(next.changed, ",") != refs[2] {
			t.Fatalf("re-reported changed = %v, want [%s]; delivered prefix must not re-trigger", next.changed, refs[2])
		}
		if len(next.removed) != 0 {
			t.Fatalf("unexpected removed = %v", next.removed)
		}
		// Delivering the remaining changed ref advances it; an unchanged re-snapshot is then clean.
		tracker.commit(next, cdpSemanticDelivery{
			present: true, elements: len(next.order), changed: len(next.changed),
		})
		again := tracker.prepare(key, cur)
		if len(again.changed) != 0 || len(again.removed) != 0 {
			t.Fatalf("delivered entries re-triggered: changed=%v removed=%v", again.changed, again.removed)
		}
	})

	t.Run("removed prefix clipped re-reports tail", func(t *testing.T) {
		tracker := newCDPSemanticTracker(8)
		base := cdpDeliveryState(t, baseTitles)
		tracker.apply(key, base)
		refs := cdpTestRefs(base)
		keepA := cdpDeliveryState(t, []string{"A"})
		cand := tracker.prepare(key, keepA)
		if len(cand.removed) != 2 || cand.removed[0] != refs[1] || cand.removed[1] != refs[2] {
			t.Fatalf("candidate removed = %v, want [%s %s]", cand.removed, refs[1], refs[2])
		}
		// Only the first removal survives output clipping.
		tracker.commit(cand, cdpSemanticDelivery{present: true, removed: 1})

		next := tracker.prepare(key, keepA)
		if strings.Join(next.removed, ",") != refs[2] {
			t.Fatalf("re-reported removed = %v, want [%s]; delivered removal must not re-trigger", next.removed, refs[2])
		}
		tracker.commit(next, cdpSemanticDelivery{present: true, removed: len(next.removed)})
		again := tracker.prepare(key, keepA)
		if len(again.removed) != 0 {
			t.Fatalf("delivered removal re-triggered: %v", again.removed)
		}
	})

	t.Run("element prefix clipping preserves tail baseline", func(t *testing.T) {
		tracker := newCDPSemanticTracker(8)
		base := cdpDeliveryState(t, baseTitles)
		tracker.apply(key, base)
		refs := cdpTestRefs(base)
		cand := tracker.prepare(key, base)
		// Only the first element record fits; the rest are omitted from the payload.
		tracker.commit(cand, cdpSemanticDelivery{present: true, elements: 1})
		entry := tracker.entries[key]
		if entry == nil || len(entry.order) != 3 {
			t.Fatalf("baseline order = %+v, want all 3 refs retained", entry)
		}
		// Removing the tail element in the next snapshot must still surface it as removed.
		withoutC := cdpDeliveryState(t, []string{"A", "B"})
		next := tracker.prepare(key, withoutC)
		if len(next.removed) != 1 || next.removed[0] != refs[2] {
			t.Fatalf("removed = %v, want [%s] for clipped tail element", next.removed, refs[2])
		}
	})

	t.Run("missing semantic tree delivery leaves baseline untouched", func(t *testing.T) {
		tracker := newCDPSemanticTracker(8)
		base := cdpDeliveryState(t, baseTitles)
		tracker.apply(key, base)
		cur := cdpDeliveryState(t, []string{"A", "B2", "C2"})
		cand := tracker.prepare(key, cur)
		// Text-only clipping fallback emits no semantic_tree, so nothing is committed.
		tracker.commit(cand, cdpSemanticDelivery{present: false})
		if entry := tracker.entries[key]; entry == nil || entry.revision != 1 {
			t.Fatalf("baseline advanced without a delivered tree: %+v", entry)
		}
		next := tracker.prepare(key, cur)
		if next.revision != cand.revision || len(next.changed) != len(cand.changed) {
			t.Fatalf("re-prepare after undelivered tree = rev %d changed %v, want rev %d changed %v",
				next.revision, next.changed, cand.revision, cand.changed)
		}
	})
}

// cdpVerboseState builds many elements with near-cap text so a full tree exceeds the output byte cap.
func cdpVerboseState(n int, titlePrefix string) []proto.PersonaControlElement {
	specs := make([]cdpSemanticRawElement, n)
	for i := range specs {
		specs[i] = cdpSemanticRawElement{
			RefIndex:   i + 1,
			Role:       "button",
			Title:      strings.Repeat("T", 110) + strconv.Itoa(i) + titlePrefix,
			Identifier: strings.Repeat("I", 110) + strconv.Itoa(i),
			Help:       strings.Repeat("H", 110),
			Enabled:    true,
			X:          1, Y: 2, Width: 3, Height: 4,
			Path: fmt.Sprintf("body:1/button:%d#id-%d", i+1, i),
		}
	}
	elems, _ := cdpBuildSemanticElements(cdpTestRawSpecs(specs))
	return elems
}

// TestCDPSemanticClipJSONCommitAlignment drives the real clipJSON path and the production delivery parser, proving
// that clipping elements, changed, or removed prefixes commits exactly what the model received.
func TestCDPSemanticClipJSONCommitAlignment(t *testing.T) {
	const n = 400
	key := "clip\x00p1"
	bigSnapshot := strings.Repeat("s", browserMost-2000)

	clip := func(elems []proto.PersonaControlElement, changed, removed []string, snapshot string) []byte {
		t.Helper()
		tree := &proto.PersonaControlTree{
			App: "browser", Revision: 1, Elements: elems, Changed: changed, Removed: removed,
			Window: &proto.PersonaControlWindow{Width: 1280, Height: 800, Scale: 1},
		}
		treeBytes, err := json.Marshal(tree)
		if err != nil {
			t.Fatal(err)
		}
		var treeMap map[string]any
		if err := json.Unmarshal(treeBytes, &treeMap); err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(map[string]any{"snapshot": snapshot, "semantic_tree": treeMap})
		if err != nil {
			t.Fatal(err)
		}
		return clipJSON(payload)
	}

	t.Run("elements clipped", func(t *testing.T) {
		tracker := newCDPSemanticTracker(128)
		base := cdpVerboseState(n, "-old")
		tracker.apply(key, base)
		cand := tracker.prepare(key, base)
		out := clip(base, nil, nil, "short snapshot")
		delivery := cdpSemanticDeliveryFromOutput(out)
		if !delivery.present || delivery.elements == 0 || delivery.elements >= n {
			t.Fatalf("delivery = %+v, want a non-empty clipped element prefix < %d", delivery, n)
		}
		tracker.commit(cand, delivery)
		// The clipped tail must remain in the baseline and still be reported removed when it disappears.
		withoutLast := base[:n-1]
		next := tracker.prepare(key, withoutLast)
		if len(next.removed) != 1 || next.removed[0] != base[n-1].Ref {
			t.Fatalf("removed = %v, want %s (clipped tail retained)", next.removed, base[n-1].Ref)
		}
	})

	t.Run("changed clipped", func(t *testing.T) {
		tracker := newCDPSemanticTracker(128)
		base := cdpVerboseState(n, "-old")
		tracker.apply(key, base)
		cur := cdpVerboseState(n, "-new")
		cand := tracker.prepare(key, cur)
		if len(cand.changed) != n {
			t.Fatalf("candidate changed = %d, want %d", len(cand.changed), n)
		}
		out := clip(cur, cand.changed, nil, bigSnapshot)
		if !json.Valid(out) || len(out) > browserMost+200 {
			t.Fatalf("clipped output invalid or over cap: len=%d valid=%v", len(out), json.Valid(out))
		}
		delivery := cdpSemanticDeliveryFromOutput(out)
		if !delivery.present || delivery.changed == 0 || delivery.changed >= n {
			t.Fatalf("delivery = %+v, want a non-empty clipped changed prefix < %d", delivery, n)
		}
		tracker.commit(cand, delivery)
		next := tracker.prepare(key, cur)
		wantTail := cand.changed[delivery.changed:]
		if strings.Join(next.changed, ",") != strings.Join(wantTail, ",") {
			t.Fatalf("re-reported changed len=%d, want tail len=%d", len(next.changed), len(wantTail))
		}
	})

	t.Run("removed clipped", func(t *testing.T) {
		tracker := newCDPSemanticTracker(128)
		base := cdpVerboseState(n, "-old")
		tracker.apply(key, base)
		keepFirst := base[:1]
		cand := tracker.prepare(key, keepFirst)
		if len(cand.removed) != n-1 {
			t.Fatalf("candidate removed = %d, want %d", len(cand.removed), n-1)
		}
		out := clip(keepFirst, nil, cand.removed, bigSnapshot)
		if !json.Valid(out) || len(out) > browserMost+200 {
			t.Fatalf("clipped output invalid or over cap: len=%d valid=%v", len(out), json.Valid(out))
		}
		delivery := cdpSemanticDeliveryFromOutput(out)
		if !delivery.present || delivery.removed == 0 || delivery.removed >= n-1 {
			t.Fatalf("delivery = %+v, want a non-empty clipped removed prefix < %d", delivery, n-1)
		}
		tracker.commit(cand, delivery)
		next := tracker.prepare(key, keepFirst)
		wantTail := cand.removed[delivery.removed:]
		if strings.Join(next.removed, ",") != strings.Join(wantTail, ",") {
			t.Fatalf("re-reported removed len=%d, want tail len=%d", len(next.removed), len(wantTail))
		}
	})
}

func TestCDPSemanticClipJSONBounded(t *testing.T) {
	small := []byte(`{"snapshot":"ok","semantic_tree":{"revision":1,"elements":[]}}`)
	if got := string(clipJSON(small)); got != string(small) {
		t.Fatalf("small result changed: %s", got)
	}

	rawElems := make([]cdpSemanticRawElement, 0, cdpSemanticMaxElements)
	for i := 0; i < cdpSemanticMaxElements; i++ {
		rawElems = append(rawElems, cdpSemanticRawElement{
			RefIndex: i + 1, Role: "textbox", Title: strings.Repeat("T", 120) + strconv.Itoa(i),
			Identifier: strings.Repeat("I", 120) + strconv.Itoa(i), Help: strings.Repeat("H", 120),
			Enabled: true, Path: fmt.Sprintf("body:1/input:%d", i),
		})
	}
	elements, _ := cdpBuildSemanticElements(cdpTestRawSpecs(rawElems))
	tree := &proto.PersonaControlTree{
		App: "browser", Revision: 7, Elements: elements,
		Changed: cdpTestRefs(elements), Removed: cdpTestRefs(elements),
		Window: &proto.PersonaControlWindow{X: 0, Y: 0, Width: 1280, Height: 800, Scale: 2},
	}
	payload := map[string]any{
		"snapshot":      strings.Repeat("snapshot line with text\n", 4000),
		"semantic_tree": tree,
		"url":           "https://example.test/",
		"title":         "Example",
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) <= browserMost {
		t.Fatalf("test payload not larger than cap: %d", len(raw))
	}
	clipped := clipJSON(raw)
	if !json.Valid(clipped) {
		t.Fatalf("clipped output is not valid JSON (len=%d)", len(clipped))
	}
	if len(clipped) > browserMost+200 {
		t.Fatalf("clipped output len = %d, cap %d", len(clipped), browserMost+200)
	}
	var out map[string]any
	if err := json.Unmarshal(clipped, &out); err != nil {
		t.Fatalf("clipped output unmarshal: %v", err)
	}
	if _, ok := out["snapshot"].(string); !ok {
		t.Fatalf("clipped snapshot missing: %T", out["snapshot"])
	}
	treeOut, ok := out["semantic_tree"].(map[string]any)
	if !ok {
		t.Fatalf("clipped semantic_tree missing: %T", out["semantic_tree"])
	}
	if _, ok := treeOut["revision"]; !ok {
		t.Fatalf("clipped semantic_tree lost revision: %v", treeOut)
	}
	if elemsOut, ok := treeOut["elements"].([]any); ok && len(elemsOut) > cdpSemanticMaxElements {
		t.Fatalf("clipped element count = %d", len(elemsOut))
	}

	// Snapshot-only oversized output keeps the legacy clipping behavior.
	snapOnly, _ := json.Marshal(map[string]any{"snapshot": strings.Repeat("line\n", 40000)})
	clipped = clipJSON(snapOnly)
	if !json.Valid(clipped) || !strings.Contains(string(clipped), "more bytes") {
		t.Fatalf("snapshot-only clipping len=%d valid=%v", len(clipped), json.Valid(clipped))
	}

	// An extreme semantic tree plus snapshot still yields bounded valid JSON.
	extreme := map[string]any{
		"snapshot": strings.Repeat("x", browserMost*2),
		"semantic_tree": map[string]any{
			"revision": 9,
			"elements": []any{map[string]any{"ref": "e_aaaaaaaa", "role": "button", "title": strings.Repeat("z", browserMost)}},
			"changed":  []any{"e_aaaaaaaa"},
			"removed":  []any{},
		},
	}
	raw, _ = json.Marshal(extreme)
	clipped = clipJSON(raw)
	if !json.Valid(clipped) || len(clipped) > browserMost+200 {
		t.Fatalf("extreme clipping len=%d valid=%v", len(clipped), json.Valid(clipped))
	}
}

const cdpTestDOMStubJS = `
globalThis.location = { href: "https://example.test/app" };
globalThis.window = {
  innerWidth: 1280,
  innerHeight: 800,
  screenX: 12,
  screenY: 34,
  devicePixelRatio: 2,
  getComputedStyle: function(el) {
    if (el && el.__hiddenStyle) return { display: "none", visibility: "visible", opacity: "1" };
    return { display: "block", visibility: "visible", opacity: "1" };
  }
};
globalThis.CSS = { escape: function(s) { return String(s); } };
function __mkEl(tag, attrs, text, rect) {
  var a = attrs || {};
  var r = rect || { left: 1, top: 2, width: 30, height: 40 };
  var el = {
    nodeType: 1,
    tagName: tag.toUpperCase(),
    id: a.id || "",
    hidden: !!a.hidden,
    href: a.href || "",
    type: a.type || "",
    checked: !!a.checked,
    disabled: !!a.disabled,
    value: a.value === undefined ? "" : a.value,
    selectedIndex: -1,
    options: [],
    innerText: text || "",
    textContent: text || "",
    parentElement: null,
    previousElementSibling: null,
    getAttribute: function(name) {
      if (Object.prototype.hasOwnProperty.call(a, name)) return String(a[name]);
      return null;
    },
    hasAttribute: function(name) {
      return Object.prototype.hasOwnProperty.call(a, name) || (name === "href" && !!a.href);
    },
    getBoundingClientRect: function() {
      return { left: r.left, top: r.top, width: r.width, height: r.height, right: r.left + r.width, bottom: r.top + r.height };
    }
  };
  return el;
}
var __passwordInput = __mkEl("input", { type: "password", id: "pw", name: "password", placeholder: "Password", "aria-label": "Password", value: "pw-secret-123" }, "", { left: 5, top: 6, width: 200, height: 30 });
var __userInput = __mkEl("input", { type: "text", id: "user", "aria-label": "User", value: "visible-user" }, "", { left: 7, top: 8, width: 180, height: 28 });
var __saveBtn = __mkEl("button", { id: "save", "data-testid": "save-btn" }, "Save", { left: 10, top: 20, width: 80, height: 24 });
var __addBtn1 = __mkEl("button", { "aria-label": "Add to cart" }, "Add to cart", { left: 11, top: 21, width: 90, height: 25 });
var __addBtn2 = __mkEl("button", { "aria-label": "Add to cart" }, "Add to cart", { left: 12, top: 22, width: 91, height: 26 });
__addBtn2.previousElementSibling = __addBtn1;
var __disabledBtn = __mkEl("button", { "aria-label": "Disabled", disabled: "disabled", "aria-disabled": "true" }, "Disabled", { left: 13, top: 23, width: 92, height: 27 });
var __heading = __mkEl("h1", {}, "Welcome", { left: 1, top: 1, width: 300, height: 40 });
var __secureDiv = __mkEl("div", { role: "password", id: "vault", "aria-label": "Vault PIN" }, "secret-div-content", { left: 14, top: 24, width: 93, height: 28 });
var __secureDivBare = __mkEl("div", { role: "PASSWORD" }, "secret-bare-content", { left: 15, top: 25, width: 94, height: 29 });
var __nodes = [__heading, __passwordInput, __userInput, __saveBtn, __addBtn1, __addBtn2, __disabledBtn, __secureDiv, __secureDivBare];
globalThis.__stubNodes = __nodes;
globalThis.document = {
  title: "Stub Page",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "body text", textContent: "body text" },
  activeElement: __userInput,
  querySelector: function() { return null; },
  querySelectorAll: function() { return __nodes; }
};
`

func TestCDPSnapshotExprPasswordRedactionAndMetadataJS(t *testing.T) {
	vm := goja.New()
	if _, err := vm.RunString(cdpTestDOMStubJS); err != nil {
		t.Fatalf("DOM stub failed: %v", err)
	}
	val, err := vm.RunString(cdpSnapshotExpr(false))
	if err != nil {
		t.Fatalf("snapshot expr failed: %v", err)
	}
	snapText := val.String()
	for _, secret := range []string{"pw-secret-123", "secret-div-content", "secret-bare-content"} {
		if strings.Contains(snapText, secret) {
			t.Fatalf("snapshot leaked secure content %q: %q", secret, snapText)
		}
	}
	if strings.Contains(snapText, "body text") {
		t.Fatalf("snapshot body fallback should be suppressed when secure elements exist: %q", snapText)
	}
	if !strings.Contains(snapText, `[ref=1] password "Password"`) {
		t.Fatalf("snapshot lost legacy password line format: %q", snapText)
	}
	if !strings.Contains(snapText, `value="visible-user"`) {
		t.Fatalf("snapshot lost legacy non-password value output: %q", snapText)
	}
	if !strings.Contains(snapText, `heading "Welcome"`) {
		t.Fatalf("snapshot lost heading line: %q", snapText)
	}

	rawVal, err := vm.RunString(`JSON.stringify(globalThis.__personaSemanticRaw)`)
	if err != nil {
		t.Fatalf("semantic raw stringify failed: %v", err)
	}
	rawJSON := rawVal.String()
	for _, secret := range []string{"pw-secret-123", "visible-user", "secret-div-content", "secret-bare-content"} {
		if strings.Contains(rawJSON, secret) {
			t.Fatalf("semantic raw leaked content %q: %s", secret, rawJSON)
		}
	}
	var raw cdpSemanticRaw
	if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
		t.Fatalf("semantic raw unmarshal: %v (%s)", err, rawJSON)
	}
	if raw.Window == nil || raw.Window.X != 12 || raw.Window.Y != 34 || raw.Window.Width != 1280 || raw.Window.Height != 800 || raw.Window.Scale != 2 {
		t.Fatalf("window metadata = %+v", raw.Window)
	}
	if len(raw.Elements) != 8 {
		t.Fatalf("semantic element count = %d, want 8 (heading excluded): %+v", len(raw.Elements), raw.Elements)
	}
	byTitle := map[string]cdpSemanticRawElement{}
	for _, e := range raw.Elements {
		byTitle[e.Title] = e
	}
	pw := byTitle["Password"]
	if pw.Role != "password" || !pw.Secure || pw.Identifier != "pw" {
		t.Fatalf("password semantic element = %+v", pw)
	}
	user := byTitle["User"]
	if user.Role != "textbox" || user.Secure || !user.Focused || user.Identifier != "user" {
		t.Fatalf("textbox semantic element = %+v", user)
	}
	save := byTitle["Save"]
	if !save.Enabled || save.Identifier != "save" {
		t.Fatalf("save semantic element = %+v", save)
	}
	disabled := byTitle["Disabled"]
	if disabled.Enabled {
		t.Fatalf("disabled button mapped enabled: %+v", disabled)
	}
	vault := byTitle["Vault PIN"]
	if vault.Role != "password" || !vault.Secure || vault.Identifier != "vault" {
		t.Fatalf("secure role password div mapping = %+v", vault)
	}
	bare := byTitle[""]
	if bare.Role != "password" || !bare.Secure || bare.Title != "" {
		t.Fatalf("bare secure role password div mapping = %+v", bare)
	}

	// Build the semantic tree twice from the same stub and verify refs are stable and duplicate siblings distinct.
	elems1, refMap1 := cdpTestTreeElements(raw)
	elems2, _ := cdpTestTreeElements(raw)
	if strings.Join(cdpTestRefs(elems1), ",") != strings.Join(cdpTestRefs(elems2), ",") {
		t.Fatalf("JS-derived refs not stable: %v vs %v", cdpTestRefs(elems1), cdpTestRefs(elems2))
	}
	seenRefs := map[string]bool{}
	secureCount := 0
	for _, el := range elems1 {
		if seenRefs[el.Ref] {
			t.Fatalf("duplicate ref from JS snapshot: %q", el.Ref)
		}
		seenRefs[el.Ref] = true
		if el.Secure {
			secureCount++
		}
	}
	if secureCount != 3 {
		t.Fatalf("secure element count = %d, want 3", secureCount)
	}
	treeJSON, _ := json.Marshal(&proto.PersonaControlTree{Revision: 1, Elements: elems1})
	for _, secret := range []string{"pw-secret-123", "visible-user", "secret-div-content", "secret-bare-content"} {
		if strings.Contains(string(treeJSON), secret) {
			t.Fatalf("semantic tree leaked content %q: %s", secret, treeJSON)
		}
	}
	// Install semantic refs in the page and confirm they resolve to live elements.
	setRes, err := vm.RunString(cdpSetSemanticRefsExpr(refMap1))
	if err != nil || !setRes.ToBoolean() {
		t.Fatalf("set semantic refs expr failed: %v %v", setRes, err)
	}
	checkVal, err := vm.RunString(`(function() {
  var sem = globalThis.__personaSemanticRefs || {};
  var keys = Object.keys(sem);
  var ok = keys.length > 0;
  for (var i = 0; i < keys.length; i++) {
    var el = sem[keys[i]];
    if (!el || !el.isConnected && el.isConnected !== undefined) ok = false;
  }
  return ok && !!sem[` + jsStringProto(elems1[0].Ref) + `];
})()`)
	if err != nil || !checkVal.ToBoolean() {
		t.Fatalf("semantic refs not installed: %v %v", checkVal, err)
	}

	// Element cap in the JS snapshot expression.
	vm2 := goja.New()
	if _, err := vm2.RunString(cdpTestDOMStubJS); err != nil {
		t.Fatal(err)
	}
	if _, err := vm2.RunString(`(function(){
  document.title = "";
  var many = [];
  for (var i = 0; i < 450; i++) {
    var b = __mkEl("button", {"aria-label": "B" + i}, "B" + i, {left: 0, top: 0, width: 10, height: 10});
    many.push(b);
  }
  __stubNodes = many;
  document.querySelectorAll = function() { return many; };
  document.activeElement = null;
})()`); err != nil {
		t.Fatal(err)
	}
	if _, err := vm2.RunString(cdpSnapshotExpr(false)); err != nil {
		t.Fatalf("large snapshot expr failed: %v", err)
	}
	rawVal2, err := vm2.RunString(`JSON.stringify(globalThis.__personaSemanticRaw)`)
	if err != nil {
		t.Fatal(err)
	}
	var raw2 cdpSemanticRaw
	if err := json.Unmarshal([]byte(rawVal2.String()), &raw2); err != nil {
		t.Fatal(err)
	}
	if len(raw2.Elements) != cdpSemanticMaxElements {
		t.Fatalf("JS semantic cap = %d, want %d", len(raw2.Elements), cdpSemanticMaxElements)
	}
}

func jsStringProto(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestCDPResolveTargetLegacyAndSemanticRefsJS(t *testing.T) {
	vm := goja.New()
	if _, err := vm.RunString(`
globalThis.__personaRefs = {
  1: { isConnected: true, marker: "live-1" },
  2: { isConnected: false, marker: "stale-2" },
  3: { isConnected: true, marker: "live-3" }
};
var __el1 = globalThis.__personaRefs[1];
var __el3 = globalThis.__personaRefs[3];
globalThis.__personaRefs.e_directref = __el1;
globalThis.__personaSemanticRefs = {
  e_abcd1234: __el1,
  e_abcd1234_2: __el3,
  e_deadbeef: globalThis.__personaRefs[2],
  e_abcdef12: 3
};
`); err != nil {
		t.Fatalf("resolver stub failed: %v", err)
	}
	cases := []struct {
		name    string
		target  string
		wantErr string
	}{
		{"legacy at", "@1", ""},
		{"legacy ref=", "ref=1", ""},
		{"legacy third", "@3", ""},
		{"legacy stale disconnected", "@2", "Stale ref @2"},
		{"semantic at", "@e_abcd1234", ""},
		{"semantic ref=", "ref=e_abcd1234", ""},
		{"semantic disambiguated", "@e_abcd1234_2", ""},
		{"semantic numeric fallback", "ref=e_abcdef12", ""},
		{"semantic stale disconnected", "@e_deadbeef", "Stale ref @e_deadbeef"},
		{"semantic refs direct fallback", "@e_directref", ""},
		{"semantic absent", "@e_00000000", "Stale ref @e_00000000"},
		{"semantic absent ref=", "ref=e_00000000", "Stale ref @e_00000000"},
		{"semantic unknown token", "@e_missing_token", "Stale ref @e_missing_token"},
		{"empty", "   ", "empty target"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expr := `(function(){` + cdpResolveElementHelperJS + `
  var r = __resolveTarget(` + jsStringProto(tc.target) + `);
  return r.error ? { error: String(r.error) } : { ok: true, marker: r.el && r.el.marker };
})()`
			v, err := vm.RunString(expr)
			if err != nil {
				t.Fatalf("resolve expr failed: %v", err)
			}
			out, ok := v.Export().(map[string]any)
			if !ok {
				t.Fatalf("resolve result type %T", v.Export())
			}
			if tc.wantErr != "" {
				if got, _ := out["error"].(string); got != tc.wantErr {
					t.Fatalf("error = %q, want %q", got, tc.wantErr)
				}
				return
			}
			if out["ok"] != true {
				t.Fatalf("resolve failed: %v", out)
			}
		})
	}
	if !strings.Contains(cdpClickExpr("@e_abcd1234"), "__personaSemanticRefs") ||
		!strings.Contains(cdpFillExpr("@e_abcd1234", "x"), "__personaSemanticRefs") ||
		!strings.Contains(cdpHasSelectorExpr("@e_abcd1234"), "__personaSemanticRefs") {
		t.Fatal("click/fill/waitForSelector helpers do not share semantic ref resolution")
	}
	if got := withStaleRefHint("Stale ref @e_deadbeef"); !strings.Contains(got, staleRefHint) {
		t.Fatalf("stale hint missing: %q", got)
	}
}

func TestCDPSemanticRapidStabilityAndDirtyDiff(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tracker := newCDPSemanticTracker(4)
		roles := []string{"button", "link", "textbox", "password"}
		var prevRaw []cdpSemanticRawElement
		var prevElems []proto.PersonaControlElement
		for step := 1; step <= 5; step++ {
			n := rapid.IntRange(0, 5).Draw(t, fmt.Sprintf("count-%d", step))
			rawElems := make([]cdpSemanticRawElement, 0, n)
			for i := 0; i < n; i++ {
				role := roles[rapid.IntRange(0, len(roles)-1).Draw(t, fmt.Sprintf("role-%d-%d", step, i))]
				title := fmt.Sprintf("Label-%d", rapid.IntRange(0, 3).Draw(t, fmt.Sprintf("title-%d-%d", step, i)))
				enabled := rapid.Bool().Draw(t, fmt.Sprintf("enabled-%d-%d", step, i))
				x := rapid.IntRange(0, 50).Draw(t, fmt.Sprintf("x-%d-%d", step, i))
				rawElems = append(rawElems, cdpSemanticRawElement{
					RefIndex: i + 1, Role: role, Title: title, Identifier: fmt.Sprintf("id-%d", i),
					Enabled: enabled, X: float64(x), Y: 10, Width: 20, Height: 20,
					Path: fmt.Sprintf("body:1/%s:%d", role, i+1),
				})
			}
			raw := cdpTestRawSpecs(rawElems)
			elems, _ := cdpTestTreeElements(raw)
			if len(elems) != len(rawElems) {
				t.Fatalf("built %d elements, want %d", len(elems), len(rawElems))
			}
			// Rebuild from identical raw: refs must be stable.
			again, _ := cdpTestTreeElements(raw)
			if strings.Join(cdpTestRefs(elems), ",") != strings.Join(cdpTestRefs(again), ",") {
				t.Fatalf("refs unstable for identical raw")
			}
			// Re-snapshotting exactly the previous raw must produce an empty dirty diff.
			if step > 1 && len(prevRaw) == len(rawElems) {
				same := true
				for i := range rawElems {
					if rawElems[i] != prevRaw[i] {
						same = false
						break
					}
				}
				if same {
					rev, changed, removed := tracker.apply("rapid\x00p1", elems)
					if rev != int64(step) || len(changed) != 0 || len(removed) != 0 {
						t.Fatalf("unchanged re-snapshot rev=%d changed=%v removed=%v", rev, changed, removed)
					}
					prevRaw = rawElems
					prevElems = elems
					continue
				}
			}
			rev, changed, removed := tracker.apply("rapid\x00p1", elems)
			if rev != int64(step) {
				t.Fatalf("revision = %d, want %d", rev, step)
			}
			// Expected diff computed independently from previous/current elements.
			wantChanged := []string{}
			wantRemoved := []string{}
			prevByRef := map[string]proto.PersonaControlElement{}
			for _, el := range prevElems {
				prevByRef[el.Ref] = el
			}
			curByRef := map[string]proto.PersonaControlElement{}
			for _, el := range elems {
				if _, dup := curByRef[el.Ref]; dup {
					t.Fatalf("duplicate ref %q", el.Ref)
				}
				curByRef[el.Ref] = el
				old, ok := prevByRef[el.Ref]
				if step == 1 || !ok || cdpSemanticElementFingerprint(old) != cdpSemanticElementFingerprint(el) {
					wantChanged = append(wantChanged, el.Ref)
				}
			}
			if step > 1 {
				for _, old := range prevElems {
					if _, ok := curByRef[old.Ref]; !ok {
						wantRemoved = append(wantRemoved, old.Ref)
					}
				}
			}
			if strings.Join(changed, ",") != strings.Join(wantChanged, ",") {
				t.Fatalf("changed = %v, want %v", changed, wantChanged)
			}
			if strings.Join(removed, ",") != strings.Join(wantRemoved, ",") {
				t.Fatalf("removed = %v, want %v", removed, wantRemoved)
			}
			for _, ref := range elems {
				if !cdpSemanticRefPattern.MatchString(ref.Ref) {
					t.Fatalf("bad ref format %q", ref.Ref)
				}
				if ref.Secure != (ref.Role == "password") {
					t.Fatalf("secure flag mismatch for role %q: %+v", ref.Role, ref)
				}
			}
			prevRaw = rawElems
			prevElems = elems
		}
	})
}

func TestCDPSemanticRapidBoundsAndSecureRedaction(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, cdpSemanticMaxElements+30).Draw(t, "count")
		rawElems := make([]cdpSemanticRawElement, 0, n)
		for i := 0; i < n; i++ {
			role := []string{"password", "textbox", "button"}[rapid.IntRange(0, 2).Draw(t, "role")]
			titleLen := rapid.IntRange(0, 300).Draw(t, "title-len")
			rawElems = append(rawElems, cdpSemanticRawElement{
				RefIndex: i + 1, Role: role, Title: strings.Repeat("x", titleLen),
				Identifier: strings.Repeat("i", titleLen/2), Help: strings.Repeat("h", titleLen),
				Enabled: rapid.Bool().Draw(t, "enabled"),
				X:       float64(rapid.IntRange(-500000, 500000).Draw(t, "x")),
				Y:       float64(rapid.IntRange(-500000, 500000).Draw(t, "y")),
				Width:   float64(rapid.IntRange(-10, 5000).Draw(t, "w")),
				Height:  float64(rapid.IntRange(-10, 5000).Draw(t, "h")),
				Path:    fmt.Sprintf("body:1/%s:%d", role, i+1),
			})
		}
		raw := cdpTestRawSpecs(rawElems)
		elems, _ := cdpTestTreeElements(raw)
		if len(elems) > cdpSemanticMaxElements {
			t.Fatalf("element count %d exceeds cap", len(elems))
		}
		seen := map[string]bool{}
		for _, el := range elems {
			if !cdpSemanticRefPattern.MatchString(el.Ref) {
				t.Fatalf("bad ref %q", el.Ref)
			}
			if seen[el.Ref] {
				t.Fatalf("duplicate ref %q", el.Ref)
			}
			seen[el.Ref] = true
			if len(el.Title) > cdpSemanticMaxTextBytes || len(el.Identifier) > cdpSemanticMaxTextBytes || len(el.Help) > cdpSemanticMaxTextBytes {
				t.Fatalf("unbounded text: %d %d %d", len(el.Title), len(el.Identifier), len(el.Help))
			}
			if el.X > cdpSemanticCoordinateCap || el.X < -cdpSemanticCoordinateCap || el.Y > cdpSemanticCoordinateCap || el.Y < -cdpSemanticCoordinateCap {
				t.Fatalf("unclamped coords: %+v", el)
			}
			if el.Role == "password" && !el.Secure {
				t.Fatalf("password role not secure: %+v", el)
			}
		}
	})
}

func TestCDPSemanticLookIntegrationAndDirtyDiff(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()
	if _, err := Call(ctx, json.RawMessage(`{"session":"look-sess","probe":true}`)); err != nil {
		t.Fatalf("probe: %v", err)
	}
	st := cdpSessions.get("look-sess")
	tid := st.pages["p1"]
	if tid == "" {
		t.Fatal("probe did not create p1 target")
	}
	semanticWithPassword := `{"window":{"x":1,"y":2,"width":1280,"height":800,"scale":2},"elements":[` +
		`{"n":1,"role":"password","title":"Password","identifier":"pw","enabled":true,"focused":false,"secure":true,"x":5,"y":6,"width":200,"height":30,"path":"body:1/input:1#pw"},` +
		`{"n":2,"role":"button","title":"Sign in","identifier":"signin","enabled":true,"x":7,"y":8,"width":90,"height":30,"path":"body:1/button:1#signin"}]}`
	fake.mu.Lock()
	fake.targets[tid].url = "https://app.example.test/login"
	fake.targets[tid].title = "Sign In"
	fake.targets[tid].snapshot = "[ref=1] password \"Password\"\n[ref=2] button \"Sign in\""
	fake.targets[tid].semanticRaw = semanticWithPassword
	fake.mu.Unlock()

	decodeTree := func(res *proto.ComputerResult, t *testing.T) (map[string]any, *proto.PersonaControlTree) {
		t.Helper()
		var obj map[string]any
		if err := json.Unmarshal(res.Output, &obj); err != nil {
			t.Fatalf("look output unmarshal: %v (%s)", err, string(res.Output))
		}
		treeRaw, ok := obj["semantic_tree"]
		if !ok {
			t.Fatalf("look output missing semantic_tree: %s", string(res.Output))
		}
		treeJSON, _ := json.Marshal(treeRaw)
		var tree proto.PersonaControlTree
		if err := json.Unmarshal(treeJSON, &tree); err != nil {
			t.Fatalf("semantic_tree unmarshal: %v", err)
		}
		return obj, &tree
	}

	baseRev := cdpSemanticHistory.evictedRevFloor + 1
	res1, err := Call(ctx, json.RawMessage(`{"session":"look-sess","look":true}`))
	if err != nil {
		t.Fatalf("look 1: %v", err)
	}
	obj1, tree1 := decodeTree(res1, t)
	if obj1["snapshot"] != "[ref=1] password \"Password\"\n[ref=2] button \"Sign in\"" {
		t.Fatalf("legacy snapshot text changed: %v", obj1["snapshot"])
	}
	if tree1.Revision != baseRev || len(tree1.Elements) != 2 || len(tree1.Changed) != 2 || len(tree1.Removed) != 0 {
		t.Fatalf("tree1 = %+v (want revision %d)", tree1, baseRev)
	}
	if tree1.Elements[0].Role != "password" || !tree1.Elements[0].Secure {
		t.Fatalf("password element = %+v", tree1.Elements[0])
	}
	if tree1.Window == nil || tree1.Window.Width != 1280 || tree1.Window.Height != 800 || tree1.Window.Scale != 2 {
		t.Fatalf("window = %+v", tree1.Window)
	}
	pwRef := tree1.Elements[0].Ref

	// Unchanged re-snapshot: revision bumps, dirty diff is empty.
	res2, err := Call(ctx, json.RawMessage(`{"session":"look-sess","look":true}`))
	if err != nil {
		t.Fatalf("look 2: %v", err)
	}
	_, tree2 := decodeTree(res2, t)
	if tree2.Revision != baseRev+1 || len(tree2.Changed) != 0 || len(tree2.Removed) != 0 {
		t.Fatalf("tree2 = %+v (want revision %d)", tree2, baseRev+1)
	}

	// Password removed, button label changed: one removed ref and one changed ref.
	semanticChanged := `{"window":{"x":1,"y":2,"width":1280,"height":800,"scale":2},"elements":[` +
		`{"n":1,"role":"button","title":"Sign out","identifier":"signin","enabled":true,"x":7,"y":8,"width":90,"height":30,"path":"body:1/button:1#signin"}]}`
	fake.mu.Lock()
	fake.targets[tid].snapshot = "[ref=1] button \"Sign out\""
	fake.targets[tid].semanticRaw = semanticChanged
	fake.mu.Unlock()
	res3, err := Call(ctx, json.RawMessage(`{"session":"look-sess","look":true}`))
	if err != nil {
		t.Fatalf("look 3: %v", err)
	}
	_, tree3 := decodeTree(res3, t)
	if tree3.Revision != baseRev+2 {
		t.Fatalf("tree3 revision = %d, want %d", tree3.Revision, baseRev+2)
	}
	if len(tree3.Elements) != 1 || len(tree3.Changed) != 1 || tree3.Changed[0] != tree3.Elements[0].Ref {
		t.Fatalf("tree3 changed = %+v elements=%+v", tree3.Changed, tree3.Elements)
	}
	if len(tree3.Removed) != 1 || tree3.Removed[0] != pwRef {
		t.Fatalf("tree3 removed = %v, want %q", tree3.Removed, pwRef)
	}
	if strings.Contains(string(res3.Output), "pw-secret") {
		t.Fatalf("look output leaked secret: %s", string(res3.Output))
	}
}

func TestCDPSemanticSnapshotLineFallback(t *testing.T) {
	text := strings.Join([]string{
		`title: Example`,
		`heading "Welcome"`,
		`[ref=1] password "Password"`,
		`[ref=2] button "Sign in"`,
		`[ref=3] link "Docs" (https://example.test/docs)`,
		`[ref=4] textbox "Quote \"here\"" value="user input"`,
		`[ref=5] checkbox "Remember" [checked]`,
	}, "\n")
	raw := cdpParseSnapshotLines(text)
	if len(raw.Elements) != 5 {
		t.Fatalf("fallback parse elements = %d: %+v", len(raw.Elements), raw.Elements)
	}
	wantRoles := []string{"password", "button", "link", "textbox", "checkbox"}
	wantTitles := []string{"Password", "Sign in", "Docs", `Quote "here"`, "Remember"}
	for i, el := range raw.Elements {
		if el.Role != wantRoles[i] || el.Title != wantTitles[i] {
			t.Fatalf("fallback element %d = %+v, want role %q title %q", i, el, wantRoles[i], wantTitles[i])
		}
		if el.RefIndex != i+1 {
			t.Fatalf("fallback element %d ref index = %d", i, el.RefIndex)
		}
		if el.Secure != (el.Role == "password") {
			t.Fatalf("fallback secure mismatch: %+v", el)
		}
	}
	elems, refMap := cdpBuildSemanticElements(raw)
	if len(elems) != 5 || !elems[0].Secure {
		t.Fatalf("fallback build = %+v", elems)
	}
	if refMap[elems[0].Ref] != 1 {
		t.Fatalf("fallback ref map = %v", refMap)
	}
	if cdpParseSnapshotLines("").Elements != nil && len(cdpParseSnapshotLines("").Elements) != 0 {
		t.Fatal("empty snapshot must not parse elements")
	}
}

func TestCDPSemanticLookFallbackFromLegacySnapshotText(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()
	if _, err := Call(ctx, json.RawMessage(`{"session":"fallback-sess","probe":true}`)); err != nil {
		t.Fatalf("probe: %v", err)
	}
	tid := cdpSessions.get("fallback-sess").pages["p1"]
	fake.mu.Lock()
	fake.targets[tid].snapshot = "[ref=1] password \"Password\""
	fake.targets[tid].semanticRaw = "invalid"
	fake.mu.Unlock()
	baseRev := cdpSemanticHistory.evictedRevFloor + 1
	res, err := Call(ctx, json.RawMessage(`{"session":"fallback-sess","look":true}`))
	if err != nil {
		t.Fatalf("look fallback: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(res.Output, &obj); err != nil {
		t.Fatal(err)
	}
	treeRaw, ok := obj["semantic_tree"].(map[string]any)
	if !ok {
		t.Fatalf("fallback look missing semantic_tree: %s", string(res.Output))
	}
	if rev, _ := treeRaw["revision"].(float64); int64(rev) != baseRev {
		t.Fatalf("fallback revision = %v, want %d", treeRaw["revision"], baseRev)
	}
	elems, _ := treeRaw["elements"].([]any)
	if len(elems) != 1 {
		t.Fatalf("fallback elements = %v", treeRaw["elements"])
	}
	el, _ := elems[0].(map[string]any)
	if el["role"] != "password" || el["secure"] != true {
		t.Fatalf("fallback password element = %v", el)
	}
}

func TestCDPSnapshotExprSecureRoleNeverReadsInnerText(t *testing.T) {
	vm := goja.New()
	if _, err := vm.RunString(`
globalThis.location = { href: "https://example.test/" };
globalThis.CSS = { escape: function(s) { return String(s); } };
globalThis.window = {
  innerWidth: 800,
  innerHeight: 600,
  screenX: 0,
  screenY: 0,
  devicePixelRatio: 1,
  getComputedStyle: function() { return { display: "block", visibility: "visible", opacity: "1" }; }
};
var __secretEl = {
  nodeType: 1,
  tagName: "DIV",
  id: "",
  hidden: false,
  href: "",
  type: "",
  checked: false,
  disabled: false,
  innerText: "LEAKED-INNER-TEXT",
  textContent: "LEAKED-TEXT-CONTENT",
  parentElement: null,
  previousElementSibling: null,
  getAttribute: function(name) {
    if (name === "role") return "password";
    return null;
  },
  hasAttribute: function() { return false; },
  getBoundingClientRect: function() { return { left: 1, top: 2, width: 30, height: 40, right: 31, bottom: 42 }; }
};
globalThis.document = {
  title: "Secure Page",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "LEAKED-BODY-TEXT", textContent: "LEAKED-BODY-CONTENT" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [__secretEl]; }
};
`); err != nil {
		t.Fatalf("secure role stub failed: %v", err)
	}
	val, err := vm.RunString(cdpSnapshotExpr(false))
	if err != nil {
		t.Fatalf("snapshot expr failed: %v", err)
	}
	snapText := val.String()
	if strings.Contains(snapText, "LEAKED") || strings.Contains(snapText, "secret") {
		t.Fatalf("snapshot leaked secure role text: %q", snapText)
	}
	if !strings.Contains(snapText, "[ref=1] password") {
		t.Fatalf("secure role element missing from snapshot: %q", snapText)
	}
	rawVal, err := vm.RunString(`JSON.stringify(globalThis.__personaSemanticRaw)`)
	if err != nil {
		t.Fatal(err)
	}
	rawJSON := rawVal.String()
	if strings.Contains(rawJSON, "LEAKED") || strings.Contains(rawJSON, "secret") {
		t.Fatalf("semantic raw leaked secure role text: %s", rawJSON)
	}
	var raw cdpSemanticRaw
	if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Elements) != 1 || raw.Elements[0].Role != "password" || !raw.Elements[0].Secure || raw.Elements[0].Title != "" {
		t.Fatalf("secure role element raw = %+v", raw.Elements)
	}
	elems, _ := cdpTestTreeElements(raw)
	treeJSON, _ := json.Marshal(&proto.PersonaControlTree{Revision: 1, Elements: elems})
	if strings.Contains(string(treeJSON), "LEAKED") || strings.Contains(string(treeJSON), "secret") {
		t.Fatalf("semantic tree leaked secure role text: %s", treeJSON)
	}
	if len(elems) != 1 || !elems[0].Secure || elems[0].Role != "password" {
		t.Fatalf("secure role element tree = %+v", elems)
	}
}

func TestCDPSnapshotLockSetRefCountedCleanup(t *testing.T) {
	locks := newCDPSnapshotLockSet()
	unlock := locks.lock("sess\x00p1")
	if locks.size() != 1 {
		t.Fatalf("lock entries = %d, want 1", locks.size())
	}
	done := make(chan struct{})
	go func() {
		u := locks.lock("sess\x00p1")
		u()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("same-key lock acquired concurrently")
	case <-time.After(30 * time.Millisecond):
	}
	// Held entries must survive session/reset cleanup attempts.
	locks.dropSession("sess")
	locks.reset()
	if locks.size() != 1 {
		t.Fatalf("held lock removed by cleanup: %d", locks.size())
	}
	unlock()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not acquire after unlock")
	}
	if locks.size() != 0 {
		t.Fatalf("lock entries leaked after unlock: %d", locks.size())
	}

	// Many goroutines on the same key must serialize cleanly and leave no entries behind.
	const workers = 16
	const loops = 40
	var wg sync.WaitGroup
	counter := 0
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < loops; j++ {
				u := locks.lock("hot\x00p1")
				counter++
				u()
			}
		}()
	}
	wg.Wait()
	if counter != workers*loops {
		t.Fatalf("counter = %d, want %d", counter, workers*loops)
	}
	if locks.size() != 0 {
		t.Fatalf("lock entries after contention = %d", locks.size())
	}
}

func TestCDPSemanticConcurrentSnapshotsDoNotInterleave(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()
	if _, err := Call(ctx, json.RawMessage(`{"session":"race-look","probe":true}`)); err != nil {
		t.Fatalf("probe: %v", err)
	}
	tid := cdpSessions.get("race-look").pages["p1"]
	if tid == "" {
		t.Fatal("probe did not create p1")
	}
	alphaSnapshot := "[ref=1] button \"Alpha\""
	alphaSemantic := `{"window":{"x":0,"y":0,"width":1280,"height":800,"scale":1},"elements":[{"n":1,"role":"button","title":"Alpha","identifier":"alpha","enabled":true,"x":1,"y":2,"width":3,"height":4,"path":"body:1/button:1#alpha"}]}`
	betaSnapshot := "[ref=1] button \"Beta\""
	betaSemantic := `{"window":{"x":0,"y":0,"width":1280,"height":800,"scale":1},"elements":[{"n":1,"role":"button","title":"Beta","identifier":"beta","enabled":true,"x":5,"y":6,"width":7,"height":8,"path":"body:1/button:1#beta"}]}`

	type evalEvent struct {
		sid  string
		kind string
	}
	var eventsMu sync.Mutex
	var events []evalEvent
	snapshots := 0
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	t.Cleanup(release)
	baseRev := cdpSemanticHistory.evictedRevFloor + 1
	fake.mu.Lock()
	fake.targets[tid].snapshot = alphaSnapshot
	fake.targets[tid].semanticRaw = alphaSemantic
	fake.onTabEval = func(sid, expr string) {
		kind := ""
		switch {
		case strings.Contains(expr, "globalThis.__personaRefs = refs"):
			kind = "snapshot"
		case strings.Contains(expr, "globalThis.__personaSemanticRaw"):
			kind = "raw"
		case strings.Contains(expr, "globalThis.__personaSemanticRefs = out"):
			kind = "setrefs"
		default:
			return
		}
		eventsMu.Lock()
		events = append(events, evalEvent{sid: sid, kind: kind})
		pause := false
		if kind == "snapshot" {
			snapshots++
			if snapshots == 1 {
				pause = true
			} else if snapshots == 2 {
				// Flip the page to state Beta between the two snapshot sequences. Without per-tab serialization
				// the first call can pair its Alpha text with Beta semantic data.
				fake.mu.Lock()
				fake.targets[tid].snapshot = betaSnapshot
				fake.targets[tid].semanticRaw = betaSemantic
				fake.mu.Unlock()
			}
		}
		eventsMu.Unlock()
		if pause {
			close(firstEntered)
			<-releaseFirst
		}
	}
	fake.mu.Unlock()

	type lookTree struct {
		Revision int64 `json:"revision"`
		Elements []struct {
			Ref   string `json:"ref"`
			Role  string `json:"role"`
			Title string `json:"title"`
		} `json:"elements"`
	}
	type lookOutput struct {
		Snapshot     string   `json:"snapshot"`
		SemanticTree lookTree `json:"semantic_tree"`
	}
	var wg sync.WaitGroup
	results := make([]lookOutput, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res, err := Call(ctx, json.RawMessage(`{"session":"race-look","look":true}`))
			if err != nil {
				errs[i] = err
				return
			}
			var out lookOutput
			if json.Unmarshal(res.Output, &out) != nil {
				errs[i] = fmt.Errorf("unmarshal look output: %s", string(res.Output))
				return
			}
			results[i] = out
		}(i)
	}
	close(start)
	select {
	case <-firstEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("first snapshot did not enter")
	}
	// While the first snapshot sequence is paused, give the second concurrent call a bounded window to reach
	// the per-tab lock. With correct serialization it cannot enter the snapshot eval until the first releases.
	select {
	case <-time.After(150 * time.Millisecond):
	}
	release()
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent look %d: %v", i, err)
		}
	}

	eventsMu.Lock()
	recorded := append([]evalEvent(nil), events...)
	eventsMu.Unlock()
	if len(recorded) != 6 {
		t.Fatalf("eval events = %d (%+v), want 6", len(recorded), recorded)
	}
	for i := 0; i < len(recorded); i += 3 {
		if recorded[i].kind != "snapshot" || recorded[i+1].kind != "raw" || recorded[i+2].kind != "setrefs" {
			t.Fatalf("interleaved snapshot sequence at %d: %+v", i, recorded)
		}
		if recorded[i].sid != recorded[i+1].sid || recorded[i].sid != recorded[i+2].sid {
			t.Fatalf("snapshot sequence mixed sessions at %d: %+v", i, recorded)
		}
	}

	revisions := map[int64]bool{}
	snapshotStates := map[string]bool{}
	for i, out := range results {
		if len(out.SemanticTree.Elements) != 1 || out.SemanticTree.Elements[0].Role != "button" {
			t.Fatalf("result %d tree elements = %+v", i, out.SemanticTree)
		}
		title := out.SemanticTree.Elements[0].Title
		if !strings.Contains(out.Snapshot, `"`+title+`"`) {
			t.Fatalf("result %d mixed snapshot %q with semantic title %q", i, out.Snapshot, title)
		}
		revisions[out.SemanticTree.Revision] = true
		snapshotStates[out.Snapshot] = true
	}
	if !revisions[baseRev] || !revisions[baseRev+1] || len(revisions) != 2 {
		t.Fatalf("revisions = %v, want %d and %d", revisions, baseRev, baseRev+1)
	}
	if !snapshotStates[alphaSnapshot] || !snapshotStates[betaSnapshot] || len(snapshotStates) != 2 {
		t.Fatalf("snapshot states = %v, want both Alpha and Beta", snapshotStates)
	}
	if cdpSnapshotLocks.size() != 0 {
		t.Fatalf("snapshot locks leaked: %d", cdpSnapshotLocks.size())
	}
	cdpSessions.reset()
	if cdpSnapshotLocks.size() != 0 {
		t.Fatalf("snapshot locks remained after session reset: %d", cdpSnapshotLocks.size())
	}
}

const cdpSecureBypassBaseJS = `
globalThis.location = { href: "https://example.test/secure" };
globalThis.CSS = { escape: function(s) { return String(s); } };
globalThis.window = {
  innerWidth: 800,
  innerHeight: 600,
  screenX: 0,
  screenY: 0,
  devicePixelRatio: 1,
  getComputedStyle: function(el) {
    if (el && el.__style) return el.__style;
    return { display: "block", visibility: "visible", opacity: "1" };
  }
};
function __mk(tag, attrs, text, rect) {
  var a = attrs || {};
  var r = rect || { left: 1, top: 2, width: 30, height: 40 };
  return {
    nodeType: 1,
    tagName: tag.toUpperCase(),
    id: a.id || "",
    hidden: !!a.hidden,
    href: a.href || "",
    type: a.type || "",
    checked: !!a.checked,
    disabled: !!a.disabled,
    value: a.value === undefined ? "" : a.value,
    selectedIndex: -1,
    options: [],
    innerText: text || "",
    textContent: text || "",
    parentElement: null,
    previousElementSibling: null,
    getAttribute: function(name) {
      if (Object.prototype.hasOwnProperty.call(a, name)) return String(a[name]);
      return null;
    },
    hasAttribute: function(name) {
      return Object.prototype.hasOwnProperty.call(a, name) || (name === "href" && !!a.href);
    },
    getBoundingClientRect: function() {
      return { left: r.left, top: r.top, width: r.width, height: r.height, right: r.left + r.width, bottom: r.top + r.height };
    }
  };
}
`

func TestCDPSnapshotExprSecureRoleLabelAndBodyFallbackBypasses(t *testing.T) {
	cases := []struct {
		name         string
		script       string
		wantElements int
		wantTitle    string
	}{
		{
			name: "self referencing aria-labelledby never read for secure role",
			script: `
var secret = __mk("div", { id: "p", role: "password", "aria-labelledby": "p" }, "SECRET_SELF_LABELLEDBY", { left: 1, top: 2, width: 30, height: 40 });
globalThis.document = {
  title: "Self Ref",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_BODY_TEXT", textContent: "SECRET_BODY_TEXT" },
  activeElement: null,
  getElementById: function(id) { return id === "p" ? secret : null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [secret]; }
};
`,
			wantElements: 1,
		},
		{
			name: "label for wrapper never read for secure role",
			script: `
var wrapper = __mk("label", { "for": "pw" }, "SECRET_LABEL_FOR_TEXT", { left: 1, top: 2, width: 100, height: 20 });
var secretInput = __mk("input", { id: "pw", type: "password", role: "password", value: "SECRET_INPUT_VALUE" }, "", { left: 1, top: 30, width: 100, height: 24 });
globalThis.document = {
  title: "Label For",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_LABEL_FOR_BODY", textContent: "SECRET_LABEL_FOR_BODY" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function(sel) { return String(sel).indexOf("label[for=") >= 0 ? wrapper : null; },
  querySelectorAll: function() { return [secretInput]; }
};
`,
			wantElements: 1,
		},
		{
			name: "hidden uppercase secure role suppresses body fallback while visible secure stays flagged",
			script: `
var hidden = __mk("div", { role: "PASSWORD" }, "SECRET_HIDDEN_TEXT", { left: 1, top: 2, width: 30, height: 40 });
hidden.__style = { display: "none", visibility: "visible", opacity: "1" };
var visible = __mk("div", { role: "password", "aria-label": "Visible PIN" }, "SECRET_VISIBLE_TEXT", { left: 2, top: 3, width: 31, height: 41 });
globalThis.document = {
  title: "Hidden Secure",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_HIDDEN_BODY", textContent: "SECRET_HIDDEN_BODY" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [hidden, visible]; }
};
`,
			wantElements: 1,
			wantTitle:    "Visible PIN",
		},
		{
			name: "offscreen secure role suppresses body fallback",
			script: `
var off = __mk("div", { role: "password" }, "SECRET_OFFSCREEN_TEXT", { left: 5000, top: 5000, width: 30, height: 40 });
globalThis.document = {
  title: "Offscreen Secure",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_OFFSCREEN_BODY", textContent: "SECRET_OFFSCREEN_BODY" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [off]; }
};
`,
			wantElements: 0,
		},
		{
			name: "fallback DOM scan catches secure role omitted from interactive nodes",
			script: `
var hidden = __mk("div", { role: "PaSsWoRd" }, "SECRET_FALLBACK_HIDDEN", { left: 1, top: 2, width: 30, height: 40 });
hidden.__style = { display: "none", visibility: "visible", opacity: "1" };
globalThis.document = {
  title: "Fallback Scan",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_FALLBACK_BODY", textContent: "SECRET_FALLBACK_BODY" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function(sel) { return String(sel).toLowerCase().indexOf("password") >= 0 ? hidden : null; },
  querySelectorAll: function() { return []; }
};
`,
			wantElements: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vm := goja.New()
			if _, err := vm.RunString(cdpSecureBypassBaseJS + tc.script); err != nil {
				t.Fatalf("stub failed: %v", err)
			}
			val, err := vm.RunString(cdpSnapshotExpr(false))
			if err != nil {
				t.Fatalf("snapshot expr failed: %v", err)
			}
			snapText := val.String()
			if strings.Contains(snapText, "SECRET") {
				t.Fatalf("snapshot leaked secure text: %q", snapText)
			}
			if strings.Contains(snapText, "text:") {
				t.Fatalf("snapshot body fallback not suppressed: %q", snapText)
			}
			rawVal, err := vm.RunString(`JSON.stringify(globalThis.__personaSemanticRaw)`)
			if err != nil {
				t.Fatal(err)
			}
			rawJSON := rawVal.String()
			if strings.Contains(rawJSON, "SECRET") {
				t.Fatalf("semantic raw leaked secure text: %s", rawJSON)
			}
			var raw cdpSemanticRaw
			if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
				t.Fatal(err)
			}
			if len(raw.Elements) != tc.wantElements {
				t.Fatalf("semantic elements = %d, want %d: %+v", len(raw.Elements), tc.wantElements, raw.Elements)
			}
			if tc.wantElements > 0 {
				el := raw.Elements[0]
				if el.Role != "password" || !el.Secure {
					t.Fatalf("visible secure element = %+v", el)
				}
				if el.Title != tc.wantTitle {
					t.Fatalf("visible secure title = %q, want %q", el.Title, tc.wantTitle)
				}
			}
			elems, _ := cdpTestTreeElements(raw)
			treeJSON, _ := json.Marshal(&proto.PersonaControlTree{Revision: 1, Elements: elems})
			if strings.Contains(string(treeJSON), "SECRET") {
				t.Fatalf("semantic tree leaked secure text: %s", treeJSON)
			}
			if tc.wantElements > 0 && (!elems[0].Secure || elems[0].Role != "password") {
				t.Fatalf("visible secure tree element = %+v", elems[0])
			}
		})
	}
}

func TestCDPSnapshotExprSecureRoleTokenListAndWhitespace(t *testing.T) {
	cases := []struct {
		name          string
		script        string
		wantElements  int
		wantSecure    bool
		wantRole      string
		wantNoBodyTxt bool
	}{
		{
			name: "visible button with multi token mixed case role stays secure and hides inner text",
			script: `
var secretButton = __mk("button", { role: "button PASSWORD" }, "SECRET_BUTTON_TOKEN_TEXT", { left: 1, top: 2, width: 80, height: 24 });
globalThis.document = {
  title: "Token Button",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_TOKEN_BODY", textContent: "SECRET_TOKEN_BODY" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [secretButton]; }
};
`,
			wantElements:  1,
			wantSecure:    true,
			wantRole:      "button password",
			wantNoBodyTxt: true,
		},
		{
			name: "hidden div with whitespace padded role suppresses body fallback",
			script: `
var hidden = __mk("div", { role: " password " }, "SECRET_PADDED_ROLE_TEXT", { left: 1, top: 2, width: 30, height: 40 });
hidden.__style = { display: "none", visibility: "visible", opacity: "1" };
globalThis.document = {
  title: "Padded Role",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_PADDED_ROLE_BODY", textContent: "SECRET_PADDED_ROLE_BODY" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [hidden]; }
};
`,
			wantElements:  0,
			wantNoBodyTxt: true,
		},
		{
			name: "hidden multi token role detected through DOM role scan",
			script: `
var hidden = __mk("div", { role: "textbox Password" }, "SECRET_SCAN_TOKEN_TEXT", { left: 1, top: 2, width: 30, height: 40 });
hidden.__style = { display: "none", visibility: "visible", opacity: "1" };
globalThis.document = {
  title: "Scan Token",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_SCAN_TOKEN_BODY", textContent: "SECRET_SCAN_TOKEN_BODY" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function() { return null; },
  querySelectorAll: function(sel) { return String(sel) === "[role]" ? [hidden] : []; }
};
`,
			wantElements:  0,
			wantNoBodyTxt: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vm := goja.New()
			if _, err := vm.RunString(cdpSecureBypassBaseJS + tc.script); err != nil {
				t.Fatalf("stub failed: %v", err)
			}
			val, err := vm.RunString(cdpSnapshotExpr(false))
			if err != nil {
				t.Fatalf("snapshot expr failed: %v", err)
			}
			snapText := val.String()
			if strings.Contains(snapText, "SECRET") {
				t.Fatalf("snapshot leaked secure text: %q", snapText)
			}
			if tc.wantNoBodyTxt && strings.Contains(snapText, "text:") {
				t.Fatalf("snapshot body fallback not suppressed: %q", snapText)
			}
			rawVal, err := vm.RunString(`JSON.stringify(globalThis.__personaSemanticRaw)`)
			if err != nil {
				t.Fatal(err)
			}
			rawJSON := rawVal.String()
			if strings.Contains(rawJSON, "SECRET") {
				t.Fatalf("semantic raw leaked secure text: %s", rawJSON)
			}
			var raw cdpSemanticRaw
			if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
				t.Fatal(err)
			}
			if len(raw.Elements) != tc.wantElements {
				t.Fatalf("semantic elements = %d, want %d: %+v", len(raw.Elements), tc.wantElements, raw.Elements)
			}
			if tc.wantElements > 0 && raw.Elements[0].Secure != tc.wantSecure {
				t.Fatalf("secure flag = %v, want %v: %+v", raw.Elements[0].Secure, tc.wantSecure, raw.Elements[0])
			}
			if tc.wantElements > 0 && raw.Elements[0].Role != tc.wantRole {
				t.Fatalf("role = %q, want %q", raw.Elements[0].Role, tc.wantRole)
			}
			elems, _ := cdpTestTreeElements(raw)
			treeJSON, _ := json.Marshal(&proto.PersonaControlTree{Revision: 1, Elements: elems})
			if strings.Contains(string(treeJSON), "SECRET") {
				t.Fatalf("semantic tree leaked secure text: %s", treeJSON)
			}
			if tc.wantElements > 0 && !elems[0].Secure {
				t.Fatalf("visible secure tree element not secure: %+v", elems[0])
			}
		})
	}
}

func TestCDPSnapshotExprRoleAttributeBoundedJS(t *testing.T) {
	script := `
var bigRole = "button " + new Array(4097).join("x");
var btn = __mk("button", { role: bigRole }, "Long role button", { left: 1, top: 2, width: 80, height: 24 });
var normal = __mk("button", { role: "BUTTON" }, "Normal", { left: 3, top: 4, width: 80, height: 24 });
globalThis.document = {
  title: "Role Cap",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "body", textContent: "body" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [btn, normal]; }
};
`
	vm := goja.New()
	if _, err := vm.RunString(cdpSecureBypassBaseJS + script); err != nil {
		t.Fatalf("stub failed: %v", err)
	}
	val, err := vm.RunString(cdpSnapshotExpr(false))
	if err != nil {
		t.Fatalf("snapshot expr failed: %v", err)
	}
	snapText := val.String()
	if strings.Contains(snapText, strings.Repeat("x", 100)) {
		t.Fatalf("snapshot line carried the unbounded role tail: %q", snapText)
	}
	rawVal, err := vm.RunString(`JSON.stringify(globalThis.__personaSemanticRaw)`)
	if err != nil {
		t.Fatal(err)
	}
	var raw cdpSemanticRaw
	if err := json.Unmarshal([]byte(rawVal.String()), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Elements) != 2 {
		t.Fatalf("elements = %d, want 2: %+v", len(raw.Elements), raw.Elements)
	}
	if len(raw.Elements[0].Role) > 64 {
		t.Fatalf("JS role length = %d, cap 64", len(raw.Elements[0].Role))
	}
	if !strings.HasPrefix(raw.Elements[0].Role, "button") {
		t.Fatalf("bounded role = %q, want button prefix", raw.Elements[0].Role)
	}
	if raw.Elements[1].Role != "button" {
		t.Fatalf("normal role = %q, want button", raw.Elements[1].Role)
	}
	elems, _ := cdpBuildSemanticElements(raw)
	for _, el := range elems {
		if len(el.Role) > cdpSemanticMaxRoleBytes {
			t.Fatalf("wire role = %d bytes, cap %d", len(el.Role), cdpSemanticMaxRoleBytes)
		}
	}
}

// TestCDPSnapshotExprRolePasswordTokenAfterBoundJS verifies the in-page extraction clips the role field but still
// marks the element secure when the password token appears after the clipped prefix, and never reads its inner text.
func TestCDPSnapshotExprRolePasswordTokenAfterBoundJS(t *testing.T) {
	script := `
var roleWithLatePassword = "button " + new Array(81).join("x") + " password";
var btn = __mk("button", { role: roleWithLatePassword }, "SECRET_LATE_ROLE_TEXT", { left: 1, top: 2, width: 80, height: 24 });
globalThis.document = {
  title: "Late Password Role",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_LATE_ROLE_BODY", textContent: "SECRET_LATE_ROLE_BODY" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [btn]; }
};
`
	vm := goja.New()
	if _, err := vm.RunString(cdpSecureBypassBaseJS + script); err != nil {
		t.Fatalf("stub failed: %v", err)
	}
	val, err := vm.RunString(cdpSnapshotExpr(false))
	if err != nil {
		t.Fatalf("snapshot expr failed: %v", err)
	}
	snapText := val.String()
	if strings.Contains(snapText, "password") {
		t.Fatalf("snapshot carried the past-bound password token: %q", snapText)
	}
	if strings.Contains(snapText, "SECRET") {
		t.Fatalf("snapshot leaked secure inner text: %q", snapText)
	}
	rawVal, err := vm.RunString(`JSON.stringify(globalThis.__personaSemanticRaw)`)
	if err != nil {
		t.Fatal(err)
	}
	var raw cdpSemanticRaw
	if err := json.Unmarshal([]byte(rawVal.String()), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Elements) != 1 {
		t.Fatalf("elements = %d, want 1: %+v", len(raw.Elements), raw.Elements)
	}
	el := raw.Elements[0]
	if len(el.Role) > 64 || strings.Contains(el.Role, "password") {
		t.Fatalf("JS role = %q (len %d), want <=64 and no password token", el.Role, len(el.Role))
	}
	if !el.Secure {
		t.Fatalf("JS Secure = false for late password role: %+v", el)
	}
	elems, _ := cdpBuildSemanticElements(raw)
	if len(elems) != 1 || !elems[0].Secure || len(elems[0].Role) > cdpSemanticMaxRoleBytes {
		t.Fatalf("Go element = %+v", elems)
	}
	treeJSON, _ := json.Marshal(&proto.PersonaControlTree{Revision: 1, Elements: elems})
	if strings.Contains(string(treeJSON), "SECRET") || strings.Contains(string(treeJSON), "password") {
		t.Fatalf("semantic tree leaked late role/text: %s", treeJSON)
	}
}

func TestCDPSnapshotExprLabelledBySecureReferenceRedacted(t *testing.T) {
	cases := []struct {
		name         string
		script       string
		wantElements int
	}{
		{
			name: "aria-labelledby pointing at secure role node skips its text",
			script: `
var button = __mk("button", { role: "button", "aria-labelledby": "secret" }, "", { left: 1, top: 2, width: 80, height: 24 });
var secret = __mk("div", { id: "secret", role: "password" }, "SECRET_LABELLEDBY_DIRECT", { left: 2, top: 3, width: 30, height: 40 });
globalThis.document = {
  title: "LabelledBy Direct",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_LABELLEDBY_BODY", textContent: "SECRET_LABELLEDBY_BODY" },
  activeElement: null,
  getElementById: function(id) { return id === "secret" ? secret : null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [button, secret]; }
};
`,
			wantElements: 2,
		},
		{
			name: "aria-labelledby container with secure descendant skips its text",
			script: `
var button = __mk("button", { role: "button", "aria-labelledby": "lbl" }, "", { left: 1, top: 2, width: 80, height: 24 });
var secretChild = __mk("span", { role: "password" }, "SECRET_SUBTREE_CHILD", { left: 2, top: 3, width: 30, height: 40 });
var lbl = __mk("span", { id: "lbl" }, "SECRET_SUBTREE_LABEL_TEXT", { left: 3, top: 4, width: 20, height: 10 });
lbl.querySelectorAll = function(sel) {
  var s = String(sel).toLowerCase();
  return s.indexOf("password") >= 0 || s.indexOf("[role]") >= 0 ? [secretChild] : [];
};
globalThis.document = {
  title: "LabelledBy Subtree",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_SUBTREE_BODY", textContent: "SECRET_SUBTREE_BODY" },
  activeElement: null,
  getElementById: function(id) { return id === "lbl" ? lbl : null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [button, secretChild]; }
};
`,
			wantElements: 2,
		},
		{
			name: "label for wrapper with secure descendant skips its text",
			script: `
var field = __mk("input", { id: "field", type: "text" }, "", { left: 1, top: 2, width: 80, height: 24 });
var secretChild = __mk("span", { role: "password" }, "SECRET_LABELFOR_CHILD", { left: 2, top: 3, width: 30, height: 40 });
var lbl = __mk("label", { "for": "field" }, "SECRET_LABELFOR_TEXT", { left: 3, top: 4, width: 20, height: 10 });
lbl.querySelectorAll = function(sel) {
  var s = String(sel).toLowerCase();
  return s.indexOf("password") >= 0 || s.indexOf("[role]") >= 0 ? [secretChild] : [];
};
globalThis.document = {
  title: "LabelFor Subtree",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_LABELFOR_BODY", textContent: "SECRET_LABELFOR_BODY" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function(sel) { return String(sel).indexOf("label[for=") >= 0 ? lbl : null; },
  querySelectorAll: function() { return [field, secretChild]; }
};
`,
			wantElements: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vm := goja.New()
			if _, err := vm.RunString(cdpSecureBypassBaseJS + tc.script); err != nil {
				t.Fatalf("stub failed: %v", err)
			}
			val, err := vm.RunString(cdpSnapshotExpr(false))
			if err != nil {
				t.Fatalf("snapshot expr failed: %v", err)
			}
			snapText := val.String()
			if strings.Contains(snapText, "SECRET") {
				t.Fatalf("snapshot leaked secure text: %q", snapText)
			}
			if strings.Contains(snapText, "text:") {
				t.Fatalf("snapshot body fallback not suppressed: %q", snapText)
			}
			rawVal, err := vm.RunString(`JSON.stringify(globalThis.__personaSemanticRaw)`)
			if err != nil {
				t.Fatal(err)
			}
			rawJSON := rawVal.String()
			if strings.Contains(rawJSON, "SECRET") {
				t.Fatalf("semantic raw leaked secure text: %s", rawJSON)
			}
			var raw cdpSemanticRaw
			if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
				t.Fatal(err)
			}
			if len(raw.Elements) != tc.wantElements {
				t.Fatalf("semantic elements = %d, want %d: %+v", len(raw.Elements), tc.wantElements, raw.Elements)
			}
			secureCount := 0
			for _, el := range raw.Elements {
				if el.Secure {
					secureCount++
				}
				if strings.Contains(el.Title, "SECRET") {
					t.Fatalf("semantic element title leaked: %+v", el)
				}
			}
			if secureCount == 0 {
				t.Fatalf("expected secure element in tree: %+v", raw.Elements)
			}
			elems, _ := cdpTestTreeElements(raw)
			treeJSON, _ := json.Marshal(&proto.PersonaControlTree{Revision: 1, Elements: elems})
			if strings.Contains(string(treeJSON), "SECRET") {
				t.Fatalf("semantic tree leaked secure text: %s", treeJSON)
			}
		})
	}
}

func TestCDPSemanticScriptSnapshotDoesNotAdvanceLookBaseline(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()
	if _, err := Call(ctx, json.RawMessage(`{"session":"baseline-sess","probe":true}`)); err != nil {
		t.Fatalf("probe: %v", err)
	}
	tid := cdpSessions.get("baseline-sess").pages["p1"]
	state1 := `{"window":{"x":0,"y":0,"width":1280,"height":800,"scale":1},"elements":[` +
		`{"n":1,"role":"button","title":"Save","identifier":"save","enabled":true,"x":1,"y":2,"width":3,"height":4,"path":"body:1/button:1#save"},` +
		`{"n":2,"role":"link","title":"Docs","identifier":"docs","enabled":true,"x":5,"y":6,"width":7,"height":8,"path":"body:1/a:1#docs"}]}`
	state2 := `{"window":{"x":0,"y":0,"width":1280,"height":800,"scale":1},"elements":[` +
		`{"n":1,"role":"button","title":"Save","identifier":"save","enabled":true,"x":1,"y":2,"width":3,"height":4,"path":"body:1/button:1#save"},` +
		`{"n":2,"role":"textbox","title":"Email","identifier":"email","enabled":true,"x":9,"y":10,"width":11,"height":12,"path":"body:1/input:1#email"}]}`
	fake.mu.Lock()
	fake.targets[tid].snapshot = "[ref=1] button \"Save\"\n[ref=2] link \"Docs\""
	fake.targets[tid].semanticRaw = state1
	fake.mu.Unlock()

	decode := func(res *proto.ComputerResult) *proto.PersonaControlTree {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal(res.Output, &out); err != nil {
			t.Fatalf("unmarshal look output: %v (%s)", err, string(res.Output))
		}
		raw, _ := json.Marshal(out["semantic_tree"])
		var tree proto.PersonaControlTree
		if err := json.Unmarshal(raw, &tree); err != nil {
			t.Fatalf("unmarshal tree: %v", err)
		}
		return &tree
	}

	baseRev := cdpSemanticHistory.evictedRevFloor + 1
	look1, err := Call(ctx, json.RawMessage(`{"session":"baseline-sess","look":true}`))
	if err != nil {
		t.Fatalf("look 1: %v", err)
	}
	tree1 := decode(look1)
	if tree1.Revision != baseRev || len(tree1.Elements) != 2 {
		t.Fatalf("tree1 = %+v", tree1)
	}
	tree1Refs := cdpTestRefs(tree1.Elements)
	saveRef, docsRef := tree1Refs[0], tree1Refs[1]

	fake.mu.Lock()
	fake.targets[tid].snapshot = "[ref=1] button \"Save\"\n[ref=2] textbox \"Email\""
	fake.targets[tid].semanticRaw = state2
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		r, err := fc.callHostBinding(rctx, runnerSID, 1, "snapshot", "p1", map[string]any{})
		if err != nil {
			return nil, err
		}
		if !r.ok {
			return nil, fmt.Errorf("script snapshot failed: %s", string(r.payload))
		}
		return json.RawMessage(`{"value":"ok"}`), nil
	}
	fake.mu.Unlock()
	if _, err := Call(ctx, json.RawMessage(`{"session":"baseline-sess","script":"await page.snapshot(); return 'ok'"}`)); err != nil {
		t.Fatalf("script snapshot: %v", err)
	}
	if entry := cdpSemanticHistory.entries[cdpSemanticKey("baseline-sess", "p1")]; entry == nil || entry.revision != baseRev {
		t.Fatalf("script snapshot changed tracker entry: %+v, want revision %d", entry, baseRev)
	}

	look2, err := Call(ctx, json.RawMessage(`{"session":"baseline-sess","look":true}`))
	if err != nil {
		t.Fatalf("look 2: %v", err)
	}
	tree2 := decode(look2)
	if tree2.Revision != baseRev+1 {
		t.Fatalf("tree2 revision = %d, want %d", tree2.Revision, baseRev+1)
	}
	refs2 := cdpTestRefs(tree2.Elements)
	if len(refs2) != 2 || refs2[0] != saveRef {
		t.Fatalf("tree2 elements = %+v, want Save ref %q plus new Email", tree2.Elements, saveRef)
	}
	emailRef := refs2[1]
	if len(tree2.Changed) != 1 || tree2.Changed[0] != emailRef {
		t.Fatalf("tree2 changed = %v, want [%s]", tree2.Changed, emailRef)
	}
	if len(tree2.Removed) != 1 || tree2.Removed[0] != docsRef {
		t.Fatalf("tree2 removed = %v, want [%s]", tree2.Removed, docsRef)
	}
}

func TestCDPSnapshotExprSecureAncestorRedactsDescendants(t *testing.T) {
	cases := []struct {
		name          string
		script        string
		wantElements  int
		wantSecureAll bool
	}{
		{
			name: "aria-labelledby target inside secure ancestor skips its text",
			script: `
var container = __mk("div", { role: "password", id: "vault" }, "SECRET_ANCESTOR_CONTAINER", { left: 1, top: 2, width: 40, height: 50 });
var inner = __mk("span", { id: "inner" }, "SECRET_ANCESTOR_LABEL_TEXT", { left: 2, top: 3, width: 20, height: 10 });
inner.parentElement = container;
var button = __mk("button", { role: "button", "aria-labelledby": "inner" }, "", { left: 5, top: 6, width: 80, height: 24 });
globalThis.document = {
  title: "Secure Ancestor Label",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_ANCESTOR_BODY", textContent: "SECRET_ANCESTOR_BODY" },
  activeElement: null,
  getElementById: function(id) { return id === "inner" ? inner : null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [container, button]; }
};
`,
			wantElements: 2,
		},
		{
			name: "interactive descendant inside secure ancestor cannot read its own text",
			script: `
var container = __mk("div", { role: "password", id: "vault" }, "SECRET_CONTAINER_TEXT", { left: 1, top: 2, width: 40, height: 50 });
var child = __mk("button", { role: "button" }, "SECRET_CHILD_BUTTON_TEXT", { left: 5, top: 6, width: 80, height: 24 });
child.parentElement = container;
globalThis.document = {
  title: "Secure Ancestor Child",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_CHILD_BODY", textContent: "SECRET_CHILD_BODY" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [container, child]; }
};
`,
			wantElements:  2,
			wantSecureAll: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vm := goja.New()
			if _, err := vm.RunString(cdpSecureBypassBaseJS + tc.script); err != nil {
				t.Fatalf("stub failed: %v", err)
			}
			val, err := vm.RunString(cdpSnapshotExpr(false))
			if err != nil {
				t.Fatalf("snapshot expr failed: %v", err)
			}
			snapText := val.String()
			if strings.Contains(snapText, "SECRET") {
				t.Fatalf("snapshot leaked secure ancestor text: %q", snapText)
			}
			if strings.Contains(snapText, "text:") {
				t.Fatalf("snapshot body fallback not suppressed: %q", snapText)
			}
			rawVal, err := vm.RunString(`JSON.stringify(globalThis.__personaSemanticRaw)`)
			if err != nil {
				t.Fatal(err)
			}
			rawJSON := rawVal.String()
			if strings.Contains(rawJSON, "SECRET") {
				t.Fatalf("semantic raw leaked secure ancestor text: %s", rawJSON)
			}
			var raw cdpSemanticRaw
			if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
				t.Fatal(err)
			}
			if len(raw.Elements) != tc.wantElements {
				t.Fatalf("semantic elements = %d, want %d: %+v", len(raw.Elements), tc.wantElements, raw.Elements)
			}
			secureCount := 0
			for _, el := range raw.Elements {
				if el.Secure {
					secureCount++
				}
				if strings.Contains(el.Title, "SECRET") {
					t.Fatalf("semantic element title leaked: %+v", el)
				}
			}
			if tc.wantSecureAll && secureCount != len(raw.Elements) {
				t.Fatalf("secure element count = %d, want %d: %+v", secureCount, len(raw.Elements), raw.Elements)
			}
			if secureCount == 0 {
				t.Fatalf("expected at least one secure element: %+v", raw.Elements)
			}
			elems, _ := cdpTestTreeElements(raw)
			treeJSON, _ := json.Marshal(&proto.PersonaControlTree{Revision: 1, Elements: elems})
			if strings.Contains(string(treeJSON), "SECRET") {
				t.Fatalf("semantic tree leaked secure ancestor text: %s", treeJSON)
			}
			if tc.wantSecureAll {
				for _, el := range elems {
					if !el.Secure {
						t.Fatalf("descendant of secure ancestor not marked secure: %+v", el)
					}
				}
			}
		})
	}
}

func TestCDPSnapshotExprSecureAncestorDeepNesting(t *testing.T) {
	cases := []struct {
		name           string
		script         string
		wantElements   int
		wantSecureRefs int
	}{
		{
			name: "aria-labelledby target more than 64 levels below secure container skips text",
			script: `
var container = __mk("div", { role: "password", id: "vault" }, "SECRET_DEEP_CONTAINER", { left: 1, top: 2, width: 40, height: 50 });
var deep = __mk("span", { id: "deep" }, "SECRET_DEEP_LABEL_TEXT", { left: 2, top: 3, width: 20, height: 10 });
var cur = deep;
for (var i = 0; i < 70; i++) {
  var parent = __mk("div", {}, "", { left: 0, top: 0, width: 10, height: 10 });
  cur.parentElement = parent;
  cur = parent;
}
cur.parentElement = container;
var button = __mk("button", { role: "button", "aria-labelledby": "deep" }, "", { left: 5, top: 6, width: 80, height: 24 });
globalThis.document = {
  title: "Deep Secure Ancestor Label",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_DEEP_BODY", textContent: "SECRET_DEEP_BODY" },
  activeElement: null,
  getElementById: function(id) { return id === "deep" ? deep : null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [container, button]; }
};
`,
			wantElements:   2,
			wantSecureRefs: 1,
		},
		{
			name: "interactive button more than 64 levels below secure container is secure and hides text",
			script: `
var container = __mk("div", { role: "PASSWORD", id: "vault" }, "SECRET_DEEP_CONTAINER_TEXT", { left: 1, top: 2, width: 40, height: 50 });
var child = __mk("button", { role: "button" }, "SECRET_DEEP_CHILD_TEXT", { left: 5, top: 6, width: 80, height: 24 });
var cur = child;
for (var i = 0; i < 70; i++) {
  var parent = __mk("div", {}, "", { left: 0, top: 0, width: 10, height: 10 });
  cur.parentElement = parent;
  cur = parent;
}
cur.parentElement = container;
globalThis.document = {
  title: "Deep Secure Ancestor Child",
  documentElement: { nodeType: 1, tagName: "HTML" },
  body: { innerText: "SECRET_DEEP_CHILD_BODY", textContent: "SECRET_DEEP_CHILD_BODY" },
  activeElement: null,
  getElementById: function() { return null; },
  querySelector: function() { return null; },
  querySelectorAll: function() { return [container, child]; }
};
`,
			wantElements:   2,
			wantSecureRefs: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vm := goja.New()
			if _, err := vm.RunString(cdpSecureBypassBaseJS + tc.script); err != nil {
				t.Fatalf("stub failed: %v", err)
			}
			val, err := vm.RunString(cdpSnapshotExpr(false))
			if err != nil {
				t.Fatalf("snapshot expr failed: %v", err)
			}
			snapText := val.String()
			if strings.Contains(snapText, "SECRET") {
				t.Fatalf("snapshot leaked deep secure ancestor text: %q", snapText)
			}
			if strings.Contains(snapText, "text:") {
				t.Fatalf("snapshot body fallback not suppressed: %q", snapText)
			}
			rawVal, err := vm.RunString(`JSON.stringify(globalThis.__personaSemanticRaw)`)
			if err != nil {
				t.Fatal(err)
			}
			rawJSON := rawVal.String()
			if strings.Contains(rawJSON, "SECRET") {
				t.Fatalf("semantic raw leaked deep secure ancestor text: %s", rawJSON)
			}
			var raw cdpSemanticRaw
			if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
				t.Fatal(err)
			}
			if len(raw.Elements) != tc.wantElements {
				t.Fatalf("semantic elements = %d, want %d: %+v", len(raw.Elements), tc.wantElements, raw.Elements)
			}
			secureCount := 0
			for _, el := range raw.Elements {
				if el.Secure {
					secureCount++
				}
				if strings.Contains(el.Title, "SECRET") {
					t.Fatalf("semantic element title leaked: %+v", el)
				}
			}
			if secureCount != tc.wantSecureRefs {
				t.Fatalf("secure element count = %d, want %d: %+v", secureCount, tc.wantSecureRefs, raw.Elements)
			}
			elems, _ := cdpTestTreeElements(raw)
			treeJSON, _ := json.Marshal(&proto.PersonaControlTree{Revision: 1, Elements: elems})
			if strings.Contains(string(treeJSON), "SECRET") {
				t.Fatalf("semantic tree leaked deep secure ancestor text: %s", treeJSON)
			}
			treeSecure := 0
			for _, el := range elems {
				if el.Secure {
					treeSecure++
				}
			}
			if treeSecure != tc.wantSecureRefs {
				t.Fatalf("tree secure count = %d, want %d: %+v", treeSecure, tc.wantSecureRefs, elems)
			}
		})
	}
}
