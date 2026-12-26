package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/bits"
	"math/rand"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func testExitQuarantine(t testing.TB, ids ...string) *entry.ExitQuarantine {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"version": 1, "ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	q, reason, _ := entry.ParseExitQuarantine(raw)
	if q == nil {
		t.Fatalf("ParseExitQuarantine failed: %s", reason)
	}
	return q
}

// oracleQueryLiveRecallCandidates is a test-only brute-force full-scan reference
// oracle used strictly for differential parity testing against the production
// inverted-index lookup path.
func oracleQueryLiveRecallCandidates(
	in RecallProjectionInputs,
	derived *recallSnapshotDerived,
	req memsrc.RecallRequest,
	opts memsrc.RecallIndexOptions,
) ([]memsrc.RecallItem, *memsrc.RecallCorpusStats) {
	allowLife := memsrc.RecallRequestAllowsLife(req)
	day := opts.NowDay
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}

	var wantIDs map[string]bool
	if req.Trigger == memsrc.RecallTriggerMissRetry && len(req.ItemIDs) > 0 {
		wantIDs = make(map[string]bool, len(req.ItemIDs))
		for _, id := range req.ItemIDs {
			if id = strings.TrimSpace(id); id != "" {
				wantIDs[id] = true
			}
		}
	}

	qTerms := memsrc.TokenizeRecallQueryTerms(req.Query)
	if len(qTerms) > 64 {
		qTerms = qTerms[:64]
	}
	ents, projs := memsrc.NormalizeRecallRequestAnchors(req.Entities, req.Projects)
	if len(qTerms) == 0 && len(ents) == 0 && len(projs) == 0 && len(wantIDs) == 0 {
		return nil, nil
	}
	if len(qTerms) == 0 && len(ents) == 0 && len(projs) == 0 {
		return projectExplicitLiveIDs(in, wantIDs, derived, allowLife, opts, day), nil
	}

	matcher := memsrc.NewRecallTokenMatcher(qTerms, ents, projs)
	var df [64]int
	var entDF, projDF [16]int
	totalDocs := 0

	var cands, sidecarCands []liveScanCand
	var aBuf, bBuf [16]string
	record := func(aM, bM uint64, eM, pM uint16) bool {
		hit := aM | bM
		for m := hit; m != 0; m &= m - 1 {
			df[bits.TrailingZeros64(m)]++
		}
		for m := eM; m != 0; m &= m - 1 {
			entDF[bits.TrailingZeros16(m)]++
		}
		for m := pM; m != 0; m &= m - 1 {
			projDF[bits.TrailingZeros16(m)]++
		}
		return hit != 0 || eM != 0 || pM != 0
	}

	if in.State != nil {
		for _, e := range in.State.Entries {
			if !liveEligibleEntry(in.State, e, derived.entityNames, derived.excluded, allowLife) || req.ExitQuarantine.Has(e.ID) {
				continue
			}
			totalDocs++
			mt := memsrc.ExtractRecallMatchText(aBuf[:0], bBuf[:0], e, nil, nil, derived.entityNames)
			aM, bM, eM, pM := matcher.Match(mt)
			if record(aM, bM, eM, pM) {
				cands = append(cands, liveScanCand{e: e, anchorMask: aM, bodyMask: bM, entMask: eM, projMask: pM})
			}
		}
	}
	for i := range derived.sidecars {
		cls := derived.sidecarCls[i]
		if cls == memsrc.RecallPrivacyBlock || (cls == memsrc.RecallPrivacyOwnerPrivate && !allowLife) || req.ExitQuarantine.Has(derived.sidecars[i].ID) {
			continue
		}
		totalDocs++
		mt := memsrc.ExtractRecallMatchText(aBuf[:0], bBuf[:0], nil, &derived.sidecars[i], nil, nil)
		aM, bM, eM, pM := matcher.Match(mt)
		if record(aM, bM, eM, pM) {
			sidecarCands = append(sidecarCands, liveScanCand{sidecarIdx: i, anchorMask: aM, bodyMask: bM, entMask: eM, projMask: pM})
		}
	}

	stats := &memsrc.RecallCorpusStats{TotalDocs: totalDocs}
	var allWeights [64]int
	var activeMask uint64
	if len(qTerms) > 0 {
		stats.TermDF = make([]int, len(qTerms))
		for i := range qTerms {
			stats.TermDF[i] = df[i]
			allWeights[i] = memsrc.RecallTermIDFWeight(df[i], totalDocs)
		}
		if totalDocs >= 500 {
			memsrc.SuppressRecallBigramValleys(qTerms, stats.TermDF, allWeights[:len(qTerms)])
		}
		for i := range qTerms {
			if allWeights[i] > 0 {
				activeMask |= uint64(1) << uint(i)
			}
		}
	}
	var entWeights, projWeights [16]int
	var entSpecific, projSpecific [16]bool
	if len(ents) > 0 {
		stats.EntityDF = make(map[string]int, len(ents))
		for i, ent := range ents {
			stats.EntityDF[ent] = entDF[i]
			entWeights[i], entSpecific[i] = memsrc.RecallStructuredTermWeight(entDF[i], totalDocs, true)
		}
	}
	if len(projs) > 0 {
		stats.ProjectDF = make(map[string]int, len(projs))
		for i, pr := range projs {
			stats.ProjectDF[pr] = projDF[i]
			projWeights[i], projSpecific[i] = memsrc.RecallStructuredTermWeight(projDF[i], totalDocs, false)
		}
	}
	if activeMask == 0 && len(ents) == 0 && len(projs) == 0 {
		if len(wantIDs) > 0 {
			return projectExplicitLiveIDs(in, wantIDs, derived, allowLife, opts, day), stats
		}
		return nil, stats
	}

	weightsSlice := allWeights[:len(qTerms)]
	queryBudget := memsrc.RecallQueryIDFBudget(qTerms, weightsSlice, stats.TermDF)
	minFloor := memsrc.RecallMinRelevanceFloor(totalDocs, queryBudget)
	effSlots := memsrc.RecallQueryEffectiveTermCount(qTerms)

	scoreCand := func(c liveScanCand) (int, bool) {
		aMask := c.anchorMask & activeMask
		bMask := c.bodyMask & activeMask &^ aMask
		if aMask == 0 && bMask == 0 && c.entMask == 0 && c.projMask == 0 {
			return 0, false
		}
		contentScore, specHits := 0, 0
		for m := c.entMask; m != 0; m &= m - 1 {
			i := bits.TrailingZeros16(m)
			contentScore += entWeights[i]
			if entSpecific[i] {
				specHits++
			}
		}
		for m := c.projMask; m != 0; m &= m - 1 {
			i := bits.TrailingZeros16(m)
			contentScore += projWeights[i]
			if projSpecific[i] {
				specHits++
			}
		}
		termScore, distinctHits := memsrc.ScoreRecallTermMasks(qTerms, weightsSlice, bMask, aMask)
		contentScore += termScore
		if (specHits == 0 && effSlots >= 4 && distinctHits < 2) || contentScore < minFloor {
			return 0, false
		}
		return contentScore, true
	}

	const maxLiveCandidates = 32
	var top [maxLiveCandidates]liveRecallHit
	topN, minIdx, minScore := 0, 0, 0
	recomputeMin := func() {
		minIdx, minScore = 0, top[0].score
		for i := 1; i < topN; i++ {
			if top[i].score < minScore || (top[i].score == minScore && top[i].e.ID > top[minIdx].e.ID) {
				minIdx, minScore = i, top[i].score
			}
		}
	}
	for _, c := range cands {
		score, ok := scoreCand(c)
		if !ok {
			continue
		}
		if c.e.Status == entry.Stable {
			score += 10
		}
		if c.e.Pinned || c.e.User != nil {
			score += 10
		}
		if topN < maxLiveCandidates {
			top[topN] = liveRecallHit{e: c.e, score: score}
			topN++
			if topN == maxLiveCandidates {
				recomputeMin()
			}
		} else if score > minScore || (score == minScore && c.e.ID < top[minIdx].e.ID) {
			top[minIdx] = liveRecallHit{e: c.e, score: score}
			recomputeMin()
		}
	}

	winSlice := top[:topN]
	sort.Slice(winSlice, func(i, j int) bool {
		if winSlice[i].score != winSlice[j].score {
			return winSlice[i].score > winSlice[j].score
		}
		return winSlice[i].e.ID < winSlice[j].e.ID
	})

	out := make([]memsrc.RecallItem, 0, topN+len(sidecarCands))
	seen := make(map[string]bool, topN+len(wantIDs))
	if in.State != nil && topN > 0 {
		for _, h := range winSlice {
			src := recallSourceFromEntryWithLookup(in.State, h.e, derived.entityNames, derived.excluded)
			if entryTombstoned(in.State, h.e, derived.excluded, in.Tombstones) {
				src.Tombstoned = true
			}
			if it, _, ok := memsrc.ProjectRecallSource(src, opts, day); ok {
				out = append(out, it)
				seen[it.ID] = true
			}
		}
	}
	for _, c := range sidecarCands {
		if _, ok := scoreCand(c); !ok {
			continue
		}
		if it, _, ok := memsrc.ProjectRecallSource(derived.sidecars[c.sidecarIdx], opts, day); ok && !seen[it.ID] {
			out = append(out, it)
			seen[it.ID] = true
		}
	}
	if len(wantIDs) > 0 {
		for _, it := range projectExplicitLiveIDs(in, wantIDs, derived, allowLife, opts, day) {
			if !seen[it.ID] {
				out = append(out, it)
				seen[it.ID] = true
			}
		}
	}
	return out, stats
}

