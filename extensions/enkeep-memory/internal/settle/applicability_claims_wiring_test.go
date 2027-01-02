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

func TestReadingUserPartialExclusionMemberInheritance_OwnVsMember(t *testing.T) {
	now := "2026-12-15"
	ownerChat := entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Sp: "garden", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	ownerKeyAny := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, D: true}
	ownerKeyProj := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, D: true}

	cRestricted := makeMemberClaims(t, ownerKeyAny, "chats/synth-r1", ownerChat)
	cOwner := makeMemberClaims(t, ownerKeyProj, "chats/synth-o1", ownerChat)

	exclPlace := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-user-place", At: "2026-12-05T10:00:00Z", Type: ApplicabilityNotHere,
		Place: &Place{System: SystemPersona}, DirectUser: true,
	}}
	exclActor := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-user-actor", At: "2026-12-05T10:00:00Z", Type: ApplicabilityNotHere,
		Dimension: CorrectionDimensionActor, Actor: ActorWorker, DirectUser: true,
	}}
	exclAll := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-user-all", At: "2026-12-05T10:00:00Z", Type: ApplicabilityNotHere,
		All: true, DirectUser: true,
	}}

	t.Run("sole_member_restricted_still_blocked", func(t *testing.T) {
		r := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-restricted", Claims: cRestricted, Corrections: []ClaimsCorrection{exclPlace}},
		}, ClaimsContext{ID: "c-sole"})
		if reasons := ReadingUserPartialExclusionReasons(r, nil, now); !slices.Equal(reasons, []string{UserPartialExclusionWhere}) {
			t.Fatalf("reasons = %v, want [%s]", reasons, UserPartialExclusionWhere)
		}
		if w := FoldForWire(r, nil, now, true); !w.NoSend || w.NoSendReason != FoldNoSendExcludedEverywhere {
			t.Fatalf("FoldForWire = (NoSend=%v Reason=%q), want NoSend=%s", w.NoSend, w.NoSendReason, FoldNoSendExcludedEverywhere)
		}
		if noSend, _ := CheckFoldNoSend(r, nil, true); !noSend {
			t.Fatal("CheckFoldNoSend must return true when sole member is stripped")
		}
		if blocked, _ := ExportPrecheckReading(r, nil, now); !blocked {
			t.Fatal("ExportPrecheckReading must block when sole member is stripped")
		}
		if ok, _ := ExportAllowsReadingAtSessionPrechecked(r, nil, SessionFacts{Place: Place{System: "other"}, Now: now}); ok {
			t.Fatal("ExportAllowsReadingAtSessionPrechecked must reject when sole member is stripped")
		}
	})

	t.Run("restricted_member_plus_owner_sibling_emits_remaining_scope", func(t *testing.T) {
		r := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-restricted", Claims: cRestricted, Corrections: []ClaimsCorrection{exclPlace}},
			{ID: "m-owner", Claims: cOwner},
		}, ClaimsContext{ID: "c-pair", KnownProjects: []string{"project-greenhouse"}})
		if reasons := ReadingUserPartialExclusionReasons(r, nil, now); len(reasons) != 0 {
			t.Fatalf("reasons = %v, want empty", reasons)
		}
		w := FoldForWire(r, nil, now, true)
		if w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("FoldForWire = (NoSend=%v Where=%+v), want limited [project-greenhouse]", w.NoSend, w.Where)
		}
		if blocked, reason := ExportPrecheckReading(r, nil, now); blocked {
			t.Fatalf("ExportPrecheckReading unexpectedly blocked: %s", reason)
		}
		if ok, _ := ExportAllowsReadingAtSessionPrechecked(r, nil, SessionFacts{Place: Place{System: SystemPersona, Project: "project-greenhouse"}, Now: now}); !ok {
			t.Fatal("ExportAllowsReadingAtSessionPrechecked must allow remaining owner scope")
		}
		if ok, _ := ExportAllowsReadingAtSessionPrechecked(r, nil, SessionFacts{Place: Place{System: SystemPersona, Project: "project-other"}, Now: now}); ok {
			t.Fatal("ExportAllowsReadingAtSessionPrechecked must not widen to stripped member scope")
		}
	})

	t.Run("direct_own_exclusion_always_blocks_even_with_owner_sibling", func(t *testing.T) {
		rWhere := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-owner", Claims: cOwner},
		}, ClaimsContext{ID: "c-own-where", Corrections: []ClaimsCorrection{exclPlace}, KnownProjects: []string{"project-greenhouse"}})
		if reasons := ReadingUserPartialExclusionReasons(rWhere, []ClaimsCorrection{exclPlace}, now); !slices.Equal(reasons, []string{UserPartialExclusionWhere}) {
			t.Fatalf("own where reasons = %v, want [%s]", reasons, UserPartialExclusionWhere)
		}
		rActor := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-owner", Claims: cOwner},
		}, ClaimsContext{ID: "c-own-actor", Corrections: []ClaimsCorrection{exclActor}, KnownProjects: []string{"project-greenhouse"}})
		if reasons := ReadingUserPartialExclusionReasons(rActor, []ClaimsCorrection{exclActor}, now); !slices.Equal(reasons, []string{UserPartialExclusionWho}) {
			t.Fatalf("own actor reasons = %v, want [%s]", reasons, UserPartialExclusionWho)
		}
	})

	t.Run("merged_into_carrier_alias_lands_in_own_corrections_and_blocks", func(t *testing.T) {
		logEvents := []ApplicabilityLogEvent{{
			ID: "ac-merged-src", At: "2026-12-04T10:00:00Z", Group: "e-old-src",
			Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona}, By: "user",
		}}
		aliases := map[string][]CorrectionAlias{
			"e-target": {{From: "e-old-src", Kind: CorrectionAliasMerged}},
		}
		ownCorr := SelectClaimsCorrectionsWithAliases(logEvents, nil, "e-target", DefaultCorrectionGroupID, aliases)
		if len(ownCorr) != 1 {
			t.Fatalf("SelectClaimsCorrectionsWithAliases = %+v, want 1 merged event", ownCorr)
		}
		r := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-owner", Claims: cOwner},
		}, ClaimsContext{ID: "e-target", Corrections: ownCorr, KnownProjects: []string{"project-greenhouse"}})
		if reasons := ReadingUserPartialExclusionReasons(r, ownCorr, now); !slices.Equal(reasons, []string{UserPartialExclusionWhere}) {
			t.Fatalf("merged alias reasons = %v, want [%s]", reasons, UserPartialExclusionWhere)
		}
	})

	t.Run("member_revocation_restores_member_group", func(t *testing.T) {
		revoke := ClaimsCorrection{Event: ApplicabilityCorrection{
			ID: "ac-revoke", At: "2026-12-06T10:00:00Z", Type: ApplicabilityRevoke,
			Revokes: exclPlace.Event.ID, DirectUser: true,
		}}
		r := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-revoked", Claims: cRestricted, Corrections: []ClaimsCorrection{exclPlace, revoke}},
		}, ClaimsContext{ID: "c-revoked"})
		if reasons := ReadingUserPartialExclusionReasons(r, nil, now); len(reasons) != 0 {
			t.Fatalf("revoked member reasons = %v, want empty", reasons)
		}
		if w := FoldForWire(r, nil, now, true); w.NoSend || w.Where.Mode != WireModeAny {
			t.Fatalf("revoked member FoldForWire = (NoSend=%v Where=%+v), want any", w.NoSend, w.Where)
		}
	})

	t.Run("own_reading_and_member_user_same_target_still_blocks", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			ownReading ClaimsCorrection
			memberUser ClaimsCorrection
			wantReason string
		}{
			{
				name: "same_place",
				ownReading: ClaimsCorrection{Reading: true, Event: ApplicabilityCorrection{
					ID: "ac-r-p", At: "2026-12-04T10:00:00Z", Type: ApplicabilityNotHere, Place: &Place{System: SystemPersona},
				}},
				memberUser: exclPlace,
				wantReason: UserPartialExclusionWhere,
			},
			{
				name: "same_all",
				ownReading: ClaimsCorrection{Reading: true, Event: ApplicabilityCorrection{
					ID: "ac-r-all", At: "2026-12-04T10:00:00Z", Type: ApplicabilityNotHere, All: true,
				}},
				memberUser: exclAll,
				wantReason: UserPartialExclusionWhere,
			},
			{
				name: "same_actor",
				ownReading: ClaimsCorrection{Reading: true, Event: ApplicabilityCorrection{
					ID: "ac-r-a", At: "2026-12-04T10:00:00Z", Type: ApplicabilityNotHere, Dimension: CorrectionDimensionActor, Actor: ActorWorker,
				}},
				memberUser: exclActor,
				wantReason: UserPartialExclusionWho,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				own := []ClaimsCorrection{tc.ownReading}
				r := ReadClaimsMembers([]ClaimsMember{
					{ID: "m-restricted", Claims: cRestricted, Corrections: []ClaimsCorrection{tc.memberUser}},
				}, ClaimsContext{ID: "c-collision-" + tc.name, Corrections: own})
				if reasons := ReadingUserPartialExclusionReasons(r, own, now); !slices.Equal(reasons, []string{tc.wantReason}) {
					t.Fatalf("reasons = %v, want [%s]", reasons, tc.wantReason)
				}
				if w := FoldForWire(r, own, now, true); !w.NoSend {
					t.Fatalf("FoldForWire must block when member user exclusion collides with own reading exclusion: %+v", w)
				}
			})
		}
	})

	t.Run("multihop_chain_four_levels", func(t *testing.T) {
		deepRestricted := ClaimsMember{
			ID: "mid-1",
			Members: []ClaimsMember{{
				ID: "mid-2",
				Members: []ClaimsMember{{
					ID: "leaf-restricted", Claims: cRestricted, Corrections: []ClaimsCorrection{exclPlace},
				}},
			}},
		}
		rAlone := ReadClaimsMembers([]ClaimsMember{deepRestricted}, ClaimsContext{ID: "c-chain-alone"})
		if w := FoldForWire(rAlone, nil, now, true); !w.NoSend {
			t.Fatalf("4-level restricted chain alone must block, got %+v", w)
		}
		rWithOwner := ReadClaimsMembers([]ClaimsMember{
			deepRestricted,
			{ID: "mid-owner", Claims: cOwner},
		}, ClaimsContext{ID: "c-chain-owner", KnownProjects: []string{"project-greenhouse"}})
		if w := FoldForWire(rWithOwner, nil, now, true); w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("4-level chain + owner sibling = (NoSend=%v Where=%+v), want limited [project-greenhouse]", w.NoSend, w.Where)
		}
	})

	t.Run("no_restricted_member_takes_unchanged_path_without_owner_check", func(t *testing.T) {
		unverifiedCoord := entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Sp: "garden", Ro: "user"}
		cUnverified := makeMemberClaims(t, ownerKeyAny, "chats/synth-legacy", unverifiedCoord)
		r := ReadClaimsMembers([]ClaimsMember{{ID: "m-unverified", Claims: cUnverified}}, ClaimsContext{ID: "c-clean"})
		if reasons := ReadingUserPartialExclusionReasons(r, nil, now); len(reasons) != 0 {
			t.Fatalf("clean entry with no restricted member reasons = %v, want empty", reasons)
		}
		if w := FoldForWire(r, nil, now, true); w.NoSend || w.Where.Mode != WireModeAny {
			t.Fatalf("clean entry must not be blocked by extra owner check: %+v", w)
		}
	})

	t.Run("member_reading_only_exclusion_not_marked", func(t *testing.T) {
		readingOnly := ClaimsCorrection{Reading: true, Event: ApplicabilityCorrection{
			ID: "ac-m-reading", At: "2026-12-05T10:00:00Z", Type: ApplicabilityNotHere,
			Place: &Place{System: SystemPersona},
		}}
		r := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-reading-only", Claims: cRestricted, Corrections: []ClaimsCorrection{readingOnly}},
		}, ClaimsContext{ID: "c-m-reading-only"})
		if len(r.Groups) != 1 || r.Groups[0].memberUserExcl != 0 {
			t.Fatalf("member with only by=reading exclusion must not set memberUserExcl, got %+v", r.Groups)
		}
		if reasons := ReadingUserPartialExclusionReasons(r, nil, now); len(reasons) != 0 {
			t.Fatalf("member reading-only exclusion reasons = %v, want empty", reasons)
		}
		if w := FoldForWire(r, nil, now, true); w.NoSend || w.Where.Mode != WireModeAny {
			t.Fatalf("member reading-only exclusion FoldForWire = (NoSend=%v Where=%+v), want any", w.NoSend, w.Where)
		}
	})

	t.Run("member_reading_and_user_same_target_marked_and_stripped", func(t *testing.T) {
		readingSame := ClaimsCorrection{Reading: true, Event: ApplicabilityCorrection{
			ID: "ac-m-reading-same", At: "2026-12-04T10:00:00Z", Type: ApplicabilityNotHere,
			Place: &Place{System: SystemPersona},
		}}
		members := []ClaimsMember{
			{ID: "m-both", Claims: cRestricted, Corrections: []ClaimsCorrection{readingSame, exclPlace}},
			{ID: "m-owner", Claims: cOwner},
		}
		ctx := ClaimsContext{ID: "c-m-both", KnownProjects: []string{"project-greenhouse"}}
		raw := readRawClaimsMembers(members, ctx)
		marked := 0
		for _, g := range raw.Groups {
			if g.memberUserExcl&memberExclWhere != 0 {
				marked++
			}
		}
		if marked != 1 {
			t.Fatalf("expected exactly 1 raw group marked memberExclWhere, got %d in %+v", marked, raw.Groups)
		}
		r := ReadClaimsMembers(members, ctx)
		if len(r.Groups) != 1 || r.Groups[0].memberUserExcl != 0 {
			t.Fatalf("effective reading must contain only surviving unrestricted group, got %+v", r.Groups)
		}
		w := FoldForWire(r, nil, now, true)
		if w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("FoldForWire = (NoSend=%v Where=%+v), want limited [project-greenhouse]", w.NoSend, w.Where)
		}
	})

	t.Run("parent_member_restricted_propagates_to_children_not_sibling", func(t *testing.T) {
		cChild := makeMemberClaims(t, ownerKeyAny, "chats/synth-child", ownerChat)
		members := []ClaimsMember{
			{
				ID:          "parent-restricted",
				Corrections: []ClaimsCorrection{exclPlace},
				Members:     []ClaimsMember{{ID: "child-inherited", Claims: cChild}},
			},
			{ID: "sibling-clean", Claims: cOwner},
		}
		ctx := ClaimsContext{ID: "c-inherit-prop", KnownProjects: []string{"project-greenhouse"}}
		raw := readRawClaimsMembers(members, ctx)
		if len(raw.Groups) != 2 {
			t.Fatalf("expected 2 raw groups (child + sibling), got %d", len(raw.Groups))
		}
		if raw.Groups[0].memberUserExcl&memberExclWhere == 0 {
			t.Fatalf("child under restricted parent must inherit memberExclWhere, got %d", raw.Groups[0].memberUserExcl)
		}
		if raw.Groups[1].memberUserExcl != 0 {
			t.Fatalf("clean sibling next to restricted parent must keep memberUserExcl=0, got %d", raw.Groups[1].memberUserExcl)
		}
		r := ReadClaimsMembers(members, ctx)
		if len(r.Groups) != 1 || r.Groups[0].memberUserExcl != 0 {
			t.Fatalf("effective reading must strip restricted child and keep clean sibling only, got %+v", r.Groups)
		}
		w := FoldForWire(r, nil, now, true)
		if w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("FoldForWire = (NoSend=%v Where=%+v), want limited [project-greenhouse]", w.NoSend, w.Where)
		}
	})

	t.Run("diamond_memo_hit_preserves_and_isolates_member_marks", func(t *testing.T) {
		sharedLeaf := ClaimsMember{ID: "leaf-shared", Claims: cRestricted}
		sameMembers := []ClaimsMember{
			{ID: "branch-a", Corrections: []ClaimsCorrection{exclPlace}, Members: []ClaimsMember{sharedLeaf}},
			{ID: "branch-b", Corrections: []ClaimsCorrection{exclPlace}, Members: []ClaimsMember{sharedLeaf}},
		}
		rawSame := readRawClaimsMembers(sameMembers, ClaimsContext{ID: "c-memo-same"})
		if len(rawSame.Groups) != 1 || rawSame.Groups[0].memberUserExcl&memberExclWhere == 0 {
			t.Fatalf("diamond memo hit under same own correction lost memberUserExcl: %+v", rawSame.Groups)
		}
		rSameOwn := ReadClaimsMembers(sameMembers, ClaimsContext{ID: "c-memo-same"})
		if rSameOwn.NoGroupReason != NoGroupMemberExcluded || len(rSameOwn.Groups) != 0 {
			t.Fatalf("diamond restricted-only memo hit must return NoGroupMemberExcluded, got reason=%q groups=%d", rSameOwn.NoGroupReason, len(rSameOwn.Groups))
		}
		if w := FoldForWire(rSameOwn, nil, now, true); !w.NoSend {
			t.Fatalf("diamond restricted-only memo hit must stay blocked, got %+v", w)
		}

		// One restricted branch and one clean branch sharing the same leaf have distinct
		// mkey.ownCorr, so the clean copy survives without inheriting the restricted mark.
		sharedOwnerLeaf := ClaimsMember{ID: "leaf-shared-owner", Claims: cOwner}
		mixedMembers := []ClaimsMember{
			{ID: "branch-r", Corrections: []ClaimsCorrection{exclPlace}, Members: []ClaimsMember{sharedOwnerLeaf}},
			{ID: "branch-clean", Members: []ClaimsMember{sharedOwnerLeaf}},
		}
		mixedCtx := ClaimsContext{ID: "c-memo-mixed", KnownProjects: []string{"project-greenhouse"}}
		rawMixed := readRawClaimsMembers(mixedMembers, mixedCtx)
		var markedCount, cleanCount int
		for _, g := range rawMixed.Groups {
			if g.memberUserExcl != 0 {
				markedCount++
			} else {
				cleanCount++
			}
		}
		if markedCount != 1 || cleanCount != 1 {
			t.Fatalf("diamond mixed branches: marked=%d clean=%d, want 1 and 1", markedCount, cleanCount)
		}
		rMixedOwn := ReadClaimsMembers(mixedMembers, mixedCtx)
		if len(rMixedOwn.Groups) != 1 || rMixedOwn.Groups[0].memberUserExcl != 0 {
			t.Fatalf("diamond mixed effective reading must keep only clean copy, got %+v", rMixedOwn.Groups)
		}
		if w := FoldForWire(rMixedOwn, nil, now, true); w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("diamond mixed branches FoldForWire = (NoSend=%v Where=%+v), want limited [project-greenhouse]", w.NoSend, w.Where)
		}
	})

	t.Run("own_plus_restricted_member_plus_owner_sibling_keeps_own_exclusion", func(t *testing.T) {
		ownExcl := ClaimsCorrection{Event: ApplicabilityCorrection{
			ID: "ac-own-other", At: "2026-12-06T10:00:00Z", Type: ApplicabilityNotHere,
			Place: &Place{System: SystemPersona, Project: "project-compost"}, DirectUser: true,
		}}
		cOwnerGlobal := makeMemberClaims(t, ownerKeyAny, "chats/synth-owner-glob", ownerChat)
		own := []ClaimsCorrection{ownExcl}
		r := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-r", Claims: cRestricted, Corrections: []ClaimsCorrection{exclPlace}},
			{ID: "m-o", Claims: cOwnerGlobal},
		}, ClaimsContext{ID: "c-own-member-owner", Corrections: own, KnownProjects: []string{"project-compost"}})
		if r.NoGroupReason != NoGroupNone || len(r.Groups) != 1 {
			t.Fatalf("own+member+owner must keep surviving owner group, got reason=%q groups=%d", r.NoGroupReason, len(r.Groups))
		}
		if m := MatchClaims(r, SessionFacts{Place: Place{System: SystemPersona, Project: "project-compost"}, Actor: ActorMain, Now: now}); m.Shown || m.Reason != HidePlaceCorrected {
			t.Fatalf("own exclusion must still block project-compost: %+v", m)
		}
		if w := FoldForWire(r, own, now, true); w.NoSend || len(w.Where.Excluded) != 1 || w.Where.Excluded[0].ID != "project-compost" {
			t.Fatalf("FoldForWire must preserve own exclusion on surviving owner group: %+v", w)
		}
	})

	t.Run("raw_groups_isolated_from_send_and_covered_by_fold_hash", func(t *testing.T) {
		exclPartial := ClaimsCorrection{Event: ApplicabilityCorrection{
			ID: "ac-user-partial", At: "2026-12-05T10:00:00Z", Type: ApplicabilityNotHere,
			Place: &Place{System: SystemPersona, Project: "project-compost"}, DirectUser: true,
		}}
		cBoundA := makeMemberClaims(t, entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, D: true,
			T: &entry.ClaimTime{F: "2026-12-01", U: "2026-12-10"},
		}, "chats/synth-exp-a", ownerChat)
		cBoundB := makeMemberClaims(t, entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, D: true,
			T: &entry.ClaimTime{F: "2026-12-01", U: "2026-12-12"},
		}, "chats/synth-exp-b", ownerChat)
		rA := ReadClaimsMembers([]ClaimsMember{{ID: "m-a", Claims: cBoundA, Corrections: []ClaimsCorrection{exclPartial}}}, ClaimsContext{ID: "c-raw-iso"})
		rB := ReadClaimsMembers([]ClaimsMember{{ID: "m-b", Claims: cBoundB, Corrections: []ClaimsCorrection{exclPartial}}}, ClaimsContext{ID: "c-raw-iso"})
		if rA.NoGroupReason != NoGroupMemberExcluded || len(rA.Groups) != 0 || len(rA.memberExclRawGroups) != 1 {
			t.Fatalf("expected stripped reading with 1 memberExclRawGroups, got reason=%q groups=%d raw=%d", rA.NoGroupReason, len(rA.Groups), len(rA.memberExclRawGroups))
		}
		// Inject a synthetic live unrestricted group into memberExclRawGroups to prove
		// MatchClaims, FoldForWire, CheckFoldNoSend, and ExportPrecheckReading NEVER read it.
		poisoned := rA
		poisoned.memberExclRawGroups = ReadClaims(cOwner, ClaimsContext{ID: "c-raw-iso", KnownProjects: []string{"project-greenhouse"}}).Groups
		sess := SessionFacts{Place: Place{System: SystemPersona, Project: "project-greenhouse"}, Actor: ActorMain, Now: "2026-12-05"}
		if m := MatchClaims(poisoned, sess); m.Shown || m.Reason != HidePlaceCorrected {
			t.Fatalf("MatchClaims read memberExclRawGroups: %+v", m)
		}
		if w := FoldForWire(poisoned, nil, "2026-12-05", true); !w.NoSend || w.NoSendReason != FoldNoSendExcludedEverywhere {
			t.Fatalf("FoldForWire read memberExclRawGroups: %+v", w)
		}
		if noSend, reason := CheckFoldNoSend(poisoned, nil, true); !noSend || reason != FoldNoSendExcludedEverywhere {
			t.Fatalf("CheckFoldNoSend read memberExclRawGroups: (%v, %q)", noSend, reason)
		}
		if blocked, reason := ExportPrecheckReading(poisoned, nil, "2026-12-05"); !blocked || reason != FoldNoSendExcludedEverywhere {
			t.Fatalf("ExportPrecheckReading read memberExclRawGroups: (%v, %q)", blocked, reason)
		}
		if allow, reason := ExportAllowsReadingAtSessionPrechecked(poisoned, nil, sess); allow || reason != FoldNoSendExcludedEverywhere {
			t.Fatalf("ExportAllowsReadingAtSessionPrechecked read memberExclRawGroups: (%v, %q)", allow, reason)
		}
		// Only ClaimsEffectiveValidTime uses memberExclRawGroups for expiry.
		if vt, exp, _ := ClaimsEffectiveValidTime(rA, nil, "2026-12-15"); !exp || vt == nil || vt.T != "2026-12-10" {
			t.Fatalf("ClaimsEffectiveValidTime(rA) = (vt=%+v exp=%v), want T=2026-12-10 exp=true", vt, exp)
		}
		// Fast-path hash and digest stay exact and distinguish different memberExclRawGroups.
		if got, want := ClaimsReadingFoldHash(rA), sha256.Sum256([]byte(ClaimsReadingFoldDigest(rA))); got != want {
			t.Fatalf("ClaimsReadingFoldHash != sha256(ClaimsReadingFoldDigest) for NoGroupMemberExcluded")
		}
		if ClaimsReadingFoldHash(rA) == ClaimsReadingFoldHash(rB) {
			t.Fatal("ClaimsReadingFoldHash collided for different memberExclRawGroups")
		}
		if ClaimsReadingFoldDigest(rA) == ClaimsReadingFoldDigest(rB) {
			t.Fatal("ClaimsReadingFoldDigest collided for different memberExclRawGroups")
		}
	})
}

