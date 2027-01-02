package settle

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestNormalizeMainSpaceNames(t *testing.T) {
	if got := NormalizeMainSpaceNames(nil); !reflect.DeepEqual(got, []string{"main"}) {
		t.Fatalf("empty names = %v, want [main]", got)
	}
	got := NormalizeMainSpaceNames([]string{" Main ", "home", "HOME", "main"})
	want := []string{"home", "main"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalized names = %v, want %v", got, want)
	}
}

func TestKnownProjectsFromKB(t *testing.T) {
	if got := KnownProjectsFromKB(nil); got != nil {
		t.Fatalf("empty KB projects = %v, want nil", got)
	}
	got := KnownProjectsFromKB([]entry.KBProject{
		{ID: "kb-1", Name: "Garden Beds", Aliases: []string{"beds", " "}},
		{ID: "kb-2", Name: " Pantry Shelves "},
	})
	want := []string{"kb-1", "Garden Beds", "beds", "kb-2", "Pantry Shelves"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("KnownProjectsFromKB = %v, want %v", got, want)
	}
}

func TestClaimsEffectiveValidTimeAndAllExpired(t *testing.T) {
	// 1. Mixed open group + expired group: union is open (nil), not expired.
	cMixed := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-greenhouse"), Ss: entry.ClaimStated, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-ev1a", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-greenhouse")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-pantry"), Ss: entry.ClaimStated},
			unit: "chats/synth-ev1b", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-pantry")},
		},
	)
	vt, expired, notYet := ClaimsEffectiveValidTime(ReadClaims(cMixed, ClaimsContext{ID: "synth-ev-mixed"}), nil, "2026-12-15")
	if vt != nil || expired || notYet {
		t.Fatalf("mixed open+expired: vt=%+v expired=%v notYet=%v, want nil/false/false", vt, expired, notYet)
	}

	// 2. All groups expired at different dates: union takes max end and expires after max end.
	cBothEnd := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-greenhouse"), Ss: entry.ClaimStated, T: &entry.ClaimTime{F: "2026-12-01", U: "2026-12-10"}},
			unit: "chats/synth-ev2a", day: "2026-11-28", rows: []entry.ClaimCoord{wsRow("project-greenhouse")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-pantry"), Ss: entry.ClaimStated, T: &entry.ClaimTime{F: "2026-12-05", U: "2026-12-20"}},
			unit: "chats/synth-ev2b", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-pantry")},
		},
	)
	rBoth := ReadClaims(cBothEnd, ClaimsContext{ID: "synth-ev-both"})
	vt, expired, notYet = ClaimsEffectiveValidTime(rBoth, nil, "2026-12-15")
	wantVt := &entry.ValidTime{F: "2026-12-01", T: "2026-12-20"}
	if !reflect.DeepEqual(vt, wantVt) || expired || notYet {
		t.Fatalf("mid-window: vt=%+v expired=%v notYet=%v, want %+v/false/false", vt, expired, notYet, wantVt)
	}
	vt, expired, notYet = ClaimsEffectiveValidTime(rBoth, nil, "2026-12-20")
	if !reflect.DeepEqual(vt, wantVt) || !expired || notYet {
		t.Fatalf("past max end: vt=%+v expired=%v notYet=%v, want %+v/true/false", vt, expired, notYet, wantVt)
	}
	exp2, notYet2 := ClaimsAllExpired(rBoth, nil, "2026-12-20")
	if !exp2 || notYet2 {
		t.Fatalf("ClaimsAllExpired must match ClaimsEffectiveValidTime: expired=%v notYet=%v", exp2, notYet2)
	}

	// 3. Disjoint windows [Dec 1, Dec 10) and [Dec 20, Dec 30) at Dec 15:
	// union covers [Dec 1, Dec 30), and retirement must see notYetStarted (not expired).
	cDisjoint := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-greenhouse"), Ss: entry.ClaimStated, T: &entry.ClaimTime{F: "2026-12-01", U: "2026-12-10"}},
			unit: "chats/synth-ev3a", day: "2026-11-28", rows: []entry.ClaimCoord{wsRow("project-greenhouse")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-pantry"), Ss: entry.ClaimStated, T: &entry.ClaimTime{F: "2026-12-20", U: "2026-12-30"}},
			unit: "chats/synth-ev3b", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-pantry")},
		},
	)
	vt, expired, notYet = ClaimsEffectiveValidTime(ReadClaims(cDisjoint, ClaimsContext{ID: "synth-ev-disjoint"}), nil, "2026-12-15")
	if !reflect.DeepEqual(vt, &entry.ValidTime{F: "2026-12-01", T: "2026-12-30"}) || expired || !notYet {
		t.Fatalf("disjoint gap: vt=%+v expired=%v notYet=%v, want [Dec1,Dec30)/false/true", vt, expired, notYet)
	}

	// 4. Expired group reopened by a later direct sighting without time stance:
	// union becomes open (nil) and active.
	cReopened := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-ev4a", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
		},
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-ev4b", day: "2026-12-12", rows: []entry.ClaimCoord{mainRow()},
		},
	)
	vt, expired, notYet = ClaimsEffectiveValidTime(ReadClaims(cReopened, ClaimsContext{ID: "synth-ev-reopened"}), nil, "2026-12-15")
	if vt != nil || expired || notYet {
		t.Fatalf("reopened entry: vt=%+v expired=%v notYet=%v, want nil/false/false", vt, expired, notYet)
	}

	// 5. Initially open group later narrowed with an explicit end date:
	// union carries the later end date and expires after it.
	cLaterEnd := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-ev5a", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
		},
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-ev5b", day: "2026-12-05", rows: []entry.ClaimCoord{mainRow()},
		},
	)
	vt, expired, notYet = ClaimsEffectiveValidTime(ReadClaims(cLaterEnd, ClaimsContext{ID: "synth-ev-later-end"}), nil, "2026-12-15")
	if !reflect.DeepEqual(vt, &entry.ValidTime{T: "2026-12-10"}) || !expired || notYet {
		t.Fatalf("later end entry: vt=%+v expired=%v notYet=%v, want {T:2026-12-10}/true/false", vt, expired, notYet)
	}
}

func TestCheckHubSystemMappingAndFoldForWireForHub(t *testing.T) {
	for _, id := range []string{"", " ", "persona", "Persona"} {
		if err := CheckHubSystemMapping(id); err != nil {
			t.Fatalf("CheckHubSystemMapping(%q) unexpected error: %v", id, err)
		}
	}
	if err := CheckHubSystemMapping("other-hub"); !errors.Is(err, ErrHubSystemMismatch) {
		t.Fatalf("CheckHubSystemMapping(other-hub) = %v, want ErrHubSystemMismatch", err)
	}
	c := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-hub-map", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
	})
	r := ReadClaims(c, ClaimsContext{ID: "synth-hub-map"})
	wOK, err := FoldForWireForHub(r, nil, "2026-12-15", false, "persona")
	if err != nil || wOK.NoSend {
		t.Fatalf("FoldForWireForHub(persona) = (%+v, %v), want sendable without error", wOK, err)
	}
	wBad, err := FoldForWireForHub(r, nil, "2026-12-15", false, "other-hub")
	if !errors.Is(err, ErrHubSystemMismatch) || !wBad.NoSend {
		t.Fatalf("FoldForWireForHub(other-hub) = (%+v, %v), want NoSend + ErrHubSystemMismatch", wBad, err)
	}
}

func TestContractTopEntriesPrunesCoveredMembers(t *testing.T) {
	leaf := &entry.Entry{ID: "synth-leaf", Status: entry.Stable, Grain: entry.Action}
	inner := &entry.Entry{ID: "synth-inner", Status: entry.Stable, Grain: entry.Class, Members: []string{leaf.ID}}
	outer := &entry.Entry{ID: "synth-outer", Status: entry.Stable, Grain: entry.Abstract, Members: []string{inner.ID}}
	standalone := &entry.Entry{ID: "synth-alone", Status: entry.Stable, Grain: entry.Action}
	byID := map[string]*entry.Entry{
		leaf.ID:       leaf,
		inner.ID:      inner,
		outer.ID:      outer,
		standalone.ID: standalone,
	}
	lookup := func(id string) *entry.Entry { return byID[id] }

	// Two-level [inner, leaf, standalone] contracts to [inner, standalone]
	// because inner reads leaf directly at depth 2.
	gotTwo := ContractTopEntries([]*entry.Entry{inner, leaf, standalone, leaf}, lookup)
	gotTwoIDs := make([]string, len(gotTwo))
	for i, e := range gotTwo {
		gotTwoIDs[i] = e.ID
	}
	wantTwoIDs := []string{inner.ID, standalone.ID}
	if !reflect.DeepEqual(gotTwoIDs, wantTwoIDs) {
		t.Fatalf("ContractTopEntries(two-level) = %v, want %v", gotTwoIDs, wantTwoIDs)
	}

	// Three-level [outer, inner, leaf, standalone] contracts to [outer, standalone]
	// because BuildContractMembers expands up to claimsMemberMaxDepth (6), so
	// outer reaches both inner and leaf directly.
	gotThree := ContractTopEntries([]*entry.Entry{outer, inner, leaf, standalone, leaf}, lookup)
	gotThreeIDs := make([]string, len(gotThree))
	for i, e := range gotThree {
		gotThreeIDs[i] = e.ID
	}
	wantThreeIDs := []string{outer.ID, standalone.ID}
	if !reflect.DeepEqual(gotThreeIDs, wantThreeIDs) {
		t.Fatalf("ContractTopEntries(three-level) = %v, want %v", gotThreeIDs, wantThreeIDs)
	}

	// [outer, leaf] contracts to [outer] because outer reaches leaf via inner within depth 6.
	gotSkip := ContractTopEntries([]*entry.Entry{outer, leaf}, lookup)
	gotSkipIDs := make([]string, len(gotSkip))
	for i, e := range gotSkip {
		gotSkipIDs[i] = e.ID
	}
	if !reflect.DeepEqual(gotSkipIDs, []string{outer.ID}) {
		t.Fatalf("ContractTopEntries(outer+leaf) = %v, want [%s]", gotSkipIDs, outer.ID)
	}

	// Standalone leaf without its container stays intact.
	gotSolo := ContractTopEntries([]*entry.Entry{leaf, standalone}, lookup)
	if len(gotSolo) != 2 || gotSolo[0].ID != leaf.ID || gotSolo[1].ID != standalone.ID {
		t.Fatalf("ContractTopEntries(solo) = %+v, want [leaf, standalone]", gotSolo)
	}
}