func assertLiveRecallParity(
	t *testing.T,
	label string,
	gotItems []memsrc.RecallItem, gotStats *memsrc.RecallCorpusStats,
	wantItems []memsrc.RecallItem, wantStats *memsrc.RecallCorpusStats,
) {
	t.Helper()
	if (gotStats == nil) != (wantStats == nil) {
		t.Fatalf("%s: stats nil mismatch got=%v want=%v", label, gotStats != nil, wantStats != nil)
	}
	if gotStats != nil {
		if gotStats.TotalDocs != wantStats.TotalDocs {
			t.Fatalf("%s: TotalDocs got=%d want=%d", label, gotStats.TotalDocs, wantStats.TotalDocs)
		}
		if len(gotStats.TermDF) != len(wantStats.TermDF) {
			t.Fatalf("%s: TermDF len got=%d want=%d", label, len(gotStats.TermDF), len(wantStats.TermDF))
		}
		for i := range wantStats.TermDF {
			if gotStats.TermDF[i] != wantStats.TermDF[i] {
				t.Fatalf("%s: TermDF[%d] got=%d want=%d", label, i, gotStats.TermDF[i], wantStats.TermDF[i])
			}
		}
		if len(gotStats.EntityDF) != len(wantStats.EntityDF) {
			t.Fatalf("%s: EntityDF len got=%d want=%d", label, len(gotStats.EntityDF), len(wantStats.EntityDF))
		}
		for k, wv := range wantStats.EntityDF {
			if gotStats.EntityDF[k] != wv {
				t.Fatalf("%s: EntityDF[%q] got=%d want=%d", label, k, gotStats.EntityDF[k], wv)
			}
		}
		if len(gotStats.ProjectDF) != len(wantStats.ProjectDF) {
			t.Fatalf("%s: ProjectDF len got=%d want=%d", label, len(gotStats.ProjectDF), len(wantStats.ProjectDF))
		}
		for k, wv := range wantStats.ProjectDF {
			if gotStats.ProjectDF[k] != wv {
				t.Fatalf("%s: ProjectDF[%q] got=%d want=%d", label, k, gotStats.ProjectDF[k], wv)
			}
		}
	}
	if len(gotItems) != len(wantItems) {
		t.Fatalf("%s: item count got=%d want=%d", label, len(gotItems), len(wantItems))
	}
	for i := range wantItems {
		if gotItems[i].ID != wantItems[i].ID || gotItems[i].Rank != wantItems[i].Rank || gotItems[i].Text != wantItems[i].Text {
			t.Fatalf("%s: item[%d] mismatch got=(%s rank=%d) want=(%s rank=%d)",
				label, i, gotItems[i].ID, gotItems[i].Rank, wantItems[i].ID, wantItems[i].Rank)
		}
	}
}

