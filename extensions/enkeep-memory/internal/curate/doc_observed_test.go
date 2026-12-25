package curate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/wire"
)

var (
	obsDay1 = time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC)
	obsDay2 = obsDay1.AddDate(0, 0, 1)
	obsOld  = obsDay1.AddDate(0, 0, -6)
)

func obsCurator(t *testing.T, kb *syntheticKB) *Curator {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := Defaults()
	cfg.AdmitAllBelowTokens = 0
	now := obsDay2.AddDate(0, 0, 2).Add(4 * time.Hour)
	return &Curator{Src: kb, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }}
}

// docSpec is one synthetic document: its own time, when the hub first stored it, when it fetched the body, its body.
type docSpec struct {
	id       string
	updated  time.Time
	seen     time.Time
	fetched  time.Time
	revision int64
	signals  []string
	content  string
	summary  string
	// bodyState is the entry's body state, "full" when empty.
	bodyState string
}

func (d docSpec) state() string {
	if d.bodyState != "" {
		return d.bodyState
	}
	return "full"
}

func (d docSpec) entry() wire.KBEntry {
	return wire.KBEntry{Kind: "docs", ID: d.id, Name: d.id, Updated: d.updated, Seen: d.seen, BodyFetchedAt: d.fetched, Revision: d.revision, BodyState: d.state(), BodyBytes: len(d.content)}
}

func docKB(specs ...docSpec) *syntheticKB {
	kb := &syntheticKB{details: map[string]wire.KBDetail{}}
	for _, d := range specs {
		kb.recent = append(kb.recent, d.entry())
		kb.details["docs/"+d.id] = wire.KBDetail{Kind: "docs", ID: d.id, Summary: d.summary, Meta: mustJSON(map[string]any{
			"id": d.id, "title": "Title of " + d.id, "signals": d.signals, "content": d.content, "body_state": d.state(),
		})}
	}
	return kb
}

func unitRefs(us []Unit) map[string]Unit {
	m := map[string]Unit{}
	for _, u := range us {
		m[u.Ref] = u
	}
	return m
}

// A document written days ago and stored on the day is read on that day, not on a day before it was stored
// (a later day reads it when it comes to it).
func TestPickupBelongsToTheDayTheHubStoredIt(t *testing.T) {
	kb := docKB(
		docSpec{id: "stored-today", updated: obsOld, seen: obsDay1.Add(9 * time.Hour), content: "Compost notes."},
		docSpec{id: "stored-tomorrow", updated: obsOld, seen: obsDay2.Add(9 * time.Hour), content: "Trellis notes."},
		docSpec{id: "written-today", updated: obsDay1.Add(3 * time.Hour), content: "Mulch notes."},
	)
	c := obsCurator(t, kb)
	us, err := c.units(context.Background(), "2026-03-10")
	if err != nil {
		t.Fatal(err)
	}
	got := unitRefs(us)
	if _, ok := got["docs/stored-today"]; !ok {
		t.Errorf("a document stored on the day was not read: %v", got)
	}
	if _, ok := got["docs/written-today"]; !ok {
		t.Errorf("a document written on the day was not read: %v", got)
	}
	if _, ok := got["docs/stored-tomorrow"]; ok {
		t.Errorf("a document stored on a later day was read on this one")
	}
}

