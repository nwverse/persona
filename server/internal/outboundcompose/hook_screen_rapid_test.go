package outboundcompose

// Rapid independent-oracle property tests for ScreenHookCandidate
// (Refs #40625).
//
// The generator draws one candidate shape per iteration from a closed
// category set and builds the envelope, draft and candidate independently of
// the production screen. Oracles are computed from the documented contract
// (empty/whitespace, unexpected fence, disallowed invisible/control rune,
// dropped/unknown slot, injected URL, mutated ASCII symbol, valid plain text,
// valid mention slot and valid authorized URL). Every failure must freeze the
// exact prepared baseline with Adopted()==false, a closed non-empty
// RejectCode() and a defensive GuardCodes() copy. Branch hit counters are
// fail-hard: deterministic witnesses run outside rapid.Check, and inside
// rapid.Check only drawn categories and actual production branches increment
// genHits.

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/visiblewrite"
	"pgregory.net/rapid"
)

func rapidRequireBranchHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	// Under -short rapid runs fewer examples; deterministic witnesses still
	// cover the key branches and the default run stays fail-hard.
	if testing.Short() {
		return
	}
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("generator branches never executed: %v (all hits: %v)", missing, hits)
	}
}

func rapidRequireWitnessHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("deterministic witness branches never executed: %v (all hits: %v)", missing, hits)
	}
}

const (
	rapidScreenDraftPlain = "SyncWorker \u4fee\u597d\u4e86\u91cd\u8bd5\u8fb9\u754c\uff0c\u8bf7\u786e\u8ba4\u3002"
	rapidScreenCandPlain  = "SyncWorker \u5df2\u4fee\u590d\u91cd\u8bd5\u8fb9\u754c\uff0c\u8bf7\u786e\u8ba4\u3002"
	rapidScreenSuffix     = "\u65b9\u6848\u521d\u7a3f\u5df2\u7ecf\u6574\u7406\u597d\uff0c\u53d1\u7fa4\u91cc\u5927\u5bb6\u770b\u4e0b\u3002"
	rapidScreenDraftSlot  = "\u65b9\u6848\u5199\u597d\u4e86\uff0c\u5927\u5bb6\u770b\u4e0b\u65b9\u6848\u3002"
)

func rapidScreenBaseline(env visiblewrite.Envelope) string {
	return visiblewrite.PrepareEnvelope(env).BaselineBody()
}

func rapidScreenEnvelope(draft string, mentions []visiblewrite.MentionRef) visiblewrite.Envelope {
	policy, _ := visiblewrite.LookupBuiltin("message_send")
	opts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID("act-rapid-hook-screen"),
		visiblewrite.WithRevision(1),
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(visiblewrite.ChannelIM, "oc_rapid_screen")),
	}
	if len(mentions) > 0 {
		opts = append(opts, visiblewrite.WithMentions(mentions))
	}
	return visiblewrite.NewEnvelope(policy, draft, opts...)
}

type rapidScreenCase struct {
	env       visiblewrite.Envelope
	pack      ContextPack
	candidate HookCandidate
	category  string
	wantAdopt bool
	wantCode  string
	wantSub   string
}