func TestContractTopEntriesThreeLevelChainDoesNotOverPrune(t *testing.T) {
	cLeaf := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-3lvl-leaf", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
	})
	leaf := &entry.Entry{
		ID: "synth-3lvl-leaf", Status: entry.Stable, Grain: entry.Action,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-3lvl-leaf", Day: "2026-12-01", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf}},
		Claims:   cLeaf,
	}
	leaf.Claims.SetSeen(leaf.Evidence)
	cls := &entry.Entry{ID: "synth-3lvl-class", Status: entry.Stable, Grain: entry.Class, Members: []string{leaf.ID}}
	abs := &entry.Entry{ID: "synth-3lvl-abstract", Status: entry.Stable, Grain: entry.Abstract, Members: []string{cls.ID}}
	byID := map[string]*entry.Entry{leaf.ID: leaf, cls.ID: cls, abs.ID: abs}
	lookup := func(id string) *entry.Entry { return byID[id] }

	tops := ContractTopEntries([]*entry.Entry{abs, cls, leaf}, lookup)
	gotTopIDs := make([]string, len(tops))
	for i, e := range tops {
		gotTopIDs[i] = e.ID
	}
	wantTopIDs := []string{abs.ID}
	if !reflect.DeepEqual(gotTopIDs, wantTopIDs) {
		t.Fatalf("ContractTopEntries([A,C,L]) = %v, want %v", gotTopIDs, wantTopIDs)
	}

	members := BuildContractMembers(tops, lookup, nil, nil, true)
	r := ReadClaimsMembers(members, ClaimsContext{ID: "synth-3lvl-line"})
	if len(r.Groups) != 1 || r.NoGroupReason != NoGroupNone {
		t.Fatalf("ReadClaimsMembers([A]) groups=%d reason=%q, want 1/none (must reach leaf L through C)", len(r.Groups), r.NoGroupReason)
	}
	w := FoldForWire(r, nil, "2026-12-15", false)
	if w.NoSend || w.Where.Mode != WireModeAny {
		t.Fatalf("FoldForWire([A,C,L]) = (NoSend=%v Reason=%q Where=%+v), want NoSend=false Where.Mode=any", w.NoSend, w.NoSendReason, w.Where)
	}
}

func TestDefaultCorrectionGroupIDPreservesSplitSiblingID(t *testing.T) {
	if got := DefaultCorrectionGroupID("synth-sib-ap2"); got != "synth-sib-ap2" {
		t.Fatalf("DefaultCorrectionGroupID(synth-sib-ap2) = %q, want synth-sib-ap2", got)
	}
	if got := DefaultCorrectionGroupID("  synth-sib-ap2  "); got != "synth-sib-ap2" {
		t.Fatalf("DefaultCorrectionGroupID(trimmed) = %q, want synth-sib-ap2", got)
	}
	ev := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At:        "2026-12-02T00:00:00Z",
		Type:      ApplicabilityNotHere,
		Group:     DefaultCorrectionGroupID("synth-sib-ap2"),
		Dimension: CorrectionDimensionPlace,
		Place:     &Place{System: SystemPersona, Project: "project-compost"},
		By:        ApplicabilityByUser,
		Basis:     ApplicabilityBasis{Kind: BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-sib", Day: "2026-12-02", N: 1},
	})
	if ev.Group != "synth-sib-ap2" {
		t.Fatalf("written event Group = %q, want synth-sib-ap2", ev.Group)
	}
	idx := NewApplicabilityCorrectionIndex([]ApplicabilityLogEvent{ev})
	gotAp2 := idx.Select("synth-sib-ap2", DefaultCorrectionGroupID)
	if len(gotAp2) != 1 || gotAp2[0].Event.ID != ev.ID {
		t.Fatalf("idx.Select(synth-sib-ap2) = %+v, want [%s]", gotAp2, ev.ID)
	}
	gotBase := idx.Select("synth-sib", DefaultCorrectionGroupID)
	if len(gotBase) != 0 {
		t.Fatalf("idx.Select(synth-sib) must not claim synth-sib-ap2 event, got %+v", gotBase)
	}
	selAp2, _ := SelectClaimsCorrections([]ApplicabilityLogEvent{ev}, "synth-sib-ap2", DefaultCorrectionGroupID)
	if len(selAp2) != 1 || selAp2[0].Event.ID != ev.ID {
		t.Fatalf("SelectClaimsCorrections(synth-sib-ap2) = %+v, want [%s]", selAp2, ev.ID)
	}
	selBase, _ := SelectClaimsCorrections([]ApplicabilityLogEvent{ev}, "synth-sib", DefaultCorrectionGroupID)
	if len(selBase) != 0 {
		t.Fatalf("SelectClaimsCorrections(synth-sib) must not claim synth-sib-ap2 event, got %+v", selBase)
	}
}

func TestReadingHasUserPartialExclusion(t *testing.T) {
	c := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-upe", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
	})
	// 1. User place partial exclusion -> true, reason=where.
	userWhere := []ClaimsCorrection{{Event: ApplicabilityCorrection{
		ID: "u-w", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
		Dimension: CorrectionDimensionPlace, DirectUser: true,
		Place: &Place{System: SystemPersona, Project: "project-compost"},
	}}}
	rWhere := ReadClaims(c, ClaimsContext{ID: "synth-upe-w", Corrections: userWhere})
	if ok, reason := ReadingHasUserPartialExclusion(rWhere, userWhere, "2026-12-15"); !ok || reason != UserPartialExclusionWhere {
		t.Fatalf("user place exclusion = (%v, %q), want (true, %q)", ok, reason, UserPartialExclusionWhere)
	}

	// 2. User actor partial exclusion -> true, reason=who.
	userWho := []ClaimsCorrection{{Event: ApplicabilityCorrection{
		ID: "u-a", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
		Dimension: CorrectionDimensionActor, DirectUser: true, Actor: ActorWorker,
	}}}
	rWho := ReadClaims(c, ClaimsContext{ID: "synth-upe-a", Corrections: userWho})
	if ok, reason := ReadingHasUserPartialExclusion(rWho, userWho, "2026-12-15"); !ok || reason != UserPartialExclusionWho {
		t.Fatalf("user actor exclusion = (%v, %q), want (true, %q)", ok, reason, UserPartialExclusionWho)
	}

	// 3. Partial time expiry across direct groups (group 1 expired at 2026-12-10,
	// group 2 open at 2026-12-15) -> true, reason=user_partial_exclusion_when.
	cWhen := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-compost"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-upe-t1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-compost")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-garden"), Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-upe-t2", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-garden")},
		},
	)
	rWhen := ReadClaims(cWhen, ClaimsContext{ID: "synth-upe-t", KnownProjects: []string{"project-compost", "project-garden"}})
	if ok, reason := ReadingHasUserPartialExclusion(rWhen, nil, "2026-12-15"); !ok || reason != UserPartialExclusionWhen {
		t.Fatalf("partial time expiry = (%v, %q), want (true, %q)", ok, reason, UserPartialExclusionWhen)
	}

	// 4. Reading-grade-only place restriction -> false (allowed to widen).
	readingWhere := []ClaimsCorrection{{
		Reading: true,
		Event: ApplicabilityCorrection{
			ID: "r-w", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
			Dimension: CorrectionDimensionPlace, DirectUser: false,
			Place: &Place{System: SystemPersona, Project: "project-compost"},
		},
	}}
	rReading := ReadClaims(c, ClaimsContext{ID: "synth-upe-r", Corrections: readingWhere})
	if ok, reason := ReadingHasUserPartialExclusion(rReading, readingWhere, "2026-12-15"); ok || reason != "" {
		t.Fatalf("reading-grade place exclusion = (%v, %q), want (false, empty)", ok, reason)
	}

	// 5. Reading-grade-only actor restriction -> false (allowed to widen).
	readingWho := []ClaimsCorrection{{
		Reading: true,
		Event: ApplicabilityCorrection{
			ID: "r-a", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
			Dimension: CorrectionDimensionActor, DirectUser: false, Actor: ActorWorker,
		},
	}}
	rReadingWho := ReadClaims(c, ClaimsContext{ID: "synth-upe-rw", Corrections: readingWho})
	if ok, reason := ReadingHasUserPartialExclusion(rReadingWho, readingWho, "2026-12-15"); ok || reason != "" {
		t.Fatalf("reading-grade actor exclusion = (%v, %q), want (false, empty)", ok, reason)
	}
}

