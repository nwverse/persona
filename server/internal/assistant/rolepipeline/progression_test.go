package rolepipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func testModelRoles() map[string]assistantwire.ModelTier {
	return map[string]assistantwire.ModelTier{
		"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Description: "Read-only investigation."},
		"dev":         {Launcher: "isoline-claude", DisplayName: "Developer", Description: "Implements the change."},
		"fast":        {Launcher: "codex", DisplayName: "Fast Fixer"},
		"review":      {Launcher: "claude", DisplayName: "Reviewer", Description: "Checks the exact commit."},
		"summarizer":  {Launcher: "claude", DisplayName: "Summarizer", PipelineKind: assistantwire.RolePipelineStageKindCustom},
	}
}

func testCollaborationRoles() []assistantwire.CollaborationRole {
	tiers := testModelRoles()
	out := make([]assistantwire.CollaborationRole, 0, len(tiers))
	for _, id := range Order(tiers) {
		out = append(out, FromTier(id, tiers[id]))
	}
	return out
}

func testPipeline(maxRework int) *assistantwire.RolePipeline {
	now := time.Now()
	var p assistantwire.RolePipeline
	req := assistantwire.RolePipelineStartRequest{
		MaxReworkRounds: &maxRework,
		Stages: []assistantwire.RolePipelineStage{
			{Role: "@codeinsight", Kind: assistantwire.RoleStageInvestigate, Prompt: "find the failing path"},
			{Role: "@dev", Kind: assistantwire.RoleStageImplement, Prompt: "fix it"},
			{Role: "@review", Kind: assistantwire.RoleStageReview, Prompt: "check the commit"},
		},
	}
	normalized, err := Normalize("t1", "Fix the bug", req, maxRework, now, testCollaborationRoles())
	if err != nil {
		panic(err)
	}
	p = *normalized
	return &p
}

func TestDecideRolePipelineProgressionReworkAndReviewContract(t *testing.T) {
	p := testPipeline(2)
	now := time.Now()
	// Investigate: an artifact is required.
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone}, now); err == nil {
		t.Fatal("an investigation without an artifact was accepted")
	}
	if p.Current != 0 || len(p.Attempts) != 1 {
		t.Fatalf("a refused receipt moved the pipeline: current=%d attempts=%d", p.Current, len(p.Attempts))
	}
	dec, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone,
		ArtifactRef: "artifacts/findings.md", Summary: "the retry loop never resets"}, now)
	if err != nil || !dec.Accepted || p.Current != 1 || dec.NextStage != 1 {
		t.Fatalf("investigate receipt: %+v %v current=%d", dec, err, p.Current)
	}
	// Implement: a full commit is required.
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone,
		Head: "abc123"}, now); err == nil {
		t.Fatal("a short head was accepted")
	}
	head := strings.Repeat("a", 40)
	dec, err = Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone,
		Head: head, Summary: "reset the retry counter"}, now)
	if err != nil || !dec.Accepted || p.Current != 2 || p.StageHeads[1] != head {
		t.Fatalf("implement receipt: %+v %v current=%d heads=%v", dec, err, p.Current, p.StageHeads)
	}
	// Review must name the exact commit.
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptDone,
		Head: strings.Repeat("b", 40), Verdict: assistantwire.RoleVerdictPass}, now); err == nil {
		t.Fatal("a review of another commit was accepted")
	}
	dec, err = Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptDone,
		Head: head, Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"the error path still leaks"}}, now)
	if err != nil || !dec.Accepted || !dec.Rework || p.Current != 1 || p.ReworkRounds != 1 {
		t.Fatalf("rework: %+v %v current=%d rounds=%d", dec, err, p.Current, p.ReworkRounds)
	}
	// The rework carries the review's findings and evidence back to the implementing stage.
	if len(p.Reworks) != 1 || p.Reworks[0].ToStage != 1 || p.Reworks[0].Findings[0] != "the error path still leaks" || p.Reworks[0].Head != head {
		t.Fatalf("rework record = %+v", p.Reworks)
	}
	second := strings.Repeat("c", 64)
	if dec, err = Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: second}, now); err != nil || !dec.Accepted || p.Current != 2 {
		t.Fatalf("second implement: %+v %v", dec, err)
	}
	dec, err = Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptDone,
		Head: second, Verdict: assistantwire.RoleVerdictPass}, now)
	if err != nil || !dec.WaitReview || p.State != assistantwire.RolePipelinePendingReview {
		t.Fatalf("final pass: %+v %v state=%s", dec, err, p.State)
	}
}