// A pickup read and committed is not read again while it is as it was, however often the hub fetches its body; a
// change (a new revision with other text) reads it once more; the day that read it may be read again.
func TestPickupIsReadOnceUntilItChanges(t *testing.T) {
	ctx := context.Background()
	fetched := func(day time.Time) docSpec {
		return docSpec{id: "late-doc", updated: obsOld, seen: obsDay1.Add(9 * time.Hour), fetched: day.Add(8 * time.Hour), revision: 1, content: "Seed catalog notes for the cold frame."}
	}
	c := obsCurator(t, docKB(fetched(obsDay1)))
	us, err := c.units(ctx, "2026-03-10")
	if err != nil || len(us) != 1 {
		t.Fatalf("first read: %d units, err %v", len(us), err)
	}
	if us[0].ObsFP == "" || us[0].ObsHash == "" {
		t.Fatalf("a document unit carries no fingerprint or content hash: %+v", us[0])
	}
	c.commitDocObserved("2026-03-10", docObservations(us))
	if _, ok := c.St.S.Cursors[docObsKey("docs/late-doc")]; !ok {
		t.Fatalf("nothing recorded: %v", c.St.S.Cursors)
	}

	// Next day: the hub fetched the same body again (BodyFetchedAt moved), nothing else did.
	c.Src = docKB(fetched(obsDay2))
	if us, err = c.units(ctx, "2026-03-11"); err != nil || len(us) != 0 {
		t.Errorf("an unchanged pickup was read again: %d units, err %v", len(us), err)
	}
	// The day that read it, read again (a rerun), reads it.
	c.Src = docKB(fetched(obsDay1))
	if us, err = c.units(ctx, "2026-03-10"); err != nil || len(us) != 1 {
		t.Errorf("a rerun of the same day lost the document: %d units, err %v", len(us), err)
	}
	// A new revision, other text: read again on the day it comes in.
	changed := fetched(obsDay2)
	changed.revision, changed.content = 2, "Seed catalog notes, rewritten for the cold frame and the shade house."
	c.Src = docKB(changed)
	if us, err = c.units(ctx, "2026-03-11"); err != nil || len(us) != 1 {
		t.Errorf("a changed pickup was not read: %d units, err %v", len(us), err)
	}
	// A new revision with the very same text: the entry moved, the text did not.
	same := fetched(obsDay2)
	same.revision = 3
	c.Src = docKB(same)
	if us, err = c.units(ctx, "2026-03-11"); err != nil || len(us) != 0 {
		t.Errorf("a pickup with the same text was read again: %d units, err %v", len(us), err)
	}
}

// What a normal day read is recorded too, so a later pickup of the same document is not read twice.
func TestDocumentReadOnItsOwnDayIsNotReadAgainAsAPickup(t *testing.T) {
	ctx := context.Background()
	spec := docSpec{id: "plain-doc", updated: obsDay1.Add(5 * time.Hour), revision: 1, content: "Bed rotation plan for the new year."}
	c := obsCurator(t, docKB(spec))
	us, err := c.units(ctx, "2026-03-10")
	if err != nil || len(us) != 1 {
		t.Fatalf("units: %d, %v", len(us), err)
	}
	c.commitDocObserved("2026-03-10", docObservations(us))
	spec.fetched = obsDay2.Add(7 * time.Hour) // the hub fetched the body again the next day
	c.Src = docKB(spec)
	if us, err = c.units(ctx, "2026-03-11"); err != nil || len(us) != 0 {
		t.Errorf("a document read the day it was written came back as a pickup: %d units, err %v", len(us), err)
	}
}

// A day reads no more than docObsPickupCap pickups it has no record of, so a hub that fetched many old bodies at
// once cannot flood it; the documents written that day are not counted.
func TestPickupsWithoutRecordAreBoundedPerDay(t *testing.T) {
	var specs []docSpec
	for i := 0; i < docObsPickupCap+25; i++ {
		specs = append(specs, docSpec{id: fmt.Sprintf("old-%03d", i), updated: obsOld, seen: obsDay1.Add(time.Hour), content: fmt.Sprintf("Note number %d about the orchard.", i)})
	}
	specs = append(specs, docSpec{id: "written-today", updated: obsDay1.Add(2 * time.Hour), content: "Today's note."})
	c := obsCurator(t, docKB(specs...))
	us, err := c.units(context.Background(), "2026-03-10")
	if err != nil {
		t.Fatal(err)
	}
	if want := docObsPickupCap + 1; len(us) != want {
		t.Errorf("read %d units, want %d (the cap plus the document written that day)", len(us), want)
	}
}