func TestReadingHasUserPartialExclusionGroupGradingCases(t *testing.T) {
	// 1. Inferred group (D=false) time window causing partial expiry with empty
	// log -> reading-grade -> false (must emit normally when wire unavailable).
	cInfWhen := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-compost"), Ss: entry.ClaimStated, D: false, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-gg-iw1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-compost")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-garden"), Ss: entry.ClaimStated, D: false},
			unit: "chats/synth-gg-iw2", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-garden")},
		},
	)
	rInfWhen := ReadClaims(cInfWhen, ClaimsContext{ID: "synth-gg-inf-when", KnownProjects: []string{"project-compost", "project-garden"}})
	if ok, reason := ReadingHasUserPartialExclusion(rInfWhen, nil, "2026-12-15"); ok || reason != "" {
		t.Fatalf("inferred partial expiry = (%v, %q), want (false, empty)", ok, reason)
	}

	// 2. Birth-channel (about_me) time window differing across occasions -> user-grade -> true (when).
	cAboutWhen := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-compost"), Ss: entry.ClaimStated, B: entry.ClaimBornAboutMe, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "about/me", day: "2026-12-01", rows: []entry.ClaimCoord{{S: entry.SrcAbout, Ws: "project-compost", Ro: "user"}},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimDefaulted, B: entry.ClaimBornAboutMe},
			unit: "about/me", day: "2026-12-02", rows: []entry.ClaimCoord{{S: entry.SrcAbout, Ro: "user"}},
		},
	)
	rAboutWhen := ReadClaims(cAboutWhen, ClaimsContext{ID: "synth-gg-about-when", KnownProjects: []string{"project-compost"}})
	if ok, reason := ReadingHasUserPartialExclusion(rAboutWhen, nil, "2026-12-15"); !ok || reason != UserPartialExclusionWhen {
		t.Fatalf("about_me differing windows = (%v, %q), want (true, %q)", ok, reason, UserPartialExclusionWhen)
	}

	// 3. Direct group with place limit ONLY (no log exclusions, no time diffs)
	// -> false (must emit normally when wire unavailable).
	cDirectPlace := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scProject("project-greenhouse"), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-gg-dp", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-greenhouse")},
	})
	rDirectPlace := ReadClaims(cDirectPlace, ClaimsContext{ID: "synth-gg-dp", KnownProjects: []string{"project-greenhouse"}})
	if ok, reason := ReadingHasUserPartialExclusion(rDirectPlace, nil, "2026-12-15"); ok || reason != "" {
		t.Fatalf("direct group place-only scope = (%v, %q), want (false, empty)", ok, reason)
	}

	// 4. Legacy entry (Claims=nil, Ss=legacy) with project scope -> false.
	eLegacy := &entry.Entry{
		ID: "synth-gg-legacy", Status: entry.Stable, Origin: entry.Behavior,
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-greenhouse"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-gg-leg", Day: "2026-12-01",
			Workspace: "project-greenhouse", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf,
		}},
	}
	rLegacy := ReadEntryClaims(eLegacy, nil, "", ClaimsContext{ID: eLegacy.ID, KnownProjects: []string{"project-greenhouse"}})
	if ok, reason := ReadingHasUserPartialExclusion(rLegacy, nil, "2026-12-15"); ok || reason != "" {
		t.Fatalf("legacy project-scoped entry = (%v, %q), want (false, empty)", ok, reason)
	}

	// 5. Pure seed group limited to a project (both external and persona) ->
	// true with separate seed-scope reason "seed_limited_scope_where" (never
	// mixed into user_partial_exclusion_where).
	seedRow := entry.ClaimCoord{S: "seed"}
	cSeedExtProj := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scProject("project-archive"), Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed},
		unit: "seed/legacy-platform/synth-s1", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow},
	})
	rSeedExtProj := ReadClaims(cSeedExtProj, ClaimsContext{ID: "synth-gg-seed-ext", KnownProjects: []string{"project-archive"}})
	if ok, reason := ReadingHasUserPartialExclusion(rSeedExtProj, nil, "2026-12-15"); !ok || reason != "seed_limited_scope_where" {
		t.Fatalf("external project-limited pure seed = (%v, %q), want (true, %q)", ok, reason, "seed_limited_scope_where")
	}

	cSeedPersonaProj := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scProject("project-greenhouse"), Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed},
		unit: "seed/persona/synth-s2", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow},
	})
	rSeedPersonaProj := ReadClaims(cSeedPersonaProj, ClaimsContext{ID: "synth-gg-seed-proj", KnownProjects: []string{"project-greenhouse"}})
	if ok, reason := ReadingHasUserPartialExclusion(rSeedPersonaProj, nil, "2026-12-15"); !ok || reason != "seed_limited_scope_where" {
		t.Fatalf("persona project-limited pure seed = (%v, %q), want (true, %q)", ok, reason, "seed_limited_scope_where")
	}

	// 6. Global persona confirmed seed -> false (emits normally).
	cSeedGlobal := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed},
		unit: "seed/persona/synth-s3", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow},
	})
	rSeedGlobal := ReadClaims(cSeedGlobal, ClaimsContext{ID: "synth-gg-seed-global"})
	if ok, reason := ReadingHasUserPartialExclusion(rSeedGlobal, nil, "2026-12-15"); ok || reason != "" {
		t.Fatalf("global persona confirmed seed = (%v, %q), want (false, empty)", ok, reason)
	}

	// 7. Pure seed time window is reading-grade: a global seed with a second
	// global group expiring at 2026-12-10 alongside an open seed group does NOT
	// trigger user_partial_exclusion_when.
	cSeedWhen := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "seed/persona/synth-sw1", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed},
			unit: "seed/persona/synth-sw2", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow},
		},
	)
	rSeedWhen := ReadClaims(cSeedWhen, ClaimsContext{ID: "synth-gg-seed-when"})
	if ok, reason := ReadingHasUserPartialExclusion(rSeedWhen, nil, "2026-12-15"); ok || reason != "" {
		t.Fatalf("seed time window = (%v, %q), want (false, empty)", ok, reason)
	}
}

func TestReadingHasUserPartialExclusionWhenActiveAllAndTodoEnd(t *testing.T) {
	// 1. Two direct groups with differing windows (one open, one ending 2026-12-20):
	//    - at now=2026-12-05, ALL counting occasions are active locally -> (false, "");
	//    - at now=2026-12-25, one occasion is active and one is expired -> (true, user_partial_exclusion_when).
	cDiffActive := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-compost"), Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-wa-1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-compost")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-garden"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}},
			unit: "chats/synth-wa-2", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-garden")},
		},
	)
	rDiffActive := ReadClaims(cDiffActive, ClaimsContext{ID: "synth-wa-diff", KnownProjects: []string{"project-compost", "project-garden"}})
	if ok, reason := ReadingHasUserPartialExclusion(rDiffActive, nil, "2026-12-05"); ok || reason != "" {
		t.Fatalf("differing windows all currently active at 2026-12-05 = (%v, %q), want (false, empty)", ok, reason)
	}
	if ok, reason := ReadingHasUserPartialExclusion(rDiffActive, nil, "2026-12-25"); !ok || reason != UserPartialExclusionWhen {
		t.Fatalf("differing windows mixed active/expired at 2026-12-25 = (%v, %q), want (true, %q)", ok, reason, UserPartialExclusionWhen)
	}

	// 2. Direct group bounded by an unresolved to-do close event -> extension
	// cannot decide locally -> (true, user_partial_exclusion_when).
	cTodo := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{Todo: "todo-synth-open-1"}},
		unit: "chats/synth-wa-todo", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
	})
	rTodo := ReadClaims(cTodo, ClaimsContext{ID: "synth-wa-todo"})
	if ok, reason := ReadingHasUserPartialExclusion(rTodo, nil, "2026-12-05"); !ok || reason != UserPartialExclusionWhen {
		t.Fatalf("direct unresolved to-do bound = (%v, %q), want (true, %q)", ok, reason, UserPartialExclusionWhen)
	}
}