func TestRecallLiveIndex_Differential10kParity(t *testing.T) {
	rng := rand.New(rand.NewSource(20261226))

	// Build a diverse 1,200-entry synthetic corpus (> 500 to exercise DF cutoff,
	// bigram valley suppression, word bitsets >= 512, public/private split,
	// anchors vs body, mixed CJK/ASCII, case variations, compounds, non-CJK Unicode).
	cjkPool := make([]string, 80)
	for i := range cjkPool {
		cjkPool[i] = synthCJKWord(rune(0x4e00+i*13), 2+i%4)
	}
	rareCJK := make([]string, 30)
	for i := range rareCJK {
		rareCJK[i] = synthCJKWord(rune(0x7400+i*9), 3+i%3)
	}
	asciiCommon := []string{"routine", "config", "system", "deploy", "api", "db", "v2", "go", "ops", "cli-tool", "sub_task", "svc:prod"}
	asciiRare := []string{"quasar", "zephyr", "obsidian", "subroutine", "redeployment", "k8s-mesh", "grpc_proxy", "v3:canary", "xz", "q9", "café", "テスト", "αβ"}

	entries := make(map[string]*entry.Entry, 1200)
	contacts := map[string]*entry.Contact{
		"person:c1": {Person: "person:c1", Name: "Alice Chen", Aliases: []string{"Alice", cjkPool[0]}},
		"person:c2": {Person: "person:c2", Name: "Bob Lin", Aliases: []string{"Bob", rareCJK[0]}},
		"person:ex": {Person: "person:ex", Name: "Muted User", PortraitTier: "excluded"},
	}

	domains := []string{"work", "work", "general", "life", "health"}
	facets := []entry.Facet{entry.World, entry.Judgement, entry.Interaction, entry.People, entry.Persona, entry.Workflow}
	statuses := []entry.Status{entry.Stable, entry.Candidate, entry.Dormant}

	for i := 0; i < 1200; i++ {
		id := fmt.Sprintf("diff-%04d", i)
		var b strings.Builder
		// High-DF common words so some exceed 512 and trigger word bitsets + 4% cutoff.
		if i < 650 {
			b.WriteString("Routine ")
		}
		if i < 580 {
			b.WriteString("CONFIG ")
		}
		b.WriteString(cjkPool[rng.Intn(len(cjkPool))])
		b.WriteByte(' ')
		b.WriteString(cjkPool[rng.Intn(len(cjkPool))])
		b.WriteByte(' ')
		b.WriteString(asciiCommon[rng.Intn(len(asciiCommon))])
		if rng.Intn(8) == 0 {
			b.WriteByte(' ')
			b.WriteString(rareCJK[rng.Intn(len(rareCJK))])
		}
		if rng.Intn(10) == 0 {
			b.WriteByte(' ')
			b.WriteString(asciiRare[rng.Intn(len(asciiRare))])
		}
		if rng.Intn(25) == 0 {
			b.WriteString(" a b ")
		}
		var taskHint, obj, person string
		if rng.Intn(5) == 0 {
			taskHint = rareCJK[rng.Intn(len(rareCJK))] + " " + asciiCommon[rng.Intn(len(asciiCommon))]
		}
		if rng.Intn(6) == 0 {
			obj = asciiRare[rng.Intn(len(asciiRare))]
		}
		if rng.Intn(12) == 0 {
			person = "person:c1"
		} else if rng.Intn(15) == 0 {
			person = "person:c2"
		} else if rng.Intn(40) == 0 {
			person = "person:ex"
		}
		dom := domains[rng.Intn(len(domains))]
		e := &entry.Entry{
			ID: id, Facet: facets[rng.Intn(len(facets))], Status: statuses[rng.Intn(len(statuses))],
			Domain: dom, Text: b.String(), TaskHint: taskHint, Object: obj, Person: person,
			Pinned:     rng.Intn(10) == 0,
			ActiveDays: []string{"2026-12-10", "2026-12-14"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
		if e.Facet == entry.People {
			e.Part = entry.PartFact
		}
		entries[id] = e
	}

	st := &store.State{Entries: entries, Contacts: contacts}
	in := RecallProjectionInputs{State: st}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
	inv := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"

	queryParts := make([]string, 0, len(cjkPool)+len(rareCJK)+len(asciiCommon)+len(asciiRare))
	queryParts = append(queryParts, cjkPool[:20]...)
	queryParts = append(queryParts, rareCJK...)
	queryParts = append(queryParts, asciiCommon...)
	queryParts = append(queryParts, asciiRare...)
	entityPool := []string{"Alice", "Bob", "Alice Chen", "a b", "café", "テスト", "αβ", "routine", "quasar", rareCJK[0], cjkPool[0], "k8s-mesh", "go", "v2"}

	const totalTrials = 10000
	for trial := 0; trial < totalTrials; trial++ {
		nParts := 1 + rng.Intn(5)
		var qb strings.Builder
		for k := 0; k < nParts; k++ {
			if k > 0 {
				qb.WriteByte(' ')
			}
			tok := queryParts[rng.Intn(len(queryParts))]
			if rng.Intn(3) == 0 {
				tok = strings.ToUpper(tok)
			}
			qb.WriteString(tok)
		}
		req := memsrc.RecallRequest{
			Trigger:             memsrc.RecallTriggerTurnOpen,
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: rng.Intn(2) == 0,
			Query:               qb.String(),
		}
		if rng.Intn(3) == 0 {
			req.Entities = []string{entityPool[rng.Intn(len(entityPool))]}
		}
		if rng.Intn(4) == 0 {
			req.Projects = []string{entityPool[rng.Intn(len(entityPool))]}
		}
		if rng.Intn(5) == 0 {
			qids := make([]string, 0, 4)
			for k := 0; k < 1+rng.Intn(4); k++ {
				qids = append(qids, fmt.Sprintf("diff-%04d", rng.Intn(1200)))
			}
			req.ExitQuarantine = testExitQuarantine(t, qids...)
		}

		gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, derived, req, opts)
		wantItems, wantStats := oracleQueryLiveRecallCandidates(in, derived, req, opts)
		assertLiveRecallParity(t, fmt.Sprintf("trial=%d q=%q ents=%v projs=%v priv=%v", trial, req.Query, req.Entities, req.Projects, req.IsOwnerPrivateSpace),
			gotItems, gotStats, wantItems, wantStats)
	}
}

func TestRecallLiveIndex_RandomMutationsAndSnapshotSwapParity(t *testing.T) {
	rng := rand.New(rand.NewSource(20261227))
	rareCJK := make([]string, 15)
	for i := range rareCJK {
		rareCJK[i] = synthCJKWord(rune(0x7800+i*7), 4)
	}
	words := []string{"alpha", "bravo", "charlie", "routine", "deploy", "k8s-mesh", "go", "v2"}

	makeState := func(n int) *store.State {
		entries := make(map[string]*entry.Entry, n)
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("mut-%04d", i)
			entries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text:       rareCJK[i%len(rareCJK)] + " " + words[i%len(words)] + fmt.Sprintf(" item %d", i),
				ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
				Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			}
		}
		return &store.State{
			Entries: entries,
			Contacts: map[string]*entry.Contact{
				"person:p1": {Person: "person:p1", Name: "Carol Wu", Aliases: []string{"Carol"}},
			},
		}
	}

	curState := makeState(700)
	curIn := RecallProjectionInputs{State: curState}
	curDerived := buildRecallSnapshotDerived(curIn, recallSnapshotKey{state: curState})
	inv := buildRecallLiveIndexCtx(context.Background(), curState, curDerived.entityNames, curDerived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"

	nextID := 700
	for step := 0; step < 250; step++ {
		// Copy-on-write state clone (sharing unchanged *entry.Entry pointers, just like Publish/Overlay).
		nextEntries := maps.Clone(curState.Entries)
		nextContacts := maps.Clone(curState.Contacts)
		nextState := &store.State{Entries: nextEntries, Contacts: nextContacts}

		op := rng.Intn(6)
		switch op {
		case 0: // Add new entry
			id := fmt.Sprintf("mut-%04d", nextID)
			nextID++
			nextEntries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text:       rareCJK[rng.Intn(len(rareCJK))] + " " + words[rng.Intn(len(words))] + " added",
				ActiveDays: []string{"2026-12-25"}, Sessions: 1, Count: 1,
				Last: "2026-12-25", Updated: "2026-12-25T10:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-25"}},
			}
		case 1: // Withdraw (mark wrong) via cloned entry
			id := fmt.Sprintf("mut-%04d", rng.Intn(nextID))
			if e := nextEntries[id]; e != nil {
				cp := e.Clone()
				cp.Verdicts = append(cp.Verdicts, entry.Verdict{Mark: "wrong", At: "2026-12-25T10:00:00Z"})
				nextEntries[id] = cp
			}
		case 2: // Restore entry via cloned entry
			id := fmt.Sprintf("mut-%04d", rng.Intn(nextID))
			if e := nextEntries[id]; e != nil {
				cp := e.Clone()
				cp.Status = entry.Stable
				cp.Verdicts = append(cp.Verdicts, entry.Verdict{Mark: "right", At: "2026-12-25T10:01:00Z"})
				cp.Deleted = false
				nextEntries[id] = cp
			}
		case 3: // Hard delete from map
			id := fmt.Sprintf("mut-%04d", rng.Intn(nextID))
			delete(nextEntries, id)
		case 4: // Flip domain between work / life / health
			id := fmt.Sprintf("mut-%04d", rng.Intn(nextID))
			if e := nextEntries[id]; e != nil {
				cp := e.Clone()
				doms := []string{"work", "life", "health"}
				cp.Domain = doms[rng.Intn(len(doms))]
				nextEntries[id] = cp
			}
		case 5: // Toggle contact exclusion / alias
			c := *nextContacts["person:p1"]
			if c.PortraitTier == "excluded" {
				c.PortraitTier = ""
			} else {
				c.PortraitTier = "excluded"
			}
			nextContacts["person:p1"] = &c
		}

		curState = nextState
		curIn = RecallProjectionInputs{State: curState}
		curDerived = buildRecallSnapshotDerived(curIn, recallSnapshotKey{state: curState})

		// Occasionally simulate async snapshot swap completing.
		if step%35 == 0 {
			inv = buildRecallLiveIndexCtx(context.Background(), curState, curDerived.entityNames, curDerived.excluded, uint64(step+2), 0, uint64(step+2))
		}

		// Run 4 queries immediately after mutation (without rebuilding inv!) and verify exact parity.
		for q := 0; q < 4; q++ {
			req := memsrc.RecallRequest{
				Trigger:             memsrc.RecallTriggerTurnOpen,
				Domain:              memsrc.WireDomainWork,
				IsOwnerPrivateSpace: rng.Intn(2) == 0,
				Query:               rareCJK[rng.Intn(len(rareCJK))] + " " + words[rng.Intn(len(words))],
			}
			if rng.Intn(3) == 0 {
				req.ExitQuarantine = testExitQuarantine(t, fmt.Sprintf("mut-%04d", rng.Intn(nextID)))
			}
			gotItems, gotStats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, curIn, curDerived, req, opts)
			wantItems, wantStats := oracleQueryLiveRecallCandidates(curIn, curDerived, req, opts)
			assertLiveRecallParity(t, fmt.Sprintf("step=%d op=%d q=%d", step, op, q), gotItems, gotStats, wantItems, wantStats)
		}
	}
}