// The records are bounded: those past the keeping days or the count go, the newest stay.
func TestDocObservedRecordsAreBounded(t *testing.T) {
	c := obsCurator(t, docKB())
	day := "2026-06-01"
	c.St.S.Cursors = map[string]string{
		docObsKey("docs/ancient"):  "fp|hash|" + addDays(day, -docObsKeepDays-1),
		docObsKey("docs/garbled"):  "not a record",
		"S11/recording-1":          "rev-1",
		docObsKey("docs/recent-a"): "fp|hash|" + addDays(day, -3),
	}
	c.commitDocObserved(day, nil)
	if _, ok := c.St.S.Cursors[docObsKey("docs/ancient")]; ok {
		t.Error("a record past the keeping days stayed")
	}
	if _, ok := c.St.S.Cursors[docObsKey("docs/garbled")]; ok {
		t.Error("a record that cannot be read stayed")
	}
	if c.St.S.Cursors["S11/recording-1"] != "rev-1" || c.St.S.Cursors[docObsKey("docs/recent-a")] == "" {
		t.Errorf("a record that should stay was dropped: %v", c.St.S.Cursors)
	}
	c.St.S.Cursors = map[string]string{}
	for i := 0; i < docObsMaxEntries+10; i++ {
		c.St.S.Cursors[docObsKey(fmt.Sprintf("docs/n-%05d", i))] = "fp|hash|" + addDays(day, -(i%20))
	}
	c.commitDocObserved(day, nil)
	n := 0
	for k := range c.St.S.Cursors {
		if strings.HasPrefix(k, docObsPrefix) {
			n++
		}
	}
	if n != docObsMaxEntries {
		t.Errorf("%d records kept, want the bound %d", n, docObsMaxEntries)
	}
}

// End to end: a daily pass for each of two days. The document stored on the first is read there; the second day
// finds the same document with its body fetched again and does not read it.
func TestDailyDoesNotReadAPickupTwice(t *testing.T) {
	ctx := context.Background()
	spec := docSpec{id: "late-doc", updated: obsOld, seen: obsDay1.Add(9 * time.Hour), fetched: obsDay1.Add(9 * time.Hour), revision: 1,
		content: "Notes on the greenhouse vents and the cold frame schedule."}
	c := obsCurator(t, docKB(spec))
	c.Model = &stub.Model{}
	c.Cfg.Mode = "shadow"
	if _, err := c.RunDaily(ctx, "2026-03-10", false); err != nil {
		t.Fatal(err)
	}
	if got := c.St.S.Funnel["2026-03-10"].Chats[triage.DDoc+funnelSep+triage.Include]; got != 1 {
		t.Fatalf("day one read %d documents, want 1 (funnel %v)", got, c.St.S.Funnel["2026-03-10"].Chats)
	}
	if c.St.S.Cursors[docObsKey("docs/late-doc")] == "" {
		t.Fatalf("the pass recorded nothing: %v", c.St.S.Cursors)
	}
	spec.fetched = obsDay2.Add(8 * time.Hour)
	c.Src = docKB(spec)
	if _, err := c.RunDaily(ctx, "2026-03-11", false); err != nil {
		t.Fatal(err)
	}
	if got := c.St.S.Funnel["2026-03-11"].Chats[triage.DDoc+funnelSep+triage.Include]; got != 0 {
		t.Errorf("day two read the same document again (funnel %v)", c.St.S.Funnel["2026-03-11"].Chats)
	}
}

// funnelSep joins a rule and an action in the funnel's keys (an arrow).
const funnelSep = "\u2192"

const ownBody = "My plan for the herb bed starts with basil.\n" +
	"\n" +
	"> The handbook says to sow herbs in spring.\n" +
	"> Keep the soil moist.\n" +
	"\n" +
	"The second paragraph is my own conclusion.\n" +
	"10:02 Sam Example: sow in april"

func authoredUnit(t *testing.T, signals []string, summary string) Unit {
	t.Helper()
	kb := docKB(docSpec{id: "herb-plan", updated: obsDay1.Add(time.Hour), signals: signals, content: ownBody, summary: summary})
	us, err := obsCurator(t, kb).units(context.Background(), "2026-03-10")
	if err != nil || len(us) != 1 {
		t.Fatalf("units: %d, %v", len(us), err)
	}
	return us[0]
}

func lineWith(t *testing.T, u Unit, sub string) norm.Line {
	t.Helper()
	for _, l := range u.Lines {
		if strings.Contains(l.Body, sub) {
			return l
		}
	}
	t.Fatalf("no line with %q in %v", sub, u.Lines)
	return norm.Line{}
}