func TestMemberCycleAndMergeChainInBuildContractMembers(t *testing.T) {
	// 1. Direct two-node cycle A <-> B terminates cleanly without stack overflow.
	nodeA := &entry.Entry{ID: "synth-cyc-a", Status: entry.Stable, Grain: entry.Abstract, Members: []string{"synth-cyc-b"}}
	nodeB := &entry.Entry{ID: "synth-cyc-b", Status: entry.Stable, Grain: entry.Class, Members: []string{"synth-cyc-a"}}
	byID := map[string]*entry.Entry{nodeA.ID: nodeA, nodeB.ID: nodeB}
	lookup := func(id string) *entry.Entry { return byID[id] }

	tops := ContractTopEntries([]*entry.Entry{nodeA, nodeB}, lookup)
	if len(tops) != 1 || tops[0].ID != nodeA.ID {
		t.Fatalf("ContractTopEntries(cycle [A,B]) = %+v, want [A]", tops)
	}
	members := BuildContractMembers(tops, lookup, nil, nil, true)
	rCyc := ReadClaimsMembers(members, ClaimsContext{ID: "synth-cyc-line"})
	if rCyc.NoGroupReason != NoGroupUnstated || len(rCyc.Groups) != 1 {
		t.Fatalf("cyclic containers without leaf: reason=%q groups=%d", rCyc.NoGroupReason, len(rCyc.Groups))
	}

	// 2. Cycle A <-> B with a live leaf under B still reads the leaf's group.
	cLeaf := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scProject("project-greenhouse"), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-cyc-leaf", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-greenhouse")},
	})
	leaf := &entry.Entry{
		ID: "synth-cyc-leaf", Status: entry.Stable, Grain: entry.Action,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-cyc-leaf", Day: "2026-12-01", Workspace: "project-greenhouse", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf}},
		Claims:   cLeaf,
	}
	leaf.Claims.SetSeen(leaf.Evidence)
	nodeB.Members = []string{nodeA.ID, leaf.ID}
	byID[leaf.ID] = leaf
	rCycLeaf := ReadClaimsMembers(BuildContractMembers([]*entry.Entry{nodeA}, lookup, nil, nil, true), ClaimsContext{ID: "synth-cyc-leaf-line", KnownProjects: []string{"project-greenhouse"}})
	if rCycLeaf.NoGroupReason != NoGroupNone || len(rCycLeaf.Groups) != 1 {
		t.Fatalf("cyclic container with live leaf: reason=%q groups=%d, want none/1", rCycLeaf.NoGroupReason, len(rCycLeaf.Groups))
	}

	// 3. Seven-level chain preserves the 7th node in ContractTopEntries so deep
	// chains beyond claimsMemberMaxDepth are not over-pruned.
	chain := make([]*entry.Entry, 7)
	chain[6] = &entry.Entry{ID: "synth-depth-7", Status: entry.Stable, Grain: entry.Action, Claims: cLeaf, Evidence: leaf.Evidence}
	for i := 5; i >= 0; i-- {
		chain[i] = &entry.Entry{
			ID:      "synth-depth-" + string(rune('1'+i)),
			Status:  entry.Stable,
			Grain:   entry.Class,
			Members: []string{chain[i+1].ID},
		}
	}
	chainMap := map[string]*entry.Entry{}
	for _, e := range chain {
		chainMap[e.ID] = e
	}
	deepTops := ContractTopEntries(chain, func(id string) *entry.Entry { return chainMap[id] })
	if len(deepTops) != 2 || deepTops[0].ID != "synth-depth-1" || deepTops[1].ID != "synth-depth-7" {
		t.Fatalf("ContractTopEntries(7-level chain) = %+v, want [synth-depth-1, synth-depth-7]", deepTops)
	}
}

func makeBareGroupClaims(t *testing.T, k entry.ClaimKey, tr int) *entry.Claims {
	t.Helper()
	nk, _, err := entry.NormalizeClaimKey(k, "")
	if err != nil {
		t.Fatalf("NormalizeClaimKey: %v", err)
	}
	c := &entry.Claims{V: entry.ClaimsVersion, G: []entry.ClaimGroup{{ID: entry.ClaimGroupID(nk), K: nk, Tr: tr}}}
	c.SetSeen(nil)
	return c
}

func makeMemberClaims(t *testing.T, k entry.ClaimKey, ref string, coords ...entry.ClaimCoord) *entry.Claims {
	t.Helper()
	if k.Ss == "" {
		if len(k.Sc) > 0 {
			k.Ss = entry.ClaimStated
		} else {
			k.Ss = entry.ClaimDefaulted
		}
	}
	c := &entry.Claims{V: entry.ClaimsVersion}
	obs, err := entry.NewClaimObs(k, "", "", ref, "2026-12-01", false, coords)
	if err != nil {
		t.Fatalf("NewClaimObs(%s): %v", ref, err)
	}
	if _, err := c.Observe(obs); err != nil {
		t.Fatalf("Observe(%s): %v", ref, err)
	}
	return c
}

func makeEntryBackedMember(t *testing.T, id string, k entry.ClaimKey, ref string, coord entry.ClaimCoord, ev entry.Evidence, corrs ...ClaimsCorrection) ClaimsMember {
	t.Helper()
	c := makeMemberClaims(t, k, ref, coord)
	evs := []entry.Evidence{ev}
	c.SetSeen(evs)
	e := &entry.Entry{
		ID:       id,
		Status:   entry.Stable,
		Evidence: evs,
		Claims:   c,
	}
	return ClaimsMember{ID: id, Entry: e, Claims: c, Corrections: corrs}
}

func wrapInContainer(id string, children ...ClaimsMember) []ClaimsMember {
	return []ClaimsMember{{ID: id, Members: children}}
}

// rawMainReadClaimsMembers mirrors the pre-change ReadClaimsMembers path
// (without stripRestrictedSubMemberGroups) so tests can assert exact
// struct-level and fold-hash identity whenever any Ruling 6 condition fails.
func rawMainReadClaimsMembers(members []ClaimsMember, ctx ClaimsContext) ClaimsReading {
	ensureClaimsContextSets(&ctx)
	r := ClaimsReading{ID: ctx.ID, supersede: ClaimsSupersession}
	var stats memberCollectStats
	var visitedBuf [claimsMemberMaxDepth + 2]string
	entryOwn := claimResolve(ctx.Corrections)
	var memo map[memberMemoKey]*memberMemoEntry
	var seenDropped map[string]bool
	collectMembers(&r, members, ctx, entryOwn, nil, 1, visitedBuf[:0], &stats, &memo, &seenDropped)
	if len(r.Groups) > 1 {
		r.Groups = dedupClaimGroupReadings(r.Groups)
	}
	if len(r.Groups) > 0 {
		r.NoGroupReason = NoGroupNone
		return r
	}
	if stats.anyUserRejected {
		r.NoGroupReason = NoGroupUserRejected
		return r
	}
	if stats.anyExpired && !stats.anyDeadOther {
		r.NoGroupReason = NoGroupExpired
		return r
	}
	if stats.anyLiveUnstated {
		r.Groups = []ClaimGroupReading{syntheticUnstatedGroup(ctx)}
		r.NoGroupReason = NoGroupUnstated
	}
	return r
}

func assertByteIdenticalToMain(t *testing.T, members []ClaimsMember, ctx ClaimsContext, now string) ClaimsReading {
	t.Helper()
	got := ReadClaimsMembers(members, ctx)
	want := rawMainReadClaimsMembers(members, ctx)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadClaimsMembers diverged from raw main reading:\ngot:  %+v\nwant: %+v", got, want)
	}
	if hGot, hWant := ClaimsReadingFoldHash(got), ClaimsReadingFoldHash(want); hGot != hWant {
		t.Fatalf("ClaimsReadingFoldHash diverged from raw main")
	}
	if hGot, hDigest := ClaimsReadingFoldHash(got), sha256.Sum256([]byte(ClaimsReadingFoldDigest(got))); hGot != hDigest {
		t.Fatalf("ClaimsReadingFoldHash != sha256(ClaimsReadingFoldDigest)")
	}
	wGot := FoldForWire(got, ctx.Corrections, now, true)
	wWant := FoldForWire(want, ctx.Corrections, now, true)
	if !reflect.DeepEqual(wGot, wWant) {
		t.Fatalf("FoldForWire diverged from raw main:\ngot:  %+v\nwant: %+v", wGot, wWant)
	}
	return got
}