func TestRecallLiveIndex_MemoryAndSwapPeak60k(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 60k memory test in short mode")
	}
	entries, qShort, qLong, qMixed := buildCJK60kEntries()
	st := &store.State{Entries: entries}
	in := RecallProjectionInputs{State: st}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})

	runtime.GC()
	runtime.GC()
	var mBase runtime.MemStats
	runtime.ReadMemStats(&mBase)

	t0 := time.Now()
	inv1 := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)
	buildDur := time.Since(t0)

	runtime.GC()
	runtime.GC()
	var mAfter1 runtime.MemStats
	runtime.ReadMemStats(&mAfter1)
	residentDelta := int64(mAfter1.HeapAlloc) - int64(mBase.HeapAlloc)

	// Measure peak during old + new swap coexistence by keeping inv1 alive while building inv2.
	var peakHeap atomic.Uint64
	peakHeap.Store(mAfter1.HeapAlloc)
	stopSample := make(chan struct{})
	var sampleWG sync.WaitGroup
	sampleWG.Add(1)
	go func() {
		defer sampleWG.Done()
		var ms runtime.MemStats
		for {
			select {
			case <-stopSample:
				return
			default:
				runtime.ReadMemStats(&ms)
				for {
					cur := peakHeap.Load()
					if ms.HeapAlloc <= cur || peakHeap.CompareAndSwap(cur, ms.HeapAlloc) {
						break
					}
				}
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()
	inv2 := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 2, 0, 2)
	close(stopSample)
	sampleWG.Wait()

	var mDuringSwap runtime.MemStats
	runtime.ReadMemStats(&mDuringSwap)
	swapDelta := int64(max(peakHeap.Load(), mDuringSwap.HeapAlloc)) - int64(mBase.HeapAlloc)

	// Keep inv1 and inv2 live past measurement and verify parity on all 3 query shapes.
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	for name, q := range map[string]string{"short": qShort, "long": qLong, "mixed": qMixed} {
		req := memsrc.RecallRequest{
			Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
			IsOwnerPrivateSpace: true, TaskType: "solution_design", Query: q,
		}
		g1, s1 := queryLiveRecallCandidatesWithIndex(context.Background(), inv1, in, derived, req, opts)
		g2, s2 := queryLiveRecallCandidatesWithIndex(context.Background(), inv2, in, derived, req, opts)
		assertLiveRecallParity(t, "swap-"+name, g1, s1, g2, s2)
		if len(g1) == 0 {
			t.Fatalf("expected non-empty matches for %s", name)
		}
	}

	const maxResidentBytes = 30 * 1024 * 1024
	const maxSwapPeakBytes = 60 * 1024 * 1024
	t.Logf("60k inverted index: build=%v resident_delta=%.2f MiB swap_peak_delta=%.2f MiB (cjk_keys=%d cjk_multi=%d cjk_post=%.2fMiB tri_keys=%d tri_post=%.2fMiB words=%d)",
		buildDur,
		float64(residentDelta)/(1024*1024),
		float64(swapDelta)/(1024*1024),
		len(inv1.cjkBigrams.entries), len(inv1.cjkBigrams.multi), float64(len(inv1.cjkBigrams.postings))/(1024*1024),
		len(inv1.asciiTrigrams.entries), float64(len(inv1.asciiTrigrams.postings))/(1024*1024),
		len(inv1.asciiWords.slots),
	)
	if residentDelta > maxResidentBytes {
		t.Fatalf("resident heap delta %.2f MiB exceeds 30 MiB budget", float64(residentDelta)/(1024*1024))
	}
	if swapDelta > maxSwapPeakBytes {
		t.Fatalf("swap build peak delta %.2f MiB exceeds 60 MiB budget", float64(swapDelta)/(1024*1024))
	}
}

// TestRecallLiveIndex_NonWallClockSublinearRegression verifies that querying a
// rare CJK phrase on a 12,000-entry corpus performs sub-linear work (measured
// deterministically via allocations rather than wall-clock timings).
func TestRecallLiveIndex_NonWallClockSublinearRegression(t *testing.T) {
	const n = 12000
	entries := make(map[string]*entry.Entry, n)
	target := synthCJKWord(0x7a00, 6)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("reg-%05d", i)
		text := synthCJKWord(rune(0x4e00+(i%60)*9), 8) + " routine status log " + fmt.Sprintf("%d", i)
		if i < 5 {
			text = target + " dedicated deployment note " + fmt.Sprintf("%d", i)
		}
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work", Text: text,
			ActiveDays: []string{"2026-12-10"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	st := &store.State{Entries: entries}
	in := RecallProjectionInputs{State: st}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
	inv := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	req := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		IsOwnerPrivateSpace: true, Query: target,
	}

	got, stats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, derived, req, opts)
	if len(got) != 5 || stats == nil || stats.TotalDocs != n {
		t.Fatalf("got=%d stats=%+v", len(got), stats)
	}
	allocs := testing.AllocsPerRun(50, func() {
		items, _ := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, derived, req, opts)
		if len(items) != 5 {
			t.Fatalf("unexpected items=%d", len(items))
		}
	})
	if allocs > 500 {
		t.Fatalf("expected bounded sub-linear allocations on 12k corpus, got %.1f allocs/op", allocs)
	}
}

