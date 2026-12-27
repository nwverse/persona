package people

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestExportPersonPortraitWithPrivacy_O5_Commitments_Pending_UnbackedAdvice(t *testing.T) {
	tiers := map[string]entry.PrivacyTier{
		"p-work-fact":  entry.PrivacyWorkOrGeneral,
		"p-life-eval":  entry.PrivacyOwnerLife,
		"p-health-inf": entry.PrivacyOwnerHealth,
		"p-life-comm":  entry.PrivacyOwnerLife,
		"p-health-c":   entry.PrivacyOwnerHealth,
	}
	lookup := func(id string) (entry.PrivacyTier, entry.SourceKind) {
		if t, ok := tiers[id]; ok {
			return t, entry.SourceNormal
		}
		return entry.PrivacyUnset, entry.SourceMissing
	}

	card := &Card{
		Person: "person:alex",
		Name:   "Alex",
		Parts: map[string][]Line{
			SecFacts: {
				{ID: "p-work-fact", Text: "Tech lead on storage engine", Last: "2026-12-20"},
				// Bug #3: Pending line must NOT pollute FactPrivacyTier, while EvidenceIDs stays identical to ExportPersonPortrait.
				{ID: "p-health-inf", Text: "Pending unconfirmed health rumor", Last: "2026-12-20", Pending: true},
			},
			SecUserEval: {{ID: "p-life-eval", Text: "Private personal remark", Last: "2026-12-20", UserEdited: true}},
			SecInferred: {{ID: "p-health-inf", Text: "Health-related personal note", Last: "2026-12-20", Evidence: 1}},
			SecCommitments: {
				// Bug #3: completed commitment (Done != "") must NOT pollute FactPrivacyTier.
				{ID: "p-health-c", Text: "Old completed health errand", Last: "2026-12-19", Commitment: &entry.Commitment{What: "errand", Done: "2026-12-20"}},
			},
		},
	}

	base := ExportPersonPortrait(card, "en")
	got := ExportPersonPortraitWithPrivacy(card, "en", lookup)

	// O5 + Bug #3: pending fact and completed commitment do NOT taint FactPrivacyTier; PrivatePrivacyTier gets health.
	if got.FactPrivacyTier != entry.PrivacyWorkOrGeneral {
		t.Fatalf("O5 FactPrivacyTier = %q, want %q", got.FactPrivacyTier, entry.PrivacyWorkOrGeneral)
	}
	if got.PrivatePrivacyTier != entry.PrivacyOwnerHealth {
		t.Fatalf("O5 PrivatePrivacyTier = %q, want %q", got.PrivatePrivacyTier, entry.PrivacyOwnerHealth)
	}

	// Clearing json:"-" tier fields leaves struct identical (including EvidenceIDs!) to ExportPersonPortrait.
	gotCopy := got
	gotCopy.FactPrivacyTier, gotCopy.PrivatePrivacyTier = "", ""
	if !reflect.DeepEqual(gotCopy, base) {
		t.Fatalf("ExportPersonPortraitWithPrivacy altered export fields:\n got=%+v\nwant=%+v", gotCopy, base)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(raw), "privacy_tier") || strings.Contains(string(raw), "PrivacyTier") {
		t.Fatalf("PersonPortraitExport JSON must omit privacy tiers: %s", string(raw))
	}

	// Missing test #3: active SecCommitments (Done == "") DOES elevate FactPrivacyTier.
	activeCommCard := &Card{
		Person: "person:comm",
		Name:   "Sam",
		Parts: map[string][]Line{
			SecFacts:       {{ID: "p-work-fact", Text: "Ops engineer", Last: "2026-12-20"}},
			SecCommitments: {{ID: "p-life-comm", Text: "Dinner invite", Last: "2026-12-20", Commitment: &entry.Commitment{What: "dinner"}}},
		},
	}
	if gotComm := ExportPersonPortraitWithPrivacy(activeCommCard, "en", lookup); gotComm.FactPrivacyTier != entry.PrivacyOwnerLife {
		t.Fatalf("active life commitment FactPrivacyTier = %q, want %q", gotComm.FactPrivacyTier, entry.PrivacyOwnerLife)
	}

	// Bug #2: non-empty Advice with empty AdviceID fails closed to owner_life.
	unbackedAdviceCard := &Card{
		Person: "person:adv",
		Name:   "Pat",
		Advice: "Prefer async updates before noon",
		Parts: map[string][]Line{
			SecFacts: {{ID: "p-work-fact", Text: "Backend engineer", Last: "2026-12-20"}},
		},
	}
	if gotAdv := ExportPersonPortraitWithPrivacy(unbackedAdviceCard, "en", lookup); gotAdv.FactPrivacyTier != entry.PrivacyOwnerLife {
		t.Fatalf("unbacked Advice FactPrivacyTier = %q, want %q", gotAdv.FactPrivacyTier, entry.PrivacyOwnerLife)
	}

	// Private channel never drops below owner_life even when backed by work entries.
	workOnlyCard := &Card{
		Person: "person:jordan",
		Name:   "Jordan",
		Parts: map[string][]Line{
			SecFacts:    {{ID: "p-work-fact", Text: "Backend engineer", Last: "2026-12-20"}},
			SecUserEval: {{ID: "p-work-fact", Text: "Personal impression", Last: "2026-12-20", UserEdited: true}},
		},
	}
	if gotWork := ExportPersonPortraitWithPrivacy(workOnlyCard, "en", lookup); gotWork.FactPrivacyTier != entry.PrivacyWorkOrGeneral || gotWork.PrivatePrivacyTier != entry.PrivacyOwnerLife {
		t.Fatalf("workOnlyCard tiers = (%q, %q), want (work_or_general, owner_life)", gotWork.FactPrivacyTier, gotWork.PrivatePrivacyTier)
	}
}
