package memoryapp

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupervisionRecallSelectsCurrentRulesAndScopedHistory(t *testing.T) {
	now := time.Now()
	scene := NewScene("team", "work", []string{"alpha"}, "")
	source := func(e proto.AssistantEntry) sceneuse.InfoUse {
		return sceneuse.InfoUse{SourceTrack: e.OriginSpace, Known: e.ID != "unknown-source", Categories: e.Category}
	}
	rule := func(info sceneuse.InfoUse, scene sceneuse.Scene) sceneuse.UsageRule {
		return sceneuse.BaseUsage(info, scene, nil)
	}
	base := proto.AssistantEntry{OriginSpace: "team", Status: proto.AssistantEntryStatusActive,
		Scope: proto.AssistantEntryScope{Executor: "assistant"}}
	entry := func(id, words string) proto.AssistantEntry {
		e := base
		e.ID, e.Text = proto.AssistantEntryID(id), words
		return e
	}
	lesson := entry("lesson", "Earlier certificate expiry recovered after reload.")
	current := entry("current-rule", "Confirm before deployment.")
	current.By, current.Trust, current.Type = "user", "user_verbatim", proto.AssistantEntryTypeRule
	choice := entry("current-choice", "On certificate expiry, keep the old gateway.")
	choice.By, choice.Trust, choice.Type = "user", "user_verbatim", proto.AssistantEntryTypeDecision
	choice.Decision = &proto.AssistantEntryDecision{Selected: []string{"Keep old gateway"}}
	expired := current
	expired.ID, expired.ExpiresAt = "expired", now.Add(-time.Hour)
	otherSpace := entry("private", "Certificate expiry in another space")
	otherSpace.OriginSpace = "private"
	otherProject := entry("other-project", "Other certificate expiry")
	otherProject.Scope.Project = []string{"beta"}
	private := entry("personal", "Private certificate expiry")
	private.Scope.Personal = true
	ledger := []proto.AssistantEntry{lesson, current, choice, expired, otherSpace, otherProject, private, entry("unknown-source", "Certificate expiry"), entry("unrelated", "Friday schedule")}

	shared := Entry{record: wire.MemoryEntry{ID: "approved", Domain: "work", OriginSpace: "team", Text: "Certificate expiry: use the published recovery procedure."},
		who: &proto.AssistantEntryWho{Mode: proto.AssistantEntryApplicabilityLimited, Executors: []string{"worker"}},
		where: &proto.AssistantEntryWhere{Mode: proto.AssistantEntryApplicabilityLimited,
			Places: []proto.AssistantEntryPlace{{Kind: proto.AssistantEntryPlaceProject, ID: "alpha"}}}}
	assistantOnly := shared
	assistantOnly.record.ID = "assistant-only"
	assistantOnly.who = &proto.AssistantEntryWho{Mode: proto.AssistantEntryApplicabilityLimited, Executors: []string{"leader"}}
	unconfirmed := shared
	unconfirmed.record.ID, unconfirmed.who = "unconfirmed-release", nil
	sensitive := shared
	sensitive.record.ID, sensitive.record.Categories = "sensitive", []string{"finance"}
	ext := []Entry{shared, assistantOnly, unconfirmed, sensitive}
	for _, tc := range []struct {
		role          string
		decisionsOnly bool
		want          []string
	}{
		{"leader", false, []string{"current-choice", "current-rule", "lesson", ExtensionEntryIDPrefix + "unconfirmed-release", ExtensionEntryIDPrefix + "assistant-only"}},
		{"leader", true, []string{"current-choice", "current-rule"}},
		{"worker", false, []string{ExtensionEntryIDPrefix + "approved"}},
	} {
		scope := NewSupervisionScope("box", "team", "alpha", "task", tc.role)
		assembly := scope.Assembly(scene, "certificate expiry", now, "English", nil)
		entries := scope.SupervisionEntries(ledger, ext, assembly, true, tc.decisionsOnly, source, source, rule)
		if got := EntryIDs(entries); !slices.Equal(got, tc.want) {
			t.Fatalf("%s/%t recalled %v, want %v", tc.role, tc.decisionsOnly, got, tc.want)
		}
	}
}