// In a document the user wrote, the user's own body lines are the user's (WhoSelf, RoleUser, a direct statement);
// a quote block, a chat excerpt and the hub's summary line never are.
func TestAuthoredDocOwnLinesAreTheUsersAndQuotesAreNot(t *testing.T) {
	u := authoredUnit(t, []string{"authored"}, "Hub summary: a herb bed plan.")
	for _, sub := range []string{"herb bed starts with basil", "second paragraph is my own"} {
		l := lineWith(t, u, sub)
		if u.Who[l.N] != entry.WhoSelf || u.WhoWhy[l.N] != speaker.WhySelf || u.WhoAuthority[l.N] != entry.AuthDirectSelfStatement {
			t.Errorf("%q: who %q why %q authority %q", sub, u.Who[l.N], u.WhoWhy[l.N], u.WhoAuthority[l.N])
		}
		if r := voice.Role(l, ""); r != voice.RoleUser {
			t.Errorf("%q: role %q, want user", sub, r)
		}
	}
	for _, sub := range []string{"handbook says to sow", "Keep the soil moist", "Sam Example: sow in april", "Hub summary"} {
		l := lineWith(t, u, sub)
		if u.Who[l.N] != "" || voice.Role(l, "") == voice.RoleUser || l.Speaker != "" {
			t.Errorf("%q was taken for the user's: who %q speaker %q role %q", sub, u.Who[l.N], l.Speaker, voice.Role(l, ""))
		}
	}
}

// Documents the user did not write keep every line unattributed, as before.
func TestNonAuthoredDocLinesStayUnattributed(t *testing.T) {
	for _, signals := range [][]string{{"mentions"}, {"viewed"}, {"comment_mentions", "viewed"}, nil} {
		u := authoredUnit(t, signals, "")
		for _, l := range u.Lines {
			if l.Speaker != "" || u.Who[l.N] == entry.WhoSelf || voice.Role(l, "") == voice.RoleUser {
				t.Errorf("signals %v: line %q was attributed to the user", signals, l.Body)
			}
		}
	}
}

// When the hub's summary already carries the whole body, the lines are the hub's wording, not the author's.
func TestAuthoredDocWithBodyOnlyInHubSummaryHasNoOwnLines(t *testing.T) {
	u := authoredUnit(t, []string{"authored"}, ownBody)
	for _, l := range u.Lines {
		if l.Speaker == norm.Me || u.Who[l.N] == entry.WhoSelf {
			t.Errorf("a hub summary line was taken for the user's: %q", l.Body)
		}
	}
}

// The tier follows: the same unit decided by the triage is the user's own writing only when authored with a body.
func TestAuthoredDocUnitIsTierOwn(t *testing.T) {
	tcfg := Defaults().triage()
	for _, tc := range []struct {
		signals []string
		tier    string
	}{{[]string{"authored"}, triage.TierOwn}, {[]string{"mentions"}, triage.TierEngaged}, {nil, triage.TierEngaged}} {
		u := authoredUnit(t, tc.signals, "")
		d := triage.Decide(triage.Chat{Entity: u.Entity, Meta: u.Meta, Lines: u.Lines, Who: u.Who}, tcfg)
		if d.Tier != tc.tier || d.Action != triage.Include {
			t.Errorf("signals %v: tier %q action %q, want %q include", tc.signals, d.Tier, d.Action, tc.tier)
		}
	}
}

// A read of a day for a past date is not crowded by what the hub took in after it: the day's reads ask for what the
// hub took in only up to the day's end (kbsrc.WithObservedUntil), on both ways of listing.
type boundRecordingKB struct {
	*syntheticKB
	bounds []time.Time
}

func (b *boundRecordingKB) note(ctx context.Context) {
	u, _ := kbsrc.ObservedUntil(ctx)
	b.bounds = append(b.bounds, u)
}

func (b *boundRecordingKB) Recent(ctx context.Context, since, until time.Time) ([]wire.KBEntry, error) {
	b.note(ctx)
	return b.syntheticKB.Recent(ctx, since, until)
}

func (b *boundRecordingKB) RecentForKinds(ctx context.Context, since, until time.Time, _ []string) ([]wire.KBEntry, error) {
	b.note(ctx)
	return b.syntheticKB.Recent(ctx, since, until)
}

