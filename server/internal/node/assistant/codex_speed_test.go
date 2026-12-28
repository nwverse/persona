package assistant

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexSpeedModelAndProjection(t *testing.T) {
	if got := CodexSpeedModel("proc-m", "speed-m", "row-m"); got != "proc-m" {
		t.Fatalf("CodexSpeedModel = %q, want proc-m", got)
	}
	if got := CodexSpeedModel("", "speed-m", "row-m"); got != "speed-m" {
		t.Fatalf("CodexSpeedModel = %q, want speed-m", got)
	}
	if got := CodexSpeedModel("", "", "row-m"); got != "row-m" {
		t.Fatalf("CodexSpeedModel = %q, want row-m", got)
	}

	row := proto.Session{Effort: "high"}
	ProjectCodexSpeedRow(&row, "priority", []proto.ServiceTier{{ID: "priority", Name: "Fast"}}, []string{"low", "high"}, true)
	if row.ServiceTier != "priority" || len(row.ServiceTiers) != 2 {
		t.Fatalf("projected tiers = %q / %+v", row.ServiceTier, row.ServiceTiers)
	}
	if !reflect.DeepEqual(row.Efforts, []string{"low", "high"}) || row.Effort != "high" {
		t.Fatalf("projected efforts = %v / %q", row.Efforts, row.Effort)
	}

	// Known model with empty effort slice clears Effort.
	row = proto.Session{Effort: "high"}
	ProjectCodexSpeedRow(&row, "default", nil, []string{}, true)
	if row.Effort != "" || len(row.Efforts) != 0 || len(row.ServiceTiers) != 0 {
		t.Fatalf("empty efforts did not clear Effort: %+v", row)
	}
}

func TestCodexPermissionControlEligibility(t *testing.T) {
	if !CodexPermissionControlEligible(true, "s1", false, false, false, false, false, false, proto.ModeDefault, false, false) {
		t.Fatal("ordinary non-main session must be eligible")
	}
	if !CodexPermissionControlEligible(true, "s1", false, false, false, false, false, false, proto.ModeDefault, true, true) {
		t.Fatal("main session without write boundary must be eligible")
	}
	blocked := []struct {
		name string
		ok   bool
	}{
		{"control off", CodexPermissionControlEligible(false, "s1", false, false, false, false, false, false, proto.ModeDefault, false, true)},
		{"empty session", CodexPermissionControlEligible(true, "", false, false, false, false, false, false, proto.ModeDefault, false, true)},
		{"proc guest", CodexPermissionControlEligible(true, "s1", true, false, false, false, false, false, proto.ModeDefault, false, true)},
		{"proc inbox", CodexPermissionControlEligible(true, "s1", false, true, false, false, false, false, proto.ModeDefault, false, true)},
		{"dispatch readonly", CodexPermissionControlEligible(true, "s1", false, false, true, false, false, false, proto.ModeDefault, false, true)},
		{"subagent", CodexPermissionControlEligible(true, "s1", false, false, false, true, false, false, proto.ModeDefault, false, true)},
		{"state guest", CodexPermissionControlEligible(true, "s1", false, false, false, false, true, false, proto.ModeDefault, false, true)},
		{"state inbox", CodexPermissionControlEligible(true, "s1", false, false, false, false, false, true, proto.ModeDefault, false, true)},
		{"plan readonly", CodexPermissionControlEligible(true, "s1", false, false, false, false, false, false, proto.ModePlan, false, true)},
		{"main with write boundary", CodexPermissionControlEligible(true, "s1", false, false, false, false, false, false, proto.ModeDefault, true, false)},
	}
	for _, tc := range blocked {
		if tc.ok {
			t.Errorf("%s: expected ineligible", tc.name)
		}
	}
}

func TestResolveCodexSpeedUpdateAndCommitGuard(t *testing.T) {
	tiers := []proto.ServiceTier{{ID: "priority", Name: "Fast"}}
	native, err := ResolveCodexSpeedUpdate("th-1", tiers, "priority")
	if err != nil || native != "priority" {
		t.Fatalf("ResolveCodexSpeedUpdate(priority) = (%q, %v)", native, err)
	}
	native, err = ResolveCodexSpeedUpdate("th-1", tiers, "default")
	if err != nil || native != "default" {
		t.Fatalf("ResolveCodexSpeedUpdate(default) = (%q, %v)", native, err)
	}
	if _, err := ResolveCodexSpeedUpdate("", tiers, "priority"); err == nil {
		t.Fatal("empty threadID must fail")
	}
	if _, err := ResolveCodexSpeedUpdate("th-1", nil, "priority"); err == nil {
		t.Fatal("unadvertised priority tier must fail")
	}
	params := CodexSpeedUpdateParams("th-1", "priority")
	if len(params) != 2 || params["threadId"] != "th-1" || params["serviceTier"] != "priority" {
		t.Fatalf("CodexSpeedUpdateParams = %v", params)
	}
	if !ShouldCommitCodexServiceTier(3, 3) || ShouldCommitCodexServiceTier(4, 3) {
		t.Fatal("ShouldCommitCodexServiceTier revision guard broken")
	}
}
