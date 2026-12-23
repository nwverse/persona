package closeout

import "testing"

func TestGapsKeepsEveryMissingAndWaitingLine(t *testing.T) {
	report := "Done.\n\n### Persona work report\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Missing: First gap\n- Missing: Second gap\n- Waiting: Platform approval\n\n---"
	missing, waiting, ok := Gaps(report)
	if !ok || len(missing) != 2 || missing[0] != "First gap" || missing[1] != "Second gap" || len(waiting) != 1 || waiting[0] != "Platform approval" {
		t.Fatalf("Gaps = %q, %q, %v", missing, waiting, ok)
	}
	block := "<closeout status=\"blocked\" merged=\"no\" deployed=\"n/a\">\nmissing: First gap\nmissing: Second gap\nwaiting: Review click\n</closeout>"
	missing, waiting, ok = Gaps(block)
	if !ok || len(missing) != 2 || len(waiting) != 1 {
		t.Fatalf("block Gaps = %q, %q, %v", missing, waiting, ok)
	}
	if _, _, ok := Gaps("no closeout here"); ok {
		t.Fatal("text without a closeout must not report gaps")
	}
}

func TestDeliveryBlockOwnFinalRecord(t *testing.T) {
	reply := "Draft.\n\n<closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\ndid: Fixed the bug.\n</closeout>\n"
	if got := DeliveryBlock(reply); got == "" {
		t.Fatal("final closeout block was not returned")
	}
	if got := DeliveryBlock("Example only:\n\n```\n<closeout status=\"done\" merged=\"n/a\" deployed=\"n/a\">\ndid: x\n</closeout>\n```"); got != "" {
		t.Fatalf("quoted example returned %q", got)
	}
}
