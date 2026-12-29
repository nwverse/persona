package kb

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestDecisionActorUpgradePreservesReceipt(t *testing.T) {
	e := testEngine(t, &scriptModel{})
	s := e.Store
	s.RecordSourceEvents = func() bool { return true }
	putMemoryProject(t, e, "orchard")
	in := NewAcceptedProjectMemoryInput("plant", "", time.Now(), "done", nil, nil)
	in.AddDecision("Tree", "Pear", "Hardy")
	if err := e.SettleAcceptedProjectMemory("orchard", in); err != nil {
		t.Fatal(err)
	}
	var ref kbwire.DurableSourceRef
	if err := s.visitDecisionsLocked("orchard", func(_ string, m kbwire.RetainMaterial) error {
		ref = m.Ref
		ref.Digest = sourceDigest([]byte("Tree Pear Hardy"))
		return s.publishSummaryRef(ref)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishAcceptedDecisions("orchard", in); err != nil {
		t.Fatal(err)
	}
	if _, n, err := s.SourceEventHead(); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	m, status, err := s.ReadSummaryRef(ref)
	if err != nil || status != kbwire.SourceAvailable || m.Content != "Tree Pear Hardy" || !strings.Contains(m.Context, "Agent or supervisor decision") {
		t.Fatal(m, status, err)
	}
	if _, ok := s.ProjectFactCheck("orchard")("Pear"); !ok {
		t.Fatal("legacy publication lost")
	}
}