func TestReadClaimsMembers_Ruling6ConditionsAndByteIdenticalFallback(t *testing.T) {
	now := "2026-12-15"
	ownerChat := entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Sp: "garden", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	ownerEv := func(ref string) entry.Evidence {
		return entry.Evidence{Source: entry.SrcChat, Ref: ref, Day: "2026-12-01", Space: "garden", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}
	}
	ownerKeyAny := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, D: true}
	ownerKeyProj := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, D: true}

	exclPlace := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-user-place", At: "2026-12-05T10:00:00Z", Type: ApplicabilityNotHere,
		Place: &Place{System: SystemPersona}, DirectUser: true,
	}}
	exclCompost := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-user-compost", At: "2026-12-05T10:00:00Z", Type: ApplicabilityNotHere,
		Place: &Place{System: SystemPersona, Project: "project-compost"}, DirectUser: true,
	}}
	exclAll := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-user-all", At: "2026-12-05T10:00:00Z", Type: ApplicabilityNotHere,
		All: true, DirectUser: true,
	}}
	exclActor := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-user-actor", At: "2026-12-05T10:00:00Z", Type: ApplicabilityNotHere,
		Dimension: CorrectionDimensionActor, Actor: ActorWorker, DirectUser: true,
	}}

	mRestricted := makeEntryBackedMember(t, "m-restricted", ownerKeyAny, "chats/synth-r1", ownerChat, ownerEv("chats/synth-r1"), exclPlace)
	mOwner := makeEntryBackedMember(t, "m-owner", ownerKeyProj, "chats/synth-o1", ownerChat, ownerEv("chats/synth-o1"))

	// Condition 1: container has any user-grade correction -> byte-identical to main.
	t.Run("cond1_review3_q3_partial_reopen_matches_main", func(t *testing.T) {
		mAllExcl := makeEntryBackedMember(t, "m-all-excl", ownerKeyAny, "chats/synth-reopen", ownerChat, ownerEv("chats/synth-reopen"), exclAll)
		reopenGH := ClaimsCorrection{Event: ApplicabilityCorrection{
			ID: "ac-reopen-gh", At: "2026-12-06T10:00:00Z", Type: ApplicabilityHereToo,
			Place: &Place{System: SystemPersona, Project: "project-greenhouse"}, DirectUser: true,
		}}
		ctx := ClaimsContext{ID: "c-reopen", Corrections: []ClaimsCorrection{reopenGH}, KnownProjects: []string{"project-greenhouse"}}
		got := assertByteIdenticalToMain(t, wrapInContainer("c-reopen", mAllExcl, mOwner), ctx, now)
		if m := MatchClaims(got, SessionFacts{Place: Place{System: SystemPersona, Project: "project-greenhouse"}, Actor: ActorMain, Now: now}); !m.Shown {
			t.Fatalf("partial reopen at project-greenhouse = %+v, want Shown=true", m)
		}
	})

	t.Run("cond1_review3_q3_member_not_here_container_here_too_then_not_here_matches_main", func(t *testing.T) {
		mExclX := makeEntryBackedMember(t, "m-excl-x", ownerKeyAny, "chats/synth-x", ownerChat, ownerEv("chats/synth-x"), ClaimsCorrection{
			Event: ApplicabilityCorrection{
				ID: "ac-m-x-1", At: "2026-12-04T10:00:00Z", Type: ApplicabilityNotHere,
				Place: &Place{System: SystemPersona, Project: "project-compost"}, DirectUser: true,
			},
		})
		ownCorrs := []ClaimsCorrection{
			{Event: ApplicabilityCorrection{
				ID: "ac-c-x-2", At: "2026-12-05T10:00:00Z", Type: ApplicabilityHereToo,
				Place: &Place{System: SystemPersona, Project: "project-compost"}, DirectUser: true,
			}},
			{Event: ApplicabilityCorrection{
				ID: "ac-c-x-3", At: "2026-12-06T10:00:00Z", Type: ApplicabilityNotHere,
				Place: &Place{System: SystemPersona, Project: "project-compost"}, DirectUser: true,
			}},
		}
		ctx := ClaimsContext{ID: "c-seq", Corrections: ownCorrs, KnownProjects: []string{"project-compost", "project-greenhouse"}}
		got := assertByteIdenticalToMain(t, wrapInContainer("c-seq", mExclX), ctx, now)
		if m := MatchClaims(got, SessionFacts{Place: Place{System: SystemPersona, Project: "project-greenhouse"}, Actor: ActorMain, Now: now}); !m.Shown {
			t.Fatalf("other project must stay Shown=true, got %+v", m)
		}
		if m := MatchClaims(got, SessionFacts{Place: Place{System: SystemPersona, Project: "project-compost"}, Actor: ActorMain, Now: now}); m.Shown || m.Reason != HidePlaceCorrected {
			t.Fatalf("project-compost must be HidePlaceCorrected, got %+v", m)
		}
	})

	t.Run("cond1_container_own_not_here_matches_main", func(t *testing.T) {
		ctx := ClaimsContext{ID: "c-own-not-here", Corrections: []ClaimsCorrection{exclCompost}, KnownProjects: []string{"project-compost", "project-greenhouse"}}
		got := assertByteIdenticalToMain(t, wrapInContainer("c-own-not-here", mRestricted, mOwner), ctx, now)
		if len(got.Groups) != 2 {
			t.Fatalf("container with own user correction must not strip sub-member: got %d groups, want 2", len(got.Groups))
		}
	})

	t.Run("cond1_container_own_reading_only_still_strips_sub_member", func(t *testing.T) {
		ownReading := ClaimsCorrection{Reading: true, Event: ApplicabilityCorrection{
			ID: "ac-own-reading", At: "2026-12-04T10:00:00Z", Type: ApplicabilityNotHere,
			Place: &Place{System: SystemPersona, Project: "project-compost"},
		}}
		ctx := ClaimsContext{ID: "c-own-reading", Corrections: []ClaimsCorrection{ownReading}, KnownProjects: []string{"project-compost", "project-greenhouse"}}
		got := ReadClaimsMembers(wrapInContainer("c-own-reading", mRestricted, mOwner), ctx)
		if len(got.Groups) != 1 {
			t.Fatalf("container with only by=reading correction must strip restricted sub-member: got %d groups, want 1", len(got.Groups))
		}
		if w := FoldForWire(got, ctx.Corrections, now, true); w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("FoldForWire = (NoSend=%v Where=%+v), want limited [project-greenhouse]", w.NoSend, w.Where)
		}
	})

	// Condition 2: top-level (depth 1) restricted member -> byte-identical to main;
	// only sub-members (depth >= 2) are eligible for stripping.
	t.Run("cond2_review3_q2_top_level_live_entry_matches_main", func(t *testing.T) {
		ctx := ClaimsContext{ID: "lr-top-live", KnownProjects: []string{"project-greenhouse"}}
		got := assertByteIdenticalToMain(t, []ClaimsMember{mRestricted, mOwner}, ctx, now)
		if len(got.Groups) != 2 {
			t.Fatalf("top-level restricted entry must not be stripped: got %d groups, want 2", len(got.Groups))
		}
	})

	t.Run("cond2_top_level_corrected_leaf_beside_clean_container_bails_to_main", func(t *testing.T) {
		// Top-level live leaf with a user correction alongside an unrelated clean
		// container (containing a restricted sub-leaf and an owner-verified sibling)
		// must bail the entire reading to main via the depth==1 guard.
		mTopCorrected := makeEntryBackedMember(t, "m-top-corrected", ownerKeyAny, "chats/synth-top-corr", ownerChat, ownerEv("chats/synth-top-corr"), exclPlace)
		members := []ClaimsMember{
			mTopCorrected,
			{ID: "c-clean-sibling", Members: []ClaimsMember{mRestricted, mOwner}},
		}
		ctx := ClaimsContext{ID: "lr-top-corr-beside-clean", KnownProjects: []string{"project-greenhouse"}}
		got := assertByteIdenticalToMain(t, members, ctx, now)
		if len(got.Groups) != 3 {
			t.Fatalf("top-level corrected leaf beside clean container must bail to main: got %d groups, want 3", len(got.Groups))
		}
	})

	t.Run("cond2_top_level_container_with_own_exclusion_matches_main", func(t *testing.T) {
		cTopRestricted := ClaimsMember{
			ID:          "c-top-excl",
			Corrections: []ClaimsCorrection{exclPlace},
			Members:     []ClaimsMember{makeEntryBackedMember(t, "leaf-under-top", ownerKeyAny, "chats/synth-ut", ownerChat, ownerEv("chats/synth-ut"))},
		}
		ctx := ClaimsContext{ID: "lr-top-cont", KnownProjects: []string{"project-greenhouse"}}
		got := assertByteIdenticalToMain(t, []ClaimsMember{cTopRestricted, mOwner}, ctx, now)
		if len(got.Groups) != 2 {
			t.Fatalf("top-level container with own exclusion must not be stripped: got %d groups, want 2", len(got.Groups))
		}
	})

	t.Run("cond2_top_level_after_container_memo_hit_still_matches_main", func(t *testing.T) {
		// Container visits mRestricted at depth 2 first (caching memo), then mRestricted
		// also appears directly at depth 1: Condition 2 must still detect depth 1.
		members := []ClaimsMember{
			{ID: "c-wrap", Members: []ClaimsMember{mRestricted, mOwner}},
			mRestricted,
		}
		ctx := ClaimsContext{ID: "lr-memo-order", KnownProjects: []string{"project-greenhouse"}}
		got := assertByteIdenticalToMain(t, members, ctx, now)
		if len(got.Groups) != 2 {
			t.Fatalf("depth-1 memo hit must still block stripping: got %d groups, want 2", len(got.Groups))
		}
	})

	t.Run("cond2_amend_same_id_at_top_and_sub_level_counts_as_top_level", func(t *testing.T) {
		// Same member ID appears at depth 1 (even without corrections on the top node)
		// and as a restricted leaf at depth 2: treated as top-level, bails to main.
		mTopNoCorr := makeEntryBackedMember(t, "m-dual-pos", ownerKeyAny, "chats/synth-dual", ownerChat, ownerEv("chats/synth-dual"))
		mSubWithCorr := makeEntryBackedMember(t, "m-dual-pos", ownerKeyAny, "chats/synth-dual", ownerChat, ownerEv("chats/synth-dual"), exclPlace)
		members := []ClaimsMember{
			mTopNoCorr,
			{ID: "c-wrap", Members: []ClaimsMember{mSubWithCorr, mOwner}},
		}
		ctx := ClaimsContext{ID: "lr-dual-pos", KnownProjects: []string{"project-greenhouse"}}
		got := assertByteIdenticalToMain(t, members, ctx, now)
		if len(got.Groups) != 3 {
			t.Fatalf("member present at both depth 1 and depth 2 must bail to main: got %d groups, want 3", len(got.Groups))
		}
	})

	t.Run("cond2_amend_intermediate_container_here_too_bails_to_main", func(t *testing.T) {
		// Root container has no corrections, but intermediate container (depth 2, hasSub)
		// carries a user-grade applies_here_too correction -> entire reading bails to main.
		reopenGH := ClaimsCorrection{Event: ApplicabilityCorrection{
			ID: "ac-mid-reopen", At: "2026-12-06T10:00:00Z", Type: ApplicabilityHereToo,
			Place: &Place{System: SystemPersona, Project: "project-greenhouse"}, DirectUser: true,
		}}
		members := wrapInContainer("c-root",
			ClaimsMember{ID: "mid-reopen", Corrections: []ClaimsCorrection{reopenGH}, Members: []ClaimsMember{mRestricted}},
			mOwner,
		)
		ctx := ClaimsContext{ID: "c-mid-reopen", KnownProjects: []string{"project-greenhouse"}}
		got := assertByteIdenticalToMain(t, members, ctx, now)
		if len(got.Groups) != 2 {
			t.Fatalf("intermediate container with user here_too must bail to main: got %d groups, want 2", len(got.Groups))
		}
	})

	t.Run("cond2_amend_intermediate_container_excluded_bails_to_main", func(t *testing.T) {
		// Intermediate container (depth 2, hasSub) itself carries user-grade not_here ->
		// never strip its subtree, entire reading bails to main.
		child := makeEntryBackedMember(t, "child-under-mid", ownerKeyAny, "chats/synth-midchild", ownerChat, ownerEv("chats/synth-midchild"))
		members := wrapInContainer("c-root-mid-excl",
			ClaimsMember{ID: "mid-excl", Corrections: []ClaimsCorrection{exclPlace}, Members: []ClaimsMember{child}},
			mOwner,
		)
		ctx := ClaimsContext{ID: "c-root-mid-excl", KnownProjects: []string{"project-greenhouse"}}
		got := assertByteIdenticalToMain(t, members, ctx, now)
		if len(got.Groups) != 2 {
			t.Fatalf("excluded intermediate container must bail to main: got %d groups, want 2", len(got.Groups))
		}
	})

	t.Run("cond2_sub_member_depth2_and_depth4_stripped_with_owner_sibling", func(t *testing.T) {
		ctx := ClaimsContext{ID: "c-pair", KnownProjects: []string{"project-greenhouse"}}
		got := ReadClaimsMembers(wrapInContainer("c-pair", mRestricted, mOwner), ctx)
		if len(got.Groups) != 1 {
			t.Fatalf("depth-2 restricted sub-member must be stripped: got %d groups, want 1", len(got.Groups))
		}
		if reasons := ReadingUserPartialExclusionReasons(got, nil, now); len(reasons) != 0 {
			t.Fatalf("reasons = %v, want empty", reasons)
		}
		w := FoldForWire(got, nil, now, true)
		if w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("FoldForWire = (NoSend=%v Where=%+v), want limited [project-greenhouse]", w.NoSend, w.Where)
		}
		if ok, _ := ExportAllowsReadingAtSessionPrechecked(got, nil, SessionFacts{Place: Place{System: SystemPersona, Project: "project-greenhouse"}, Now: now}); !ok {
			t.Fatal("ExportAllowsReadingAtSessionPrechecked must allow remaining owner scope")
		}
		if ok, _ := ExportAllowsReadingAtSessionPrechecked(got, nil, SessionFacts{Place: Place{System: SystemPersona, Project: "project-other"}, Now: now}); ok {
			t.Fatal("ExportAllowsReadingAtSessionPrechecked must not widen to stripped member scope")
		}

		// 4-level chain: container(1) -> mid1(2) -> mid2(3) -> restricted leaf(4).
		deep := wrapInContainer("c-chain",
			ClaimsMember{ID: "mid-1", Members: []ClaimsMember{{ID: "mid-2", Members: []ClaimsMember{mRestricted}}}},
			mOwner,
		)
		gotDeep := ReadClaimsMembers(deep, ctx)
		if len(gotDeep.Groups) != 1 {
			t.Fatalf("depth-4 restricted sub-member must be stripped: got %d groups, want 1", len(gotDeep.Groups))
		}
	})

	// Condition 3: no in-hand verified owner evidence (cold / coord-only / non-owner / sole)
	// -> byte-identical to main.
	t.Run("cond3_review3_q4_no_inhand_evidence_matches_main", func(t *testing.T) {
		cCold := makeMemberClaims(t, ownerKeyAny, "chats/synth-cold", ownerChat)
		if !cCold.GroupsWellFormed() {
			t.Fatal("fixture cCold must satisfy GroupsWellFormed")
		}
		noInHandCases := []struct {
			name   string
			member ClaimsMember
		}{
			{
				name: "cold_summary_groups_only",
				member: ClaimsMember{
					ID: "m-cold",
					ColdSummary: &entry.ColdClaimMember{
						ID:     "m-cold",
						Groups: cCold.G,
					},
				},
			},
			{
				name: "cold_summary_fallback_only",
				member: ClaimsMember{
					ID: "m-cold-fb",
					ColdSummary: &entry.ColdClaimMember{
						ID: "m-cold-fb",
						Fallback: &entry.ColdClaimFallback{
							Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
							Evidence: []entry.Evidence{ownerEv("chats/synth-cold-fb")},
						},
					},
				},
			},
			{
				name:   "claims_only_no_entry_evidence",
				member: ClaimsMember{ID: "m-claims-only", Claims: cCold},
			},
		}
		for _, tc := range noInHandCases {
			t.Run(tc.name, func(t *testing.T) {
				ctx := ClaimsContext{ID: "c-" + tc.name}
				got := assertByteIdenticalToMain(t, wrapInContainer("c-"+tc.name, mRestricted, tc.member), ctx, now)
				if len(got.Groups) != 2 {
					t.Fatalf("no-in-hand sibling %s must not allow stripping: got %d groups, want 2", tc.name, len(got.Groups))
				}
				if reasons := ReadingUserPartialExclusionReasons(got, nil, now); !slices.Equal(reasons, []string{UserPartialExclusionWhere}) {
					t.Fatalf("reasons = %v, want [%s]", reasons, UserPartialExclusionWhere)
				}
			})
		}
	})

	t.Run("cond3_sole_restricted_sub_member_matches_main", func(t *testing.T) {
		ctx := ClaimsContext{ID: "c-sole"}
		got := assertByteIdenticalToMain(t, wrapInContainer("c-sole", mRestricted), ctx, now)
		if reasons := ReadingUserPartialExclusionReasons(got, nil, now); !slices.Equal(reasons, []string{UserPartialExclusionWhere}) {
			t.Fatalf("reasons = %v, want [%s]", reasons, UserPartialExclusionWhere)
		}
		if m := MatchClaims(got, SessionFacts{Place: Place{System: SystemPersona}, Actor: ActorMain, Now: now}); m.Shown || m.Reason != HidePlaceCorrected {
			t.Fatalf("MatchClaims at SystemPersona = %+v, want HidePlaceCorrected", m)
		}
		mAll := makeEntryBackedMember(t, "m-sole-all", ownerKeyAny, "chats/synth-sole-all", ownerChat, ownerEv("chats/synth-sole-all"), exclAll)
		gotAll := assertByteIdenticalToMain(t, wrapInContainer("c-sole-all", mAll), ClaimsContext{ID: "c-sole-all"}, now)
		if w := FoldForWire(gotAll, nil, now, true); !w.NoSend {
			t.Fatalf("sole excluded-everywhere sub-member must stay NoSend, got %+v", w)
		}
	})

	t.Run("cond3_non_owner_inhand_evidence_rejected_matches_main", func(t *testing.T) {
		nonOwnerCases := []struct {
			name   string
			member ClaimsMember
		}{
			{
				name: "chats_assistant",
				member: makeEntryBackedMember(t, "m-sib", ownerKeyAny, "chats/synth-a1",
					entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "assistant"},
					entry.Evidence{Source: entry.SrcChat, Ref: "chats/synth-a1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "assistant", SessionClass: entry.SessionDirectHuman}),
			},
			{
				name: "reported_by_other",
				member: makeEntryBackedMember(t, "m-sib", ownerKeyAny, "chats/synth-a2",
					entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthReportedByOther), Ro: "user"},
					entry.Evidence{Source: entry.SrcChat, Ref: "chats/synth-a2", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthReportedByOther}),
			},
			{
				name: "ai_inferred",
				member: makeEntryBackedMember(t, "m-sib", ownerKeyAny, "chats/synth-a3",
					entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthAIInferred), Ro: "user"},
					entry.Evidence{Source: entry.SrcChat, Ref: "chats/synth-a3", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthAIInferred}),
			},
			{
				name: "dispatched_task",
				member: makeEntryBackedMember(t, "m-sib", ownerKeyAny, "agents/m/d1",
					entry.ClaimCoord{S: entry.SrcAgent, RK: "agents", Cls: string(entry.SessionDispatchedTask), Ro: "user", Ow: entry.ClaimOwnerVerified},
					entry.Evidence{Source: entry.SrcAgent, Ref: "agents/m/d1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDispatchedTask}),
			},
			{
				name: "automated_dispatch",
				member: makeEntryBackedMember(t, "m-sib", ownerKeyAny, "chats/synth-a4",
					entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthAutomatedDispatch), Ro: "user"},
					entry.Evidence{Source: entry.SrcChat, Ref: "chats/synth-a4", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthAutomatedDispatch}),
			},
			{
				name: "scheduled_class",
				member: makeEntryBackedMember(t, "m-sib", ownerKeyAny, "agents/m/s1",
					entry.ClaimCoord{S: entry.SrcAgent, RK: "agents", Cls: string(entry.SessionScheduled), Ro: "user", Ow: entry.ClaimOwnerVerified},
					entry.Evidence{Source: entry.SrcAgent, Ref: "agents/m/s1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionScheduled}),
			},
			{
				name: "cron_ref",
				member: makeEntryBackedMember(t, "m-sib", ownerKeyAny, "cron/daily-1",
					entry.ClaimCoord{S: entry.SrcChat, RK: "cron", Cls: string(entry.SessionDirectHuman), Ro: "user"},
					entry.Evidence{Source: entry.SrcChat, Ref: "cron/daily-1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}),
			},
			{
				name: "empty_ev_ref",
				member: makeEntryBackedMember(t, "m-sib", ownerKeyAny, "chats/synth-empty-ref", ownerChat,
					entry.Evidence{Source: entry.SrcChat, Ref: "", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}),
			},
			{
				name: "mismatched_ev_ref",
				member: makeEntryBackedMember(t, "m-sib", ownerKeyAny, "chats/synth-u-ref", ownerChat,
					ownerEv("chats/synth-other-ref")),
			},
			{
				name: "who_other_inhand_evidence",
				member: makeEntryBackedMember(t, "m-sib", ownerKeyAny, "chats/synth-other-who", ownerChat,
					entry.Evidence{Source: entry.SrcChat, Ref: "chats/synth-other-who", Day: "2026-12-01", Who: "person:other", Role: "user", SessionClass: entry.SessionDirectHuman}),
			},
			{
				name: "unverified_empty_cls_and_au",
				member: makeEntryBackedMember(t, "m-sib", ownerKeyAny, "chats/synth-a5",
					entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Ro: "user"},
					entry.Evidence{Source: entry.SrcChat, Ref: "chats/synth-a5", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user"}),
			},
			{
				name:   "seed_other",
				member: ClaimsMember{ID: "m-sib", Claims: makeBareGroupClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, B: entry.ClaimBornSeedOther}, 0)},
			},
			{
				name:   "seed_confirmed",
				member: ClaimsMember{ID: "m-sib", Claims: makeBareGroupClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed}, 0)},
			},
			{
				name: "fallback_entry_fields_non_owner",
				member: ClaimsMember{
					ID: "m-sib",
					Entry: &entry.Entry{
						ID: "m-sib", Status: entry.Stable, ValidFrom: "not-a-date",
						Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
						Evidence: []entry.Evidence{{
							Source: entry.SrcChat, Ref: "chats/synth-fb-bad", Day: "2026-12-01",
							Who: entry.WhoSelf, Role: "assistant", SessionClass: entry.SessionDirectHuman,
						}},
					},
				},
			},
		}
		for _, tc := range nonOwnerCases {
			t.Run(tc.name, func(t *testing.T) {
				ctx := ClaimsContext{ID: "c-" + tc.name}
				got := assertByteIdenticalToMain(t, wrapInContainer("c-"+tc.name, mRestricted, tc.member), ctx, now)
				if reasons := ReadingUserPartialExclusionReasons(got, nil, now); !slices.Equal(reasons, []string{UserPartialExclusionWhere}) {
					t.Fatalf("reasons = %v, want [%s]", reasons, UserPartialExclusionWhere)
				}
			})
		}
	})

	t.Run("cond3_accepted_owner_evidence_strips_sub_member", func(t *testing.T) {
		lazyEntry := &entry.Entry{
			ID:     "m-lazy-owner",
			Status: entry.Stable,
			Claims: makeMemberClaims(t, ownerKeyProj, "chats/synth-lazy", ownerChat),
		}
		lazyEv := []entry.Evidence{ownerEv("chats/synth-lazy")}
		lazyEntry.Claims.SetSeen(lazyEv)

		for _, tc := range []struct {
			name   string
			member ClaimsMember
			ctx    ClaimsContext
		}{
			{
				name:   "about_me",
				member: ClaimsMember{ID: "m-am", Claims: makeBareGroupClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, B: entry.ClaimBornAboutMe}, 0)},
				ctx:    ClaimsContext{ID: "c-ok-am"},
			},
			{
				name:   "onboarding",
				member: ClaimsMember{ID: "m-ob", Claims: makeBareGroupClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, B: entry.ClaimBornOnboarding}, 0)},
				ctx:    ClaimsContext{ID: "c-ok-ob"},
			},
			{
				name: "verified_agents_ow1_with_inhand_ev",
				member: makeEntryBackedMember(t, "m-ag", ownerKeyAny, "agents/m/ok",
					entry.ClaimCoord{S: entry.SrcAgent, RK: "agents", Cls: string(entry.SessionDirectHuman), Ro: "user", Ow: entry.ClaimOwnerVerified},
					entry.Evidence{Source: entry.SrcAgent, Ref: "agents/m/ok", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}),
				ctx: ClaimsContext{ID: "c-ok-ag"},
			},
			{
				name:   "lazy_entry_evidence_callback",
				member: ClaimsMember{ID: lazyEntry.ID, Entry: lazyEntry, Claims: lazyEntry.Claims},
				ctx: ClaimsContext{
					ID:            "c-ok-lazy",
					KnownProjects: []string{"project-greenhouse"},
					ClaimsReadable: func(e *entry.Entry, c *entry.Claims) (bool, string) {
						if e == lazyEntry {
							return true, ""
						}
						return c.ReadableFor(e.Evidence)
					},
					EntryEvidence: func(e *entry.Entry) []entry.Evidence {
						if e == lazyEntry {
							return lazyEv
						}
						return e.Evidence
					},
				},
			},
			{
				name: "fallback_entry_fields_owner",
				member: ClaimsMember{
					ID: "m-fb-owner",
					Entry: &entry.Entry{
						ID: "m-fb-owner", Status: entry.Stable, ValidFrom: "not-a-date",
						Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
						Evidence: []entry.Evidence{ownerEv("chats/synth-fb-ok")},
					},
				},
				ctx: ClaimsContext{ID: "c-ok-fb"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := ReadClaimsMembers(wrapInContainer(tc.ctx.ID, mRestricted, tc.member), tc.ctx)
				if len(got.Groups) != 1 {
					t.Fatalf("%s: expected 1 surviving group, got %d", tc.name, len(got.Groups))
				}
				if reasons := ReadingUserPartialExclusionReasons(got, nil, now); len(reasons) != 0 {
					t.Fatalf("%s: reasons = %v, want empty", tc.name, reasons)
				}
				if w := FoldForWire(got, nil, now, true); w.NoSend {
					t.Fatalf("%s: FoldForWire unexpectedly blocked: %+v", tc.name, w)
				}
			})
		}
	})

	// Clean entry with no restricted member is byte-identical to main.
	t.Run("no_restricted_member_byte_identical_to_main", func(t *testing.T) {
		unverifiedCoord := entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Sp: "garden", Ro: "user"}
		cUnverified := makeMemberClaims(t, ownerKeyAny, "chats/synth-legacy", unverifiedCoord)
		assertByteIdenticalToMain(t, wrapInContainer("c-clean", ClaimsMember{ID: "m-unverified", Claims: cUnverified}), ClaimsContext{ID: "c-clean"}, now)
	})

	// Unused exclActor sanity: actor-restricted sub-member alone matches main.
	t.Run("sole_actor_restricted_sub_member_matches_main", func(t *testing.T) {
		mActorR := makeEntryBackedMember(t, "m-actor-r", ownerKeyAny, "chats/synth-ra", ownerChat, ownerEv("chats/synth-ra"), exclActor)
		got := assertByteIdenticalToMain(t, wrapInContainer("c-actor-sole", mActorR), ClaimsContext{ID: "c-actor-sole"}, now)
		if reasons := ReadingUserPartialExclusionReasons(got, nil, now); !slices.Equal(reasons, []string{UserPartialExclusionWho}) {
			t.Fatalf("reasons = %v, want [%s]", reasons, UserPartialExclusionWho)
		}
	})
}

