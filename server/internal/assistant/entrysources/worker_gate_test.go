package entrysources

import "testing"

func TestWorkerKnowledgeGateRejectsMissingTaskGuestLegacyAndPrivacy(t *testing.T) {
	base := func() bool { return WorkerKnowledgeAllowed("worker", "session", true, true, "", true, false, true) }
	if !base() {
		t.Fatal("valid linked worker was rejected")
	}
	for name, allowed := range map[string]bool{
		"missing task": WorkerKnowledgeAllowed("worker", "session", true, true, "", false, false, true),
		"guest":        WorkerKnowledgeAllowed("worker", "session", true, true, "", true, false, false),
		"legacy":       WorkerKnowledgeAllowed("work", "session", true, false, "", true, false, true),
		"privacy":      WorkerKnowledgeAllowed("worker", "session", true, true, "private", true, false, true),
	} {
		if allowed {
			t.Errorf("%s worker passed the gate", name)
		}
	}
}