func rapidScreenBuildCase(
	category, pad, name, urlTail, fence, invisible string,
	emptyWidth int,
) rapidScreenCase {
	placeholder := visiblewrite.FormatSlotPlaceholder("r1")
	unknown := visiblewrite.FormatSlotPlaceholder("r9")
	switch category {
	case "empty":
		candidate := strings.Repeat(" ", emptyWidth)
		if emptyWidth%2 == 1 {
			candidate = "\t" + candidate
		}
		return rapidScreenCase{
			env:       rapidScreenEnvelope(rapidScreenDraftPlain, nil),
			candidate: NewHookCandidate(candidate, "model-a", "provider-a"),
			category:  category,
			wantCode:  "empty_candidate",
		}
	case "fenced":
		candidate := fence + "go\nx := 1\n" + fence + "\n" + rapidScreenCandPlain
		return rapidScreenCase{
			env:       rapidScreenEnvelope(rapidScreenDraftPlain, nil),
			candidate: NewHookCandidate(candidate, "model-a", "provider-a"),
			category:  category,
			wantCode:  "raw_native_tag",
		}
	case "invisible":
		candidate := "SyncWorker" + invisible + " \u5df2\u4fee\u590d\u91cd\u8bd5\u8fb9\u754c\uff0c\u8bf7\u786e\u8ba4\u3002"
		return rapidScreenCase{
			env:       rapidScreenEnvelope(rapidScreenDraftPlain, nil),
			candidate: NewHookCandidate(candidate, "model-a", "provider-a"),
			category:  category,
			wantCode:  "invisible_control_chars",
		}
	case "valid_plain":
		return rapidScreenCase{
			env:       rapidScreenEnvelope(rapidScreenDraftPlain, nil),
			candidate: NewHookCandidate(pad+rapidScreenCandPlain+pad, "model-a", "provider-a"),
			category:  category,
			wantAdopt: true,
			wantSub:   "SyncWorker",
		}
	case "valid_slot":
		mention := visiblewrite.NewMentionRef("ou_"+strings.ToLower(name), name, "")
		draft := "@" + name + " " + rapidScreenDraftSlot
		candidate := placeholder + " " + rapidScreenSuffix
		return rapidScreenCase{
			env:       rapidScreenEnvelope(draft, []visiblewrite.MentionRef{mention}),
			candidate: NewHookCandidate(pad+candidate+pad, "model-a", "provider-a"),
			category:  category,
			wantAdopt: true,
			wantSub:   "@" + name,
		}
	case "valid_url":
		url := "https://docs.example.com/" + urlTail
		draft := "Please check " + url + " and confirm."
		return rapidScreenCase{
			env:       rapidScreenEnvelope(draft, nil),
			candidate: NewHookCandidate(pad+draft+pad, "model-a", "provider-a"),
			category:  category,
			wantAdopt: true,
			wantSub:   url,
		}
	case "dropped_slot":
		mention := visiblewrite.NewMentionRef("ou_"+strings.ToLower(name), name, "")
		draft := "@" + name + " " + rapidScreenDraftSlot
		return rapidScreenCase{
			env:       rapidScreenEnvelope(draft, []visiblewrite.MentionRef{mention}),
			candidate: NewHookCandidate(rapidScreenSuffix, "model-a", "provider-a"),
			category:  category,
			wantCode:  "unresolved_reference",
		}
	case "unknown_slot":
		mention := visiblewrite.NewMentionRef("ou_"+strings.ToLower(name), name, "")
		draft := "@" + name + " " + rapidScreenDraftSlot
		candidate := unknown + " " + rapidScreenSuffix
		return rapidScreenCase{
			env:       rapidScreenEnvelope(draft, []visiblewrite.MentionRef{mention}),
			candidate: NewHookCandidate(candidate, "model-a", "provider-a"),
			category:  category,
			wantCode:  "unauthorized_slot",
		}
	case "injected_url":
		candidate := rapidScreenCandPlain + " https://evil.example.com/x"
		return rapidScreenCase{
			env:       rapidScreenEnvelope(rapidScreenDraftPlain, nil),
			candidate: NewHookCandidate(candidate, "model-a", "provider-a"),
			category:  category,
		}
	case "mutated_symbol":
		candidate := "OtherWorker \u5df2\u4fee\u590d\u91cd\u8bd5\u8fb9\u754c\uff0c\u8bf7\u786e\u8ba4\u3002"
		return rapidScreenCase{
			env:       rapidScreenEnvelope(rapidScreenDraftPlain, nil),
			candidate: NewHookCandidate(candidate, "model-a", "provider-a"),
			category:  category,
			wantCode:  "ascii_symbol_mutated",
		}
	default:
		panic("unknown category " + category)
	}
}

func rapidScreenClosedRejectCodes() map[string]bool {
	closed := map[string]bool{
		"empty_candidate":           true,
		"unexpected_code_fence":     true,
		"visiblewrite_guard_failed": true,
		"slot_render_failed":        true,
		"slot_retention_failed":     true,
		"length_budget_exceeded":    true,
	}
	for _, code := range visiblewrite.AllDiagnosticCodes() {
		if s := code.String(); s != "" {
			closed[s] = true
		}
	}
	return closed
}