func TestReadClaimsMembers_Ruling6ScopeAndInheritance(t *testing.T) {
	now := "2026-12-05"
	ownerChat := entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Sp: "garden", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	ownerEv := func(ref string) entry.Evidence {
		return entry.Evidence{Source: entry.SrcChat, Ref: ref, Day: "2026-12-01", Space: "garden", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}
	}
	ownerKeyAny := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, D: true}
	ownerKeyProj := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, D: true}
	exclPlace := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-p", At: "2026-12-02T10:00:00Z", Type: ApplicabilityNotHere,
		Place: &Place{System: SystemPersona}, DirectUser: true,
	}}
	exclActor := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-a", At: "2026-12-02T10:00:00Z", Type: ApplicabilityNotHere,
		Dimension: CorrectionDimensionActor, Actor: ActorWorker, DirectUser: true,
	}}

	t.Run("member_reading_only_not_stripped", func(t *testing.T) {
		readingOnly := ClaimsCorrection{Reading: true, Event: ApplicabilityCorrection{
			ID: "ac-m-reading", At: "2026-12-02T10:00:00Z", Type: ApplicabilityNotHere,
			Place: &Place{System: SystemPersona},
		}}
		mRead := makeEntryBackedMember(t, "m-reading-only", ownerKeyAny, "chats/synth-ro", ownerChat, ownerEv("chats/synth-ro"), readingOnly)
		got := assertByteIdenticalToMain(t, wrapInContainer("c-ro", mRead), ClaimsContext{ID: "c-ro"}, now)
		if w := FoldForWire(got, nil, now, true); w.NoSend || w.Where.Mode != WireModeAny {
			t.Fatalf("member reading-only FoldForWire = (NoSend=%v Where=%+v), want any", w.NoSend, w.Where)
		}
	})

	t.Run("member_reading_and_user_same_target_stripped", func(t *testing.T) {
		readingSame := ClaimsCorrection{Reading: true, Event: ApplicabilityCorrection{
			ID: "ac-m-reading-same", At: "2026-12-01T10:00:00Z", Type: ApplicabilityNotHere,
			Place: &Place{System: SystemPersona},
		}}
		mBoth := makeEntryBackedMember(t, "m-both", ownerKeyAny, "chats/synth-both", ownerChat, ownerEv("chats/synth-both"), readingSame, exclPlace)
		mOwner := makeEntryBackedMember(t, "m-owner", ownerKeyProj, "chats/synth-o", ownerChat, ownerEv("chats/synth-o"))
		got := ReadClaimsMembers(wrapInContainer("c-both", mBoth, mOwner), ClaimsContext{ID: "c-both", KnownProjects: []string{"project-greenhouse"}})
		if len(got.Groups) != 1 {
			t.Fatalf("expected 1 surviving group, got %d", len(got.Groups))
		}
		if w := FoldForWire(got, nil, now, true); w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("FoldForWire = (NoSend=%v Where=%+v), want limited [project-greenhouse]", w.NoSend, w.Where)
		}
	})

	t.Run("diamond_clean_intermediates_sharing_restricted_leaf_strips_leaf", func(t *testing.T) {
		restrictedLeaf := makeEntryBackedMember(t, "leaf-shared-r", ownerKeyAny, "chats/synth-shared-r", ownerChat, ownerEv("chats/synth-shared-r"), exclPlace)
		cleanOwner := makeEntryBackedMember(t, "leaf-clean-o", ownerKeyProj, "chats/synth-clean-o", ownerChat, ownerEv("chats/synth-clean-o"))
		// Two clean intermediate branches share restrictedLeaf; owner sibling survives.
		members := wrapInContainer("c-diamond-clean-mid",
			ClaimsMember{ID: "branch-a", Members: []ClaimsMember{restrictedLeaf}},
			ClaimsMember{ID: "branch-b", Members: []ClaimsMember{restrictedLeaf, cleanOwner}},
		)
		got := ReadClaimsMembers(members, ClaimsContext{ID: "c-diamond-clean-mid", KnownProjects: []string{"project-greenhouse"}})
		if len(got.Groups) != 1 {
			t.Fatalf("diamond clean intermediates sharing restricted leaf: got %d groups, want 1", len(got.Groups))
		}
		if w := FoldForWire(got, nil, now, true); w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("diamond clean intermediates FoldForWire = (NoSend=%v Where=%+v), want limited [project-greenhouse]", w.NoSend, w.Where)
		}
	})

	t.Run("member_revocation_restores_member_group", func(t *testing.T) {
		revoke := ClaimsCorrection{Event: ApplicabilityCorrection{
			ID: "ac-revoke", At: "2026-12-03T10:00:00Z", Type: ApplicabilityRevoke,
			Revokes: exclPlace.Event.ID, DirectUser: true,
		}}
		mRev := makeEntryBackedMember(t, "m-revoked", ownerKeyAny, "chats/synth-rev", ownerChat, ownerEv("chats/synth-rev"), exclPlace, revoke)
		got := assertByteIdenticalToMain(t, wrapInContainer("c-rev", mRev), ClaimsContext{ID: "c-rev"}, now)
		if w := FoldForWire(got, nil, now, true); w.NoSend || w.Where.Mode != WireModeAny {
			t.Fatalf("revoked member FoldForWire = (NoSend=%v Where=%+v), want any", w.NoSend, w.Where)
		}
	})

	t.Run("cross_dim_actor_restricted_does_not_widen_where", func(t *testing.T) {
		mR := makeEntryBackedMember(t, "m-r", entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, To: []string{"main"}, D: true}, "chats/r1", ownerChat, ownerEv("chats/r1"), exclActor)
		mO := makeEntryBackedMember(t, "m-o", ownerKeyProj, "chats/o1", ownerChat, ownerEv("chats/o1"))
		got := ReadClaimsMembers(wrapInContainer("c-xdim-a", mR, mO), ClaimsContext{ID: "c-xdim-a", KnownProjects: []string{"project-greenhouse"}})
		w := FoldForWire(got, nil, now, true)
		if w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("Where widened by actor-restricted member: %+v", w.Where)
		}
		if w.Who.Mode != WireModeUnstated {
			t.Fatalf("Who = %+v, want unstated", w.Who)
		}
	})

	t.Run("cross_dim_where_restricted_does_not_widen_who", func(t *testing.T) {
		mR := makeEntryBackedMember(t, "m-r", entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, To: []string{"worker"}, D: true}, "chats/r2", ownerChat, ownerEv("chats/r2"), exclPlace)
		mO := makeEntryBackedMember(t, "m-o", entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, To: []string{"main"}, D: true}, "chats/o2", ownerChat, ownerEv("chats/o2"))
		got := ReadClaimsMembers(wrapInContainer("c-xdim-w", mR, mO), ClaimsContext{ID: "c-xdim-w"})
		w := FoldForWire(got, nil, now, true)
		if w.NoSend || w.Who.Mode != WireModeLimited || !slices.Equal(w.Who.Executors, []string{"main"}) {
			t.Fatalf("Who widened by where-restricted member: %+v", w.Who)
		}
	})

	t.Run("when_bounded_remaining_preserved_and_expires", func(t *testing.T) {
		mR := makeEntryBackedMember(t, "m-r", ownerKeyAny, "chats/r3", ownerChat, ownerEv("chats/r3"), exclPlace)
		mO := makeEntryBackedMember(t, "m-o", entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, D: true,
			T: &entry.ClaimTime{F: "2026-12-03", U: "2026-12-10"},
		}, "chats/o3", ownerChat, ownerEv("chats/o3"))
		got := ReadClaimsMembers(wrapInContainer("c-when", mR, mO), ClaimsContext{ID: "c-when"})
		wActive := FoldForWire(got, nil, "2026-12-05", true)
		if wActive.NoSend || wActive.When.Mode != WireModeLimited || wActive.When.Start != "2026-12-03" || wActive.When.End == nil || wActive.When.End.Date != "2026-12-10" {
			t.Fatalf("When widened by stripped member: %+v", wActive.When)
		}
		if _, expired, _ := ClaimsEffectiveValidTime(got, nil, "2026-12-15"); !expired {
			t.Fatal("ClaimsEffectiveValidTime must expire after remaining group end date")
		}
		if blocked, reason := ExportPrecheckReading(got, nil, "2026-12-15"); !blocked || reason != string(HideExpired) {
			t.Fatalf("ExportPrecheckReading after expiry = (%v, %q), want blocked=%s", blocked, reason, HideExpired)
		}
	})

	t.Run("over_32_places_on_restricted_sub_member_stripped_without_overflow", func(t *testing.T) {
		scopes := make([]entry.ClaimScope, 0, 35)
		known := make([]string, 0, 36)
		for i := 0; i < 35; i++ {
			name := fmt.Sprintf("project-bulk-%02d", i)
			scopes = append(scopes, entry.ClaimScope{K: entry.ScopeProject, N: name})
			known = append(known, name)
		}
		known = append(known, "project-greenhouse")
		mR := makeEntryBackedMember(t, "m-r", entry.ClaimKey{Sc: scopes, D: true}, "chats/r4", ownerChat, ownerEv("chats/r4"), exclActor)
		mO := makeEntryBackedMember(t, "m-o", ownerKeyProj, "chats/o4", ownerChat, ownerEv("chats/o4"))
		got := ReadClaimsMembers(wrapInContainer("c-over32", mR, mO), ClaimsContext{ID: "c-over32", KnownProjects: known})
		w := FoldForWire(got, nil, now, true)
		if w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("stripped >32-place sub-member leaked into wire where: %+v", w.Where)
		}
	})

	t.Run("merged_into_carrier_alias_lands_in_own_corrections_and_blocks", func(t *testing.T) {
		logEvents := []ApplicabilityLogEvent{{
			ID: "ac-merged-src", At: "2026-12-04T10:00:00Z", Group: "e-old-src",
			Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona}, By: "user",
		}}
		aliases := map[string][]CorrectionAlias{"e-target": {{From: "e-old-src", Kind: CorrectionAliasMerged}}}
		ownCorr := SelectClaimsCorrectionsWithAliases(logEvents, nil, "e-target", DefaultCorrectionGroupID, aliases)
		mO := makeEntryBackedMember(t, "m-o", ownerKeyProj, "chats/o5", ownerChat, ownerEv("chats/o5"))
		got := assertByteIdenticalToMain(t, wrapInContainer("e-target", mO), ClaimsContext{ID: "e-target", Corrections: ownCorr, KnownProjects: []string{"project-greenhouse"}}, now)
		if reasons := ReadingUserPartialExclusionReasons(got, ownCorr, now); !slices.Equal(reasons, []string{UserPartialExclusionWhere}) {
			t.Fatalf("merged alias reasons = %v, want [%s]", reasons, UserPartialExclusionWhere)
		}
	})
}