func BenchmarkRecallLiveIndex_60k_Build(b *testing.B) {
	entries, _, _, _ := buildCJK60kEntries()
	st := &store.State{Entries: entries}
	in := RecallProjectionInputs{State: st}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		inv := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, uint64(i+1), 0, uint64(i+1))
		if inv == nil || inv.totalDocs == 0 {
			b.Fatal("empty index")
		}
	}
}

func runInv60kBench(b *testing.B, query string) {
	b.Helper()
	entries, _, _, _ := buildCJK60kEntries()
	st := &store.State{Entries: entries}
	in := RecallProjectionInputs{State: st}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
	inv := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	req := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		IsOwnerPrivateSpace: true, TaskType: "solution_design", Query: query,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		items, stats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, in, derived, req, opts)
		if len(items) == 0 || stats == nil || stats.TotalDocs == 0 {
			b.Fatalf("empty result items=%d stats=%+v", len(items), stats)
		}
	}
}

func BenchmarkRecallLiveIndex_60k_CJKShort(b *testing.B) {
	_, qShort, _, _ := buildCJK60kEntries()
	runInv60kBench(b, qShort)
}

func BenchmarkRecallLiveIndex_60k_CJKLong(b *testing.B) {
	_, _, qLong, _ := buildCJK60kEntries()
	runInv60kBench(b, qLong)
}