func rapidScreenCheck(
	t *testing.T,
	hits map[string]int,
	tc rapidScreenCase,
	closed map[string]bool,
) {
	t.Helper()
	env := tc.env
	baseline := rapidScreenBaseline(env)
	screen := ScreenHookCandidate(env, tc.pack, tc.candidate)

	if screen.BaselineText() != baseline {
		t.Fatalf("category %s BaselineText = %q, want prepared baseline %q", tc.category, screen.BaselineText(), baseline)
	}
	if screen.Adopted() != tc.wantAdopt {
		t.Fatalf("category %s Adopted = %v, want %v (reject=%q guards=%v text=%q)",
			tc.category, screen.Adopted(), tc.wantAdopt, screen.RejectCode(), screen.GuardCodes(), screen.Text())
	}
	if tc.wantAdopt {
		if screen.RejectCode() != "" {
			t.Fatalf("category %s adopted with reject code %q", tc.category, screen.RejectCode())
		}
		if len(screen.GuardCodes()) != 0 {
			t.Fatalf("category %s adopted with guard codes %v", tc.category, screen.GuardCodes())
		}
		if tc.wantSub != "" && !strings.Contains(screen.Text(), tc.wantSub) {
			t.Fatalf("category %s adopted text %q does not preserve %q", tc.category, screen.Text(), tc.wantSub)
		}
		if hits != nil {
			hits["adopted"]++
		}
	} else {
		if screen.Text() != baseline {
			t.Fatalf("category %s rejected Text = %q, want exact baseline %q", tc.category, screen.Text(), baseline)
		}
		code := screen.RejectCode()
		if code == "" || !closed[code] {
			t.Fatalf("category %s rejected with non-closed reject code %q", tc.category, code)
		}
		if tc.wantCode != "" && code != tc.wantCode {
			t.Fatalf("category %s reject code = %q, want oracle %q (guards=%v)", tc.category, code, tc.wantCode, screen.GuardCodes())
		}
		guards := screen.GuardCodes()
		for _, guard := range guards {
			if guard == "" || !closed[guard] {
				t.Fatalf("category %s guard code %q is outside the closed diagnostic vocabulary", tc.category, guard)
			}
		}
		if len(guards) > 0 {
			guards[0] = "tampered"
			if again := screen.GuardCodes(); again[0] == "tampered" {
				t.Fatalf("category %s GuardCodes() returned an aliased slice", tc.category)
			}
		} else {
			guards = append(guards, "tampered")
			if again := screen.GuardCodes(); len(again) != 0 {
				t.Fatalf("category %s GuardCodes() empty defensive copy was aliased: %v", tc.category, again)
			}
		}
		if hits != nil {
			hits["rejected"]++
			switch code {
			case "empty_candidate":
				hits["reject_empty_candidate"]++
			case "raw_native_tag":
				hits["reject_raw_native_tag"]++
			case "invisible_control_chars":
				hits["reject_invisible_control_chars"]++
			case "unresolved_reference":
				hits["reject_unresolved_reference"]++
			case "unauthorized_slot":
				hits["reject_unauthorized_slot"]++
			case "ascii_symbol_mutated":
				hits["reject_ascii_symbol_mutated"]++
			case "unauthorized_free_text_url":
				hits["reject_unauthorized_url"]++
			default:
				hits["reject_other"]++
			}
		}
	}

	// Determinism: the same inputs must produce the same immutable verdict.
	again := ScreenHookCandidate(env, tc.pack, tc.candidate)
	if again.Adopted() != screen.Adopted() || again.RejectCode() != screen.RejectCode() ||
		again.Text() != screen.Text() || again.BaselineText() != screen.BaselineText() ||
		!slices.Equal(again.GuardCodes(), screen.GuardCodes()) {
		t.Fatalf("category %s ScreenHookCandidate is not deterministic", tc.category)
	}
}

func TestRapidHookScreenCandidateInvariants(t *testing.T) {
	categories := []string{
		"empty", "fenced", "invisible", "valid_plain", "valid_slot",
		"valid_url", "dropped_slot", "unknown_slot", "injected_url", "mutated_symbol",
	}
	pads := []string{"", " ", "\t", " \n"}
	names := []string{"Alice", "Bob", "Carol"}
	urlTails := []string{"spec/9", "design/2", "notes/7"}
	fences := []string{"```", "~~~"}
	invisibles := []string{"\u200b", "\u200e", "\u202e", "\x07", "\x00"}
	closed := rapidScreenClosedRejectCodes()

	witnessHits := map[string]int{}
	for _, category := range categories {
		tc := rapidScreenBuildCase(category, " ", names[0], urlTails[0], fences[0], invisibles[0], 2)
		rapidScreenCheck(t, witnessHits, tc, closed)
		witnessHits["category:"+category]++
	}
	rapidRequireWitnessHits(t, witnessHits, []string{
		"category:empty", "category:fenced", "category:invisible",
		"category:valid_plain", "category:valid_slot", "category:valid_url",
		"category:dropped_slot", "category:unknown_slot", "category:injected_url",
		"category:mutated_symbol", "adopted", "rejected",
		"reject_empty_candidate", "reject_raw_native_tag", "reject_invisible_control_chars",
		"reject_unresolved_reference", "reject_unauthorized_slot", "reject_ascii_symbol_mutated",
	})

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		category := categories[rapid.IntRange(0, len(categories)-1).Draw(rt, "category")]
		pad := pads[rapid.IntRange(0, len(pads)-1).Draw(rt, "pad")]
		name := names[rapid.IntRange(0, len(names)-1).Draw(rt, "name")]
		urlTail := urlTails[rapid.IntRange(0, len(urlTails)-1).Draw(rt, "urlTail")]
		fence := fences[rapid.IntRange(0, len(fences)-1).Draw(rt, "fence")]
		invisible := invisibles[rapid.IntRange(0, len(invisibles)-1).Draw(rt, "invisible")]
		emptyWidth := rapid.IntRange(0, 4).Draw(rt, "emptyWidth")

		genHits["category:"+category]++
		tc := rapidScreenBuildCase(category, pad, name, urlTail, fence, invisible, emptyWidth)
		rapidScreenCheck(t, genHits, tc, closed)
	})
	rapidRequireBranchHits(t, genHits, []string{
		"category:empty", "category:fenced", "category:invisible",
		"category:valid_plain", "category:valid_slot", "category:valid_url",
		"category:dropped_slot", "category:unknown_slot", "category:injected_url",
		"category:mutated_symbol",
		"adopted", "rejected",
		"reject_empty_candidate", "reject_raw_native_tag", "reject_invisible_control_chars",
		"reject_unresolved_reference", "reject_unauthorized_slot", "reject_ascii_symbol_mutated",
	})
}