func TestDecideRolePipelineReworkBudgetAndBlocked(t *testing.T) {
	p := testPipeline(0)
	now := time.Now()
	p.Current, p.State = 2, assistantwire.RolePipelineRunning
	head := strings.Repeat("d", 40)
	p.StageHeads = []string{"", head, ""}
	dec, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptDone,
		Head: head, Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"missing test"}}, now)
	if err != nil || dec.Rework || p.State != assistantwire.RolePipelineNeedsUser || p.ReworkRounds != 0 {
		t.Fatalf("exhausted budget: %+v %v state=%s rounds=%d", dec, err, p.State, p.ReworkRounds)
	}
	p = testPipeline(2)
	dec, err = Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptBlocked,
		Summary: "the checkout is gone"}, now)
	if err != nil || p.State != assistantwire.RolePipelineNeedsUser || dec.Accepted {
		t.Fatalf("blocked: %+v %v state=%s", dec, err, p.State)
	}
}

func customRole(slug string, readonly bool, kind string) assistantwire.CollaborationRole {
	return assistantwire.CollaborationRole{Role: assistantwire.CollaborationRoleSlug(slug), Name: slug, Purpose: "custom", Kind: assistantwire.RolePipelineStageKind(kind), Capability: kind, DefaultKind: assistantwire.RolePipelineStageKind(kind),
		Runtime: "claude", ReadOnly: readonly, DefaultContract: ContractForKind(kind)}
}

func TestRolePipelineAnyStageTopologyAndReadonlyCeiling(t *testing.T) {
	arch := customRole("@architect", true, assistantwire.RoleStageDesign)
	qa := customRole("@qa", true, assistantwire.RoleStageVerify)
	roles := append(testCollaborationRoles(), arch, qa)
	now := time.Now()
	research, err := Normalize("research", "Research", assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Kind: assistantwire.RoleStageInvestigate, Prompt: "find it"},
		{Role: "@architect", Kind: assistantwire.RoleStageDesign, Prompt: "shape it"},
	}}, 1, now, roles)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := Decide(research, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "a.md"}, now)
	if err != nil || !dec.Accepted || research.Current != 1 {
		t.Fatalf("research stage 1: %+v %v", dec, err)
	}
	dec, err = Decide(research, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "design.md"}, now)
	if err != nil || !dec.WaitReview || research.State != assistantwire.RolePipelinePendingReview {
		t.Fatalf("research final stage: %+v %v state=%s", dec, err, research.State)
	}

	four, err := Normalize("four", "QA flow", assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@codeinsight", Kind: assistantwire.RoleStageInvestigate, Prompt: "find it"},
		{Role: "@dev", Kind: assistantwire.RoleStageImplement, Prompt: "fix it"},
		{Role: "@qa", Kind: assistantwire.RoleStageVerify, Prompt: "verify it"},
		{Role: "@review", Kind: assistantwire.RoleStageReview, Prompt: "review it"},
	}}, 2, now, roles)
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("d", 40)
	for _, r := range []assistantwire.RolePipelineReceipt{
		{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "a.md"},
		{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head},
		{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: assistantwire.RoleVerdictPass},
	} {
		if _, err := Decide(four, r, now); err != nil {
			t.Fatalf("four-stage receipt %+v: %v", r, err)
		}
	}
	dec, err = Decide(four, assistantwire.RolePipelineReceipt{StageIndex: 3, Kind: assistantwire.RoleReceiptDone,
		Head: head, Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"qa missed the timer leak"}}, now)
	if err != nil || !dec.Rework || four.Current != 1 || four.Reworks[0].ToStage != 1 {
		t.Fatalf("four-stage rework: %+v %v current=%d reworks=%+v", dec, err, four.Current, four.Reworks)
	}

	if _, err := Normalize("bad", "Bad", assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
		{Role: "@architect", Kind: assistantwire.RoleStageImplement, Worktree: true, Prompt: "write it"},
	}}, 1, now, roles); err == nil {
		t.Fatal("a readonly role was allowed to write in a worktree")
	}
}