func TestReadingUserPartialExclusionMemberInheritance_NonOwnerSiblings(t *testing.T) {
	now := "2026-12-15"
	ownerChat := entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Sp: "garden", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	keyAny := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, D: true}
	cRestricted := makeMemberClaims(t, keyAny, "chats/synth-r1", ownerChat)
	exclPlace := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-user-place", At: "2026-12-05T10:00:00Z", Type: ApplicabilityNotHere,
		Place: &Place{System: SystemPersona}, DirectUser: true,
	}}
	restrictedMember := ClaimsMember{ID: "m-restricted", Claims: cRestricted, Corrections: []ClaimsCorrection{exclPlace}}

	nonOwnerCases := []struct {
		name   string
		member ClaimsMember
	}{
		{
			name: "chats_assistant",
			member: ClaimsMember{ID: "m-sib", Claims: makeMemberClaims(t, keyAny, "chats/synth-a1",
				entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "assistant"})},
		},
		{
			name: "reported_by_other",
			member: ClaimsMember{ID: "m-sib", Claims: makeMemberClaims(t, keyAny, "chats/synth-a2",
				entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthReportedByOther), Ro: "user"})},
		},
		{
			name: "ai_inferred",
			member: ClaimsMember{ID: "m-sib", Claims: makeMemberClaims(t, keyAny, "chats/synth-a3",
				entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthAIInferred), Ro: "user"})},
		},
		{
			name: "dispatched_task",
			member: ClaimsMember{ID: "m-sib", Claims: makeMemberClaims(t, keyAny, "agents/m/d1",
				entry.ClaimCoord{S: entry.SrcAgent, RK: "agents", Cls: string(entry.SessionDispatchedTask), Ro: "user", Ow: entry.ClaimOwnerVerified})},
		},
		{
			name: "automated_dispatch",
			member: ClaimsMember{ID: "m-sib", Claims: makeMemberClaims(t, keyAny, "chats/synth-a4",
				entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthAutomatedDispatch), Ro: "user"})},
		},
		{
			name: "scheduled_class",
			member: ClaimsMember{ID: "m-sib", Claims: makeMemberClaims(t, keyAny, "agents/m/s1",
				entry.ClaimCoord{S: entry.SrcAgent, RK: "agents", Cls: string(entry.SessionScheduled), Ro: "user", Ow: entry.ClaimOwnerVerified})},
		},
		{
			name: "cron_ref",
			member: ClaimsMember{ID: "m-sib", Claims: makeMemberClaims(t, keyAny, "cron/daily-1",
				entry.ClaimCoord{S: entry.SrcChat, RK: "cron", Cls: string(entry.SessionDirectHuman), Ro: "user"})},
		},
		{
			name: "scheduled_ref",
			member: ClaimsMember{ID: "m-sib", Claims: makeMemberClaims(t, keyAny, "scheduled/job-1",
				entry.ClaimCoord{S: entry.SrcChat, RK: "scheduled", Cls: string(entry.SessionDirectHuman), Ro: "user"})},
		},
		{
			name: "unitless_coord_cron_rk_with_source",
			member: ClaimsMember{ID: "m-sib", Claims: func() *entry.Claims {
				c := makeBareGroupClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true}, 0)
				c.G[0].P = []entry.ClaimCoord{{S: entry.SrcChat, RK: "cron", Cls: string(entry.SessionDirectHuman), Ro: "user"}}
				return c
			}()},
		},
		{
			name: "unitless_coord_recordings_rk_with_source",
			member: ClaimsMember{ID: "m-sib", Claims: func() *entry.Claims {
				c := makeBareGroupClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true}, 0)
				c.G[0].P = []entry.ClaimCoord{{S: entry.SrcChat, RK: "recordings", Cls: string(entry.SessionDirectHuman), Ro: "user"}}
				return c
			}()},
		},
		{
			name: "unitless_coord_empty_rk_and_empty_t",
			member: ClaimsMember{ID: "m-sib", Claims: func() *entry.Claims {
				c := makeBareGroupClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true}, 0)
				c.G[0].P = []entry.ClaimCoord{{S: entry.SrcChat, Cls: string(entry.SessionDirectHuman), Ro: "user"}}
				return c
			}()},
		},
		{
			name: "unverified_empty_cls_and_au",
			member: ClaimsMember{ID: "m-sib", Claims: makeMemberClaims(t, keyAny, "chats/synth-a5",
				entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Ro: "user"})},
		},
		{
			name: "agents_unverified_ow_neg1",
			member: ClaimsMember{ID: "m-sib", Claims: makeMemberClaims(t, keyAny, "agents/m/u1",
				entry.ClaimCoord{S: entry.SrcAgent, RK: "agents", Cls: string(entry.SessionDirectHuman), Ro: "user", Ow: -1})},
		},
		{
			name:   "truncated_tr_gt_0_without_coords",
			member: ClaimsMember{ID: "m-sib", Claims: makeBareGroupClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true}, 3)},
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
		t.Run("reject_"+tc.name, func(t *testing.T) {
			r := ReadClaimsMembers([]ClaimsMember{restrictedMember, tc.member}, ClaimsContext{ID: "c-" + tc.name})
			if reasons := ReadingUserPartialExclusionReasons(r, nil, now); !slices.Equal(reasons, []string{UserPartialExclusionWhere}) {
				t.Fatalf("reasons = %v, want [%s]", reasons, UserPartialExclusionWhere)
			}
			if w := FoldForWire(r, nil, now, true); !w.NoSend || w.NoSendReason != FoldNoSendExcludedEverywhere {
				t.Fatalf("FoldForWire = (NoSend=%v Reason=%q), want NoSend=%s", w.NoSend, w.NoSendReason, FoldNoSendExcludedEverywhere)
			}
			if noSend, _ := CheckFoldNoSend(r, nil, true); !noSend {
				t.Fatal("CheckFoldNoSend must reject non-owner sibling")
			}
		})
	}

	t.Run("accept_fallback_owner_survives_trimmed_input_evidence", func(t *testing.T) {
		r := ReadClaimsMembers([]ClaimsMember{
			restrictedMember,
			{
				ID: "m-fb-owner",
				Entry: &entry.Entry{
					ID: "m-fb-owner", Status: entry.Stable, ValidFrom: "not-a-date",
					Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
					Evidence: []entry.Evidence{{
						Source: entry.SrcChat, Ref: "chats/synth-fb-ok", Day: "2026-12-01",
						Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
					}},
				},
			},
		}, ClaimsContext{ID: "c-fb-owner"})
		// Simulate exitline.trimResolvedReadingInput clearing Input.Evidence before evaluation.
		for i := range r.Groups {
			r.Groups[i].Input.Evidence = nil
		}
		if reasons := ReadingUserPartialExclusionReasons(r, nil, now); len(reasons) != 0 {
			t.Fatalf("trimmed fallback owner reasons = %v, want empty", reasons)
		}
		if w := FoldForWire(r, nil, now, true); w.NoSend {
			t.Fatalf("trimmed fallback owner must still send: %+v", w)
		}
	})

	for _, tc := range []struct {
		name   string
		member ClaimsMember
	}{
		{
			name:   "about_me",
			member: ClaimsMember{ID: "m-am", Claims: makeBareGroupClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, B: entry.ClaimBornAboutMe}, 0)},
		},
		{
			name:   "onboarding",
			member: ClaimsMember{ID: "m-ob", Claims: makeBareGroupClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, B: entry.ClaimBornOnboarding}, 0)},
		},
		{
			name: "verified_agents_ow1",
			member: ClaimsMember{ID: "m-ag", Claims: makeMemberClaims(t, keyAny, "agents/m/ok",
				entry.ClaimCoord{S: entry.SrcAgent, RK: "agents", Cls: string(entry.SessionDirectHuman), Ro: "user", Ow: entry.ClaimOwnerVerified})},
		},
	} {
		t.Run("accept_"+tc.name, func(t *testing.T) {
			r := ReadClaimsMembers([]ClaimsMember{restrictedMember, tc.member}, ClaimsContext{ID: "c-ok-" + tc.name})
			if reasons := ReadingUserPartialExclusionReasons(r, nil, now); len(reasons) != 0 {
				t.Fatalf("reasons = %v, want empty", reasons)
			}
			if w := FoldForWire(r, nil, now, true); w.NoSend {
				t.Fatalf("FoldForWire unexpectedly blocked verified owner %s: %+v", tc.name, w)
			}
		})
	}
}