func TestDayReadBoundsWhatTheHubTookInToTheDaysEnd(t *testing.T) {
	kb := &boundRecordingKB{syntheticKB: docKB(docSpec{id: "d1", updated: obsDay1.Add(time.Hour), content: "Note about the orchard."})}
	c := obsCurator(t, kb.syntheticKB)
	c.Src = kb
	ctx := context.Background()
	if _, err := c.units(ctx, "2026-03-10"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.unitsWhereForKindsWithStats(ctx, "2026-03-10", []string{"docs"}, nil); err != nil {
		t.Fatal(err)
	}
	if len(kb.bounds) != 2 {
		t.Fatalf("%d listings, want 2", len(kb.bounds))
	}
	for i, got := range kb.bounds {
		if !got.Equal(obsDay2) {
			t.Errorf("listing %d bounded to %v, want the day's end %v", i, got, obsDay2)
		}
	}
}

// A pickup the read found empty or refused (metadata only, no body synced yet) does not use up the day's quota of
// pickups taken; but reads of pickups are bounded all the same.
func TestShellPickupsDoNotUseTheDaysQuota(t *testing.T) {
	var specs []docSpec
	for i := 0; i < docObsPickupCap+10; i++ {
		specs = append(specs, docSpec{id: fmt.Sprintf("a-shell-%03d", i), updated: obsOld, seen: obsDay1.Add(time.Hour), bodyState: "pending_sync"})
	}
	for i := 0; i < 10; i++ {
		specs = append(specs, docSpec{id: fmt.Sprintf("b-real-%03d", i), updated: obsOld, seen: obsDay1.Add(2 * time.Hour), content: fmt.Sprintf("Real note %d about the orchard.", i)})
	}
	c := obsCurator(t, docKB(specs...))
	us, err := c.units(context.Background(), "2026-03-10")
	if err != nil {
		t.Fatal(err)
	}
	if len(us) != 10 {
		t.Errorf("read %d units, want the 10 real ones although %d shells came first", len(us), docObsPickupCap+10)
	}
}

func TestPickupReadsAreBoundedEvenWhenAllAreShells(t *testing.T) {
	var specs []docSpec
	for i := 0; i < docObsPickupReads; i++ {
		specs = append(specs, docSpec{id: fmt.Sprintf("a-shell-%03d", i), updated: obsOld, seen: obsDay1.Add(time.Hour), bodyState: "pending_sync"})
	}
	specs = append(specs, docSpec{id: "b-real", updated: obsOld, seen: obsDay1.Add(2 * time.Hour), content: "A real note past the bound."})
	c := obsCurator(t, docKB(specs...))
	us, err := c.units(context.Background(), "2026-03-10")
	if err != nil {
		t.Fatal(err)
	}
	if len(us) != 0 {
		t.Errorf("read %d units past the bound on pickup reads", len(us))
	}
}

// A document stored on the day, its body fetched after the day ended: the day still reads it (the hub's own listing
// by observed_since knows it by the time it was first stored), and the later day does not read it again.
func TestPickupWhoseBodyArrivedAfterTheDayBelongsToTheDayItWasStored(t *testing.T) {
	spec := docSpec{id: "late-body", updated: obsOld, seen: obsDay1.Add(14 * time.Hour), fetched: obsDay2.Add(time.Hour), revision: 1, content: "Greenhouse notes written long before."}
	c := obsCurator(t, docKB(spec))
	us, err := c.units(context.Background(), "2026-03-10")
	if err != nil || len(us) != 1 {
		t.Fatalf("the day it was stored did not read it: %d units, err %v", len(us), err)
	}
	c.commitDocObserved("2026-03-10", docObservations(us))
	if us, err = c.units(context.Background(), "2026-03-11"); err != nil || len(us) != 0 {
		t.Errorf("the next day read it again: %d units, err %v", len(us), err)
	}
}

func authoredContentUnit(t *testing.T, content string) Unit {
	t.Helper()
	kb := docKB(docSpec{id: "trellis-plan", updated: obsDay1.Add(time.Hour), signals: []string{"authored"}, content: content})
	us, err := obsCurator(t, kb).units(context.Background(), "2026-03-10")
	if err != nil || len(us) != 1 {
		t.Fatalf("units: %d, %v", len(us), err)
	}
	return us[0]
}

func decideUnit(u Unit) triage.Decision {
	return triage.Decide(triage.Chat{Entity: u.Entity, Meta: u.Meta, Lines: u.Lines, Who: u.Who}, Defaults().triage())
}

// A multi-line drafted document ending with an agent footer is ghostwritten as a whole: none of its body lines are
// attributed to the user, and it is not raised to TierOwn or the authored base score.
func TestAuthoredDocMultiLineDraftWithFooterIsWholeGhost(t *testing.T) {
	body := strings.Join([]string{
		"Drafted overview of the trellis spacing.",
		"Drafted watering schedule for summer.",
		"",
		"Drafted closing checklist.",
		"🤖 Generated with [Claude Code](https://claude.com/claude-code)",
	}, "\n")
	u := authoredContentUnit(t, body)
	for _, sub := range []string{"Drafted overview", "Drafted watering", "Drafted closing", "Generated with"} {
		l := lineWith(t, u, sub)
		if l.Speaker != voice.Ghost || u.Who[l.N] != "" || voice.Role(l, "") == voice.RoleUser {
			t.Errorf("%q was taken for the user's: speaker %q who %q", sub, l.Speaker, u.Who[l.N])
		}
	}
	if d := decideUnit(u); d.Tier == triage.TierOwn || d.Score == triage.AuthoredDocScore || d.Score == triage.AuthoredLongDocScore {
		t.Errorf("whole-ghost doc raised: tier %q score %v", d.Tier, d.Score)
	}
}

// Discussing AI generation in the middle of a user-written document, or quoting one middle paragraph with a trace in a
// longer document, does not disqualify the user's surrounding prose.
func TestAuthoredDocMiddleAIGenerationMentionKeepsOwnBody(t *testing.T) {
	u := authoredContentUnit(t, "My opening note on the trellis spacing.\n\nWe evaluated AI-generated outlines and kept our handwritten guide.\n\nMy closing recommendation.")
	for _, sub := range []string{"My opening note", "AI-generated outlines", "My closing recommendation"} {
		if l := lineWith(t, u, sub); u.Who[l.N] != entry.WhoSelf {
			t.Errorf("%q: who %q, want self", sub, u.Who[l.N])
		}
	}
	if d := decideUnit(u); d.Tier != triage.TierOwn {
		t.Errorf("tier = %q, want %q", d.Tier, triage.TierOwn)
	}

	longWithMiddleTrace := strings.Join([]string{
		"Opening line 1 of my guide.",
		"Opening line 2 of my guide.",
		"Opening line 3 of my guide.",
		"Opening line 4 of my guide.",
		"Opening line 5 of my guide.",
		"",
		"Sample block pasted mid-doc.",
		"Drafted by Claude for comparison.",
		"",
		"Closing line 1 of my guide.",
		"Closing line 2 of my guide.",
		"Closing line 3 of my guide.",
		"Closing line 4 of my guide.",
		"Closing line 5 of my guide.",
	}, "\n")
	u2 := authoredContentUnit(t, longWithMiddleTrace)
	if l := lineWith(t, u2, "Opening line 1"); u2.Who[l.N] != entry.WhoSelf {
		t.Errorf("opening line lost self attribution: who %q", u2.Who[l.N])
	}
	if l := lineWith(t, u2, "Closing line 5"); u2.Who[l.N] != entry.WhoSelf {
		t.Errorf("closing line lost self attribution: who %q", u2.Who[l.N])
	}
	for _, sub := range []string{"Sample block pasted", "Drafted by Claude"} {
		if l := lineWith(t, u2, sub); l.Speaker != voice.Ghost || u2.Who[l.N] != "" {
			t.Errorf("middle trace line %q: speaker %q who %q, want ghost/empty", sub, l.Speaker, u2.Who[l.N])
		}
	}
	if d := decideUnit(u2); d.Tier != triage.TierOwn {
		t.Errorf("long doc with middle trace tier = %q, want %q", d.Tier, triage.TierOwn)
	}
}

// A long user-authored document with numbered lists and headings stays attributed to the user and gets the long base score.
func TestAuthoredDocLongNumberedListStaysOwn(t *testing.T) {
	var parts []string
	parts = append(parts, "# Seasonal Greenhouse Checklist")
	for i := 1; i <= 16; i++ {
		parts = append(parts, fmt.Sprintf("%d. Inspect irrigation line %d, verify soil moisture readings, and record temperature logs.", i, i))
	}
	u := authoredContentUnit(t, strings.Join(parts, "\n"))
	for _, sub := range []string{"Seasonal Greenhouse Checklist", "Inspect irrigation line 1,", "Inspect irrigation line 16,"} {
		if l := lineWith(t, u, sub); u.Who[l.N] != entry.WhoSelf || l.Speaker != norm.Me {
			t.Errorf("%q: speaker %q who %q, want me/self", sub, l.Speaker, u.Who[l.N])
		}
	}
	if d := decideUnit(u); d.Tier != triage.TierOwn || d.Score != triage.AuthoredLongDocScore {
		t.Errorf("long numbered list doc: tier %q score %v, want %q / %d", d.Tier, d.Score, triage.TierOwn, triage.AuthoredLongDocScore)
	}
}

// When the only body line is an agent's, no line is the user's: the document is not raised to the user's own tier or
// to the authored base score.
func TestAuthoredDocWithOnlyAgentLinesIsNotRaised(t *testing.T) {
	u := authoredContentUnit(t, "🤖 Generated with [Claude Code](https://claude.com/claude-code)")
	d := decideUnit(u)
	if d.Tier == triage.TierOwn || d.Score == triage.AuthoredDocScore || d.Score == triage.AuthoredLongDocScore {
		t.Errorf("tier %q score %v", d.Tier, d.Score)
	}
}

// A reply lead-in, the unmarked reply under it and a fenced paste are not the author's; the author's own line is.
func TestAuthoredDocReplyAndFencedPasteAreNotTheUsers(t *testing.T) {
	u := authoredContentUnit(t, "Intro line about the trellis.\n```\nfenced paste line\n```\nOn Tue, Mar 3, 2026 at 10:00, Sam Example wrote:\n- First reply bullet.\nUnmarked reply text.")
	if l := lineWith(t, u, "Intro line"); u.Who[l.N] != entry.WhoSelf {
		t.Errorf("the author's line: who %q", u.Who[l.N])
	}
	for _, sub := range []string{"fenced paste line", "wrote:", "First reply bullet", "Unmarked reply text"} {
		if l := lineWith(t, u, sub); l.Speaker != "" || u.Who[l.N] != "" {
			t.Errorf("%q was taken for the user's: speaker %q who %q", sub, l.Speaker, u.Who[l.N])
		}
	}
}

// A body the pass renders as nothing of the user's (all of it in a quote) leaves the authored document as engaged.
func TestAuthoredDocWholeBodyQuotedIsNotTierOwn(t *testing.T) {
	u := authoredContentUnit(t, "> Quoted handbook paragraph one.\n> Quoted handbook paragraph two.")
	if d := decideUnit(u); d.Tier == triage.TierOwn || d.Score == triage.AuthoredDocScore {
		t.Errorf("tier %q score %v", d.Tier, d.Score)
	}
}

// Stopping after Stage 1 writes the frozen S1 snapshot without committing docobs; resuming from the frozen snapshot
// skips the KB read, preserves ObsFP/ObsHash on admitted document units, commits docobs at S5, and prevents the next
// day from re-reading the unchanged pickup.
func TestFrozenSnapshotResumeCommitsDocObserved(t *testing.T) {
	spec := docSpec{id: "late-resume-doc", updated: obsOld, seen: obsDay1.Add(9 * time.Hour), fetched: obsDay1.Add(9 * time.Hour), revision: 1,
		content: "Notes on the greenhouse vents and the cold frame schedule."}
	c := obsCurator(t, docKB(spec))
	c.Model = &stub.Model{}
	c.Cfg.Mode = "shadow"

	ctx1, cancel1 := context.WithCancel(context.Background())
	c.DailyStageHook = func(stage string) {
		if stage == DailyStageS1 {
			cancel1()
		}
	}
	if _, err := c.RunDaily(ctx1, "2026-03-10", false); !errors.Is(err, context.Canceled) {
		t.Fatalf("first run err = %v, want context.Canceled", err)
	}
	if got := c.St.S.Cursors[docObsKey("docs/late-resume-doc")]; got != "" {
		t.Fatalf("uncommitted pass wrote docobs cursor %q", got)
	}

	// Resume on the same store and checkpoint: S1 must come from the frozen snapshot (0 Recent/Get/Day/Owner calls)
	// and still commit docobs.
	counter := &countingDailySource{Source: c.Src}
	c.Src = counter
	c.DailyStageHook = nil
	if _, err := c.RunDaily(context.Background(), "2026-03-10", false); err != nil {
		t.Fatalf("resumed run: %v", err)
	}
	for _, method := range []string{"Recent", "RecentForKinds", "Get", "Day", "Owner"} {
		if n := counter.counts()[method]; n != 0 {
			t.Errorf("resumed run called KB %s %d time(s), want 0", method, n)
		}
	}
	if got := c.St.S.Cursors[docObsKey("docs/late-resume-doc")]; got == "" {
		t.Fatalf("resumed pass did not commit docobs cursor: %v", c.St.S.Cursors)
	}

	// The next day must see the committed docobs cursor and skip the unchanged pickup.
	spec.fetched = obsDay2.Add(8 * time.Hour)
	c.Src = docKB(spec)
	if _, err := c.RunDaily(context.Background(), "2026-03-11", false); err != nil {
		t.Fatalf("next day run: %v", err)
	}
	if got := c.St.S.Funnel["2026-03-11"].Chats[triage.DDoc+funnelSep+triage.Include]; got != 0 {
		t.Errorf("day two read the resumed pickup again (funnel %v)", c.St.S.Funnel["2026-03-11"].Chats)
	}
}

// On the pickup path (a document written before the day and stored on the day), a document whose only signal is
// "mentions" (merely linked in chat) is skipped and logged, while authored, viewed, comment_mentions, mixed signals
// and signal-free sources are kept; a same-day document with only "mentions" stays on the normal path.
func TestPickupSkipsMentionsOnlyDocsAndKeepsOthers(t *testing.T) {
	kb := docKB(
		docSpec{id: "old-mentions-only", updated: obsOld, seen: obsDay1.Add(time.Hour), signals: []string{"mentions"}, content: "Old doc only linked in chat."},
		docSpec{id: "old-viewed", updated: obsOld, seen: obsDay1.Add(time.Hour), signals: []string{"viewed"}, content: "Old doc the user viewed."},
		docSpec{id: "old-authored", updated: obsOld, seen: obsDay1.Add(time.Hour), signals: []string{"authored"}, content: "Old doc the user wrote."},
		docSpec{id: "old-comment-mention", updated: obsOld, seen: obsDay1.Add(time.Hour), signals: []string{"comment_mentions"}, content: "Old doc with a comment mention."},
		docSpec{id: "old-mentions-and-viewed", updated: obsOld, seen: obsDay1.Add(time.Hour), signals: []string{"mentions", "viewed"}, content: "Old doc linked and viewed."},
		docSpec{id: "old-no-signals", updated: obsOld, seen: obsDay1.Add(time.Hour), signals: nil, content: "Old doc from a source without signals."},
		docSpec{id: "today-mentions-only", updated: obsDay1.Add(2 * time.Hour), signals: []string{"mentions"}, content: "Document updated today and linked in chat."},
	)
	var logs []string
	c := obsCurator(t, kb)
	c.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	us, err := c.units(context.Background(), "2026-03-10")
	if err != nil {
		t.Fatal(err)
	}
	got := unitRefs(us)
	if _, ok := got["docs/old-mentions-only"]; ok {
		t.Errorf("mentions-only old pickup was not skipped")
	}
	for _, want := range []string{
		"docs/old-viewed",
		"docs/old-authored",
		"docs/old-comment-mention",
		"docs/old-mentions-and-viewed",
		"docs/old-no-signals",
		"docs/today-mentions-only",
	} {
		if _, ok := got[want]; !ok {
			t.Errorf("expected %s to be kept, got %v", want, got)
		}
	}
	if !strings.Contains(strings.Join(logs, "\n"), "mentions_only=1") {
		t.Errorf("skip log missing mentions_only=1: %v", logs)
	}
}

// When no model is available and nothing is digested, the daily pass does not commit docobs records so a later run
// with a model still reads the pickup.
func TestDailyWithoutModelDoesNotCommitDocObserved(t *testing.T) {
	ctx := context.Background()
	spec := docSpec{id: "late-nomodel-doc", updated: obsOld, seen: obsDay1.Add(9 * time.Hour), revision: 1,
		content: "Notes on the greenhouse vents and the cold frame schedule."}
	c := obsCurator(t, docKB(spec))
	c.Model = nil
	c.Cfg.Mode = "shadow"
	if _, err := c.RunDaily(ctx, "2026-03-10", false); err != nil {
		t.Fatal(err)
	}
	if got := c.St.S.Cursors[docObsKey("docs/late-nomodel-doc")]; got != "" {
		t.Fatalf("no-model pass committed docobs cursor %q", got)
	}
}