func BenchmarkRecallLiveIndex_60k_MixedCJKASCII(b *testing.B) {
	_, _, _, qMixed := buildCJK60kEntries()
	runInv60kBench(b, qMixed)
}

// BenchmarkRecallLiveIndex_60k_FirstQueryAfterPublish measures the very first
// query immediately after a CoW Publish adds/updates entries while the
// background inverted-index rebuild has not yet swapped in.
func BenchmarkRecallLiveIndex_60k_FirstQueryAfterPublish(b *testing.B) {
	entries, _, qLong, _ := buildCJK60kEntries()
	baseSt := &store.State{Entries: entries}
	baseIn := RecallProjectionInputs{State: baseSt}
	baseDerived := buildRecallSnapshotDerived(baseIn, recallSnapshotKey{state: baseSt})
	inv := buildRecallLiveIndexCtx(context.Background(), baseSt, baseDerived.entityNames, baseDerived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	req := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		IsOwnerPrivateSpace: true, TaskType: "solution_design", Query: qLong,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		// Create a fresh CoW snapshot sharing unchanged pointers with 20 added/modified entries.
		nextEntries := maps.Clone(entries)
		for k := 0; k < 20; k++ {
			id := fmt.Sprintf("pub-new-%d-%d", i, k)
			nextEntries[id] = &entry.Entry{
				ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
				Text:       "newly published entry " + id,
				ActiveDays: []string{"2026-12-26"}, Sessions: 1, Count: 1,
				Last: "2026-12-26", Updated: "2026-12-26T10:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-26"}},
			}
		}
		nextSt := &store.State{Entries: nextEntries}
		nextIn := RecallProjectionInputs{State: nextSt}
		nextDerived := buildRecallSnapshotDerived(nextIn, recallSnapshotKey{state: nextSt})
		inv.diffMu.Lock()
		inv.diffCache = nil
		inv.diffMu.Unlock()
		b.StartTimer()

		items, stats := queryLiveRecallCandidatesWithIndex(context.Background(), inv, nextIn, nextDerived, req, opts)
		if len(items) == 0 || stats == nil || stats.TotalDocs == 0 {
			b.Fatalf("unexpected empty result")
		}
	}
}