func TestReadingUserPartialExclusionMemberInheritance_ScopeNarrowingNoWidening(t *testing.T) {
	now := "2026-12-05"
	ownerChat := entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Sp: "garden", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	exclPlace := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-p", At: "2026-12-02T10:00:00Z", Type: ApplicabilityNotHere,
		Place: &Place{System: SystemPersona}, DirectUser: true,
	}}
	exclActor := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-a", At: "2026-12-02T10:00:00Z", Type: ApplicabilityNotHere,
		Dimension: CorrectionDimensionActor, Actor: ActorWorker, DirectUser: true,
	}}

	t.Run("cross_dim_actor_restricted_does_not_widen_where", func(t *testing.T) {
		cR := makeMemberClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, To: []string{"main"}, D: true}, "chats/r1", ownerChat)
		cO := makeMemberClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, D: true}, "chats/o1", ownerChat)
		r := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-r", Claims: cR, Corrections: []ClaimsCorrection{exclActor}},
			{ID: "m-o", Claims: cO},
		}, ClaimsContext{ID: "c-xdim-a", KnownProjects: []string{"project-greenhouse"}})
		w := FoldForWire(r, nil, now, true)
		if w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("Where widened by actor-restricted member: %+v", w.Where)
		}
		if w.Who.Mode != WireModeUnstated {
			t.Fatalf("Who = %+v, want unstated from remaining member only", w.Who)
		}
	})

	t.Run("cross_dim_where_restricted_does_not_widen_who", func(t *testing.T) {
		cR := makeMemberClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, To: []string{"worker"}, D: true}, "chats/r2", ownerChat)
		cO := makeMemberClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, To: []string{"main"}, D: true}, "chats/o2", ownerChat)
		r := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-r", Claims: cR, Corrections: []ClaimsCorrection{exclPlace}},
			{ID: "m-o", Claims: cO},
		}, ClaimsContext{ID: "c-xdim-w"})
		w := FoldForWire(r, nil, now, true)
		if w.NoSend || w.Who.Mode != WireModeLimited || !slices.Equal(w.Who.Executors, []string{"main"}) {
			t.Fatalf("Who widened by where-restricted member: %+v", w.Who)
		}
	})

	t.Run("when_bounded_remaining_preserved_and_expires", func(t *testing.T) {
		cR := makeMemberClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, D: true}, "chats/r3", ownerChat)
		cO := makeMemberClaims(t, entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, D: true,
			T: &entry.ClaimTime{F: "2026-12-03", U: "2026-12-10"},
		}, "chats/o3", ownerChat)
		r := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-r", Claims: cR, Corrections: []ClaimsCorrection{exclPlace}},
			{ID: "m-o", Claims: cO},
		}, ClaimsContext{ID: "c-when"})
		wActive := FoldForWire(r, nil, "2026-12-05", true)
		if wActive.NoSend || wActive.When.Mode != WireModeLimited || wActive.When.Start != "2026-12-03" || wActive.When.End == nil || wActive.When.End.Date != "2026-12-10" {
			t.Fatalf("When widened by stripped unrestricted member: %+v", wActive.When)
		}
		if !ReadingHasUserGradeDeadline(r) {
			t.Fatal("ReadingHasUserGradeDeadline must reflect remaining bounded group")
		}
		_, expired, _ := ClaimsEffectiveValidTime(r, nil, "2026-12-15")
		if !expired {
			t.Fatal("ClaimsEffectiveValidTime must expire after remaining group's end date")
		}
		if blocked, reason := ExportPrecheckReading(r, nil, "2026-12-15"); !blocked || reason != string(HideExpired) {
			t.Fatalf("ExportPrecheckReading after expiry = (blocked=%v reason=%q), want blocked=%s", blocked, reason, HideExpired)
		}
		if wExp := FoldForWire(r, nil, "2026-12-15", true); wExp.When.Mode != WireModeLimited || wExp.When.End == nil || wExp.When.End.Date != "2026-12-10" {
			t.Fatalf("FoldForWire after expiry must keep bounded end date, got %+v", wExp.When)
		}
	})

	t.Run("over_32_places_on_restricted_member_stripped_without_overflow", func(t *testing.T) {
		scopes := make([]entry.ClaimScope, 0, 35)
		known := make([]string, 0, 36)
		for i := 0; i < 35; i++ {
			name := fmt.Sprintf("project-bulk-%02d", i)
			scopes = append(scopes, entry.ClaimScope{K: entry.ScopeProject, N: name})
			known = append(known, name)
		}
		known = append(known, "project-greenhouse")
		cR := makeMemberClaims(t, entry.ClaimKey{Sc: scopes, D: true}, "chats/r4", ownerChat)
		cO := makeMemberClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, D: true}, "chats/o4", ownerChat)
		r := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-r", Claims: cR, Corrections: []ClaimsCorrection{exclActor}},
			{ID: "m-o", Claims: cO},
		}, ClaimsContext{ID: "c-over32", KnownProjects: known})
		w := FoldForWire(r, nil, now, true)
		if w.NoSend || w.Where.Mode != WireModeLimited || len(w.Where.Places) != 1 || w.Where.Places[0].ID != "project-greenhouse" {
			t.Fatalf("stripped >32-place member leaked into wire where: %+v", w.Where)
		}
	})
}

func TestReadingUserPartialExclusionMemberInheritance_SeedLimitedScope(t *testing.T) {
	now := "2026-12-15"
	ownerChat := entry.ClaimCoord{S: entry.SrcChat, RK: "chats", Sp: "garden", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	exclOther := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-other", At: "2026-12-02T10:00:00Z", Type: ApplicabilityNotHere,
		Place: &Place{System: SystemPersona, Project: "project-other"}, DirectUser: true,
	}}
	exclSys := ClaimsCorrection{Event: ApplicabilityCorrection{
		ID: "ac-sys", At: "2026-12-02T10:00:00Z", Type: ApplicabilityNotHere,
		Place: &Place{System: SystemPersona}, DirectUser: true,
	}}

	t.Run("own_user_where_plus_restricted_unlimited_plus_pure_seed_keeps_seed_reason", func(t *testing.T) {
		cUnlim := makeMemberClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, D: true}, "chats/r-unlim", ownerChat)
		cOwnerLim := makeMemberClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, D: true}, "chats/o-lim", ownerChat)
		cPureSeed := makeBareGroupClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed}, 0)
		own := []ClaimsCorrection{exclOther}
		r := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-r", Claims: cUnlim, Corrections: []ClaimsCorrection{exclSys}},
			{ID: "m-owner-lim", Claims: cOwnerLim},
			{ID: "m-seed", Claims: cPureSeed, Entry: &entry.Entry{
				ID: "m-seed", Status: entry.Stable, Seed: &entry.SeedInfo{Source: "seed"}, Claims: cPureSeed,
			}},
		}, ClaimsContext{ID: "c-seed-a", Corrections: own, KnownProjects: []string{"project-greenhouse", "project-other"}})
		reasons := ReadingUserPartialExclusionReasons(r, own, now)
		if !slices.Contains(reasons, UserPartialExclusionWhere) || !slices.Contains(reasons, SeedLimitedScopeWhere) {
			t.Fatalf("reasons = %v, want both %s and %s", reasons, UserPartialExclusionWhere, SeedLimitedScopeWhere)
		}
		w := FoldForWire(r, own, now, true)
		if w.NoSend || w.Where.Mode != WireModeLimited || !slices.ContainsFunc(w.Where.Places, func(p WirePlace) bool { return p.ID == "project-greenhouse" }) {
			t.Fatalf("FoldForWire = (NoSend=%v Where=%+v), want limited containing project-greenhouse", w.NoSend, w.Where)
		}
	})

	t.Run("restricted_pure_seed_plus_unrestricted_unstated_does_not_trigger_seed_reason", func(t *testing.T) {
		cPureSeed := makeBareGroupClaims(t, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}}, Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed}, 0)
		cUnstated := makeMemberClaims(t, entry.ClaimKey{}, "chats/o-unstated", ownerChat)
		r := ReadClaimsMembers([]ClaimsMember{
			{ID: "m-seed-r", Claims: cPureSeed, Corrections: []ClaimsCorrection{exclOther}, Entry: &entry.Entry{
				ID: "m-seed-r", Status: entry.Stable, Seed: &entry.SeedInfo{Source: "seed"}, Claims: cPureSeed,
			}},
			{ID: "m-unstated", Claims: cUnstated},
		}, ClaimsContext{ID: "c-seed-b", KnownProjects: []string{"project-greenhouse", "project-other"}})
		if reasons := ReadingUserPartialExclusionReasons(r, nil, now); len(reasons) != 0 {
			t.Fatalf("reasons = %v, want empty when restricted pure seed is stripped", reasons)
		}
		if w := FoldForWire(r, nil, now, true); w.NoSend || w.Where.Mode != WireModeUnstated {
			t.Fatalf("FoldForWire = (NoSend=%v Where=%+v), want unstated", w.NoSend, w.Where)
		}
	})
}