// BenchmarkRecallLiveIndex_60k_FirstQueryAfterWithdraw measures the very first
// query immediately after a LiveDelta withdrawal on a 60k corpus, including
// ApplyLiveDeltaOverlay + diff + inverted-index query.
func BenchmarkRecallLiveIndex_60k_FirstQueryAfterWithdraw(b *testing.B) {
	entries, _, qLong, _ := buildCJK60kEntries()
	baseSt := &store.State{Entries: entries}
	baseIn := RecallProjectionInputs{State: baseSt}
	baseDerived := buildRecallSnapshotDerived(baseIn, recallSnapshotKey{state: baseSt})
	inv := buildRecallLiveIndexCtx(context.Background(), baseSt, baseDerived.entityNames, baseDerived.excluded, 1, 0, 1)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	req := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		IsOwnerPrivateSpace: true, TaskType: "solution_design", Query: qLong,
	}
	deltaSnap := &store.LiveDeltaSnapshot{
		Gen: 1,
		Events: []store.LiveDeltaEvent{{
			EventID:   "ev-withdraw-1",
			Kind:      store.LiveDeltaMarkWrong,
			TargetIDs: []string{"cjk-00000"},
		}},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		inv.diffMu.Lock()
		inv.diffCache = nil
		inv.diffMu.Unlock()
		b.StartTimer()

		overlaySt, _, _ := store.ApplyLiveDeltaOverlay(baseSt, deltaSnap)
		nextIn := RecallProjectionInputs{State: overlaySt}
		nextDerived := buildRecallSnapshotDerived(nextIn, recallSnapshotKey{state: overlaySt})
		items, _ := queryLiveRecallCandidatesWithIndex(context.Background(), inv, nextIn, nextDerived, req, opts)
		for _, it := range items {
			if it.ID == "cjk-00000" {
				b.Fatalf("withdrawn entry leaked in first query")
			}
		}
		if len(items) == 0 {
			b.Fatalf("expected remaining matching items")
		}
	}
}

// Suppress unused math import guard if needed.
var _ = math.Ceil

func buildHighVocabZipf60kEntries() map[string]*entry.Entry {
	const totalEntries = 60000
	rng := rand.New(rand.NewSource(20261228))
	// 2,500 distinct CJK runes with Zipfian-like power-law sampling to produce
	// tens of thousands of distinct CJK bigrams + realistic English vocabulary.
	const cjkAlpha = 2500
	enWords := make([]string, 8000)
	for i := range enWords {
		enWords[i] = fmt.Sprintf("term%x%s", i, []string{"sync", "node", "gate", "plan", "mesh", "task", "rule", "flow"}[i%8])
	}
	commonEn := []string{"routine", "config", "service", "deploy", "verify", "status", "update", "review", "api", "db", "v2", "go"}
	entries := make(map[string]*entry.Entry, totalEntries)
	domains := []string{"work", "work", "work", "life"}
	facets := []entry.Facet{entry.World, entry.Judgement, entry.Interaction, entry.People, entry.Persona}
	statuses := []entry.Status{entry.Stable, entry.Candidate, entry.Dormant}

	pickCJK := func() rune {
		// Power-law skew: hot head + long tail across 2,500 runes.
		u := rng.Float64()
		idx := int(math.Pow(u, 2.2) * cjkAlpha)
		if idx >= cjkAlpha {
			idx = cjkAlpha - 1
		}
		return rune(0x4e00 + idx)
	}
	var sb strings.Builder
	for i := 0; i < totalEntries; i++ {
		sb.Reset()
		// ~30 CJK runes (~26-29 bigrams) + ~6 English words per entry.
		for w := 0; w < 6; w++ {
			if w > 0 {
				sb.WriteByte(' ')
			}
			for k := 0; k < 5; k++ {
				sb.WriteRune(pickCJK())
			}
		}
		sb.WriteByte(' ')
		sb.WriteString(commonEn[i%len(commonEn)])
		sb.WriteByte(' ')
		sb.WriteString(commonEn[(i*3+1)%len(commonEn)])
		for w := 0; w < 4; w++ {
			u := rng.Float64()
			wi := int(math.Pow(u, 2.0) * float64(len(enWords)))
			if wi >= len(enWords) {
				wi = len(enWords) - 1
			}
			sb.WriteByte(' ')
			sb.WriteString(enWords[wi])
		}
		id := fmt.Sprintf("hv-%05d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: facets[i%len(facets)], Status: statuses[i%len(statuses)],
			Domain: domains[i%len(domains)], Text: sb.String(),
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	return entries
}

func TestRecallLiveIndex_MemoryAndSwapPeak60k_HighVocab(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 60k high-vocab memory test in short mode")
	}
	entries := buildHighVocabZipf60kEntries()
	st := &store.State{Entries: entries}
	in := RecallProjectionInputs{State: st}
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})

	runtime.GC()
	runtime.GC()
	var mBase runtime.MemStats
	runtime.ReadMemStats(&mBase)

	t0 := time.Now()
	inv1 := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)
	buildDur := time.Since(t0)

	runtime.GC()
	runtime.GC()
	var mAfter1 runtime.MemStats
	runtime.ReadMemStats(&mAfter1)
	residentDelta := int64(mAfter1.HeapAlloc) - int64(mBase.HeapAlloc)

	var peakHeap atomic.Uint64
	peakHeap.Store(mAfter1.HeapAlloc)
	stopSample := make(chan struct{})
	var sampleWG sync.WaitGroup
	sampleWG.Add(1)
	go func() {
		defer sampleWG.Done()
		var ms runtime.MemStats
		for {
			select {
			case <-stopSample:
				return
			default:
				runtime.ReadMemStats(&ms)
				for {
					cur := peakHeap.Load()
					if ms.HeapAlloc <= cur || peakHeap.CompareAndSwap(cur, ms.HeapAlloc) {
						break
					}
				}
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()
	inv2 := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 2, 0, 2)
	close(stopSample)
	sampleWG.Wait()

	var mDuringSwap runtime.MemStats
	runtime.ReadMemStats(&mDuringSwap)
	swapDelta := int64(max(peakHeap.Load(), mDuringSwap.HeapAlloc)) - int64(mBase.HeapAlloc)

	if inv1 == nil || inv2 == nil || inv1.totalDocs != inv2.totalDocs {
		t.Fatalf("unexpected build mismatch")
	}

	const maxResidentBytes = 30 * 1024 * 1024
	const maxSwapPeakBytes = 60 * 1024 * 1024
	t.Logf("60k high-vocab Zipf inverted index: build=%v resident_delta=%.2f MiB swap_peak_delta=%.2f MiB (cjk_keys=%d cjk_multi=%d cjk_post=%.2fMiB cjk_bs=%.2fMiB tri_keys=%d tri_post=%.2fMiB tri_bs=%.2fMiB short_keys=%d words=%d word_bs=%.2fMiB)",
		buildDur,
		float64(residentDelta)/(1024*1024),
		float64(swapDelta)/(1024*1024),
		len(inv1.cjkBigrams.entries), len(inv1.cjkBigrams.multi), float64(len(inv1.cjkBigrams.postings))/(1024*1024), float64(len(inv1.cjkBigrams.bitsets)*8)/(1024*1024),
		len(inv1.asciiTrigrams.entries), float64(len(inv1.asciiTrigrams.postings))/(1024*1024), float64(len(inv1.asciiTrigrams.bitsets)*8)/(1024*1024),
		len(inv1.asciiShort.entries), len(inv1.asciiWords.slots), float64(len(inv1.asciiWords.bitsets)*8)/(1024*1024),
	)
	if residentDelta > maxResidentBytes {
		t.Fatalf("resident heap delta %.2f MiB exceeds 30 MiB budget", float64(residentDelta)/(1024*1024))
	}
	if swapDelta > maxSwapPeakBytes {
		t.Fatalf("swap build peak delta %.2f MiB exceeds 60 MiB budget", float64(swapDelta)/(1024*1024))
	}
}

func TestRecallLiveIndex_ConcurrentQueriesDuringRebuild(t *testing.T) {
	entries, _, qLong, qMixed := buildCJK60kEntries()
	subset := make(map[string]*entry.Entry, 4000)
	for i := 0; i < 4000; i++ {
		id := fmt.Sprintf("cjk-%05d", i)
		subset[id] = entries[id]
	}
	baseSt := &store.State{Entries: subset}
	baseIn := RecallProjectionInputs{State: baseSt}
	baseDerived := buildRecallSnapshotDerived(baseIn, recallSnapshotKey{state: baseSt})
	inv1 := buildRecallLiveIndexCtx(context.Background(), baseSt, baseDerived.entityNames, baseDerived.excluded, 1, 0, 1)

	nextEntries := maps.Clone(subset)
	cp := nextEntries["cjk-00000"].Clone()
	cp.Deleted = true
	nextEntries["cjk-00000"] = cp
	nextSt := &store.State{Entries: nextEntries}
	nextIn := RecallProjectionInputs{State: nextSt}
	nextDerived := buildRecallSnapshotDerived(nextIn, recallSnapshotKey{state: nextSt})

	var curIdx atomic.Pointer[recallLiveInvertedIndex]
	curIdx.Store(inv1)

	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"

	var wg sync.WaitGroup
	stop := make(chan struct{})
	errCh := make(chan error, 8)
	for g := 0; g < 4; g++ {
		wg.Add(1)
		q := qLong
		if g%2 == 1 {
			q = qMixed
		}
		go func(query string) {
			defer wg.Done()
			req := memsrc.RecallRequest{
				Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
				IsOwnerPrivateSpace: true, TaskType: "solution_design", Query: query,
			}
			for {
				select {
				case <-stop:
					return
				default:
					items, _ := queryLiveRecallCandidatesWithIndex(context.Background(), curIdx.Load(), nextIn, nextDerived, req, opts)
					for _, it := range items {
						if it.ID == "cjk-00000" {
							errCh <- fmt.Errorf("deleted entry cjk-00000 leaked during concurrent rebuild")
							return
						}
					}
					if len(items) == 0 {
						errCh <- fmt.Errorf("expected remaining target matches during concurrent rebuild")
						return
					}
				}
			}
		}(q)
	}

	for r := 0; r < 3; r++ {
		invNext := buildRecallLiveIndexCtx(context.Background(), nextSt, nextDerived.entityNames, nextDerived.excluded, uint64(r+2), 0, uint64(r+2))
		if invNext == nil {
			t.Fatalf("rebuild %d returned nil", r)
		}
		curIdx.Store(invNext)
	}
	close(stop)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
