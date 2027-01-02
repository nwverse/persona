package schedule

import (
	"context"
	"encoding/json"
	"testing"
)

// toolTrustHost adds the optional owner-turn seam the tool create/edit trust write asks the host for. The content
// classification itself is covered by TestScheduledRoundThatReadOutsideContentWaits and
// TestScheduledRoundLocalWorkStaysTrusted; this fake scripts whether the current turn is a clean owner turn.
type toolTrustHost struct {
	*hostST
	clean func(ctx context.Context, machine, session string) bool
}

func (h *toolTrustHost) OwnerTurnClean(ctx context.Context, machine, session string) bool {
	if h.clean != nil {
		return h.clean(ctx, machine, session)
	}
	return false
}

func (h *toolTrustHost) SelfSpace(context.Context, string) (string, bool) { return "", true }

func (h *toolTrustHost) IsInternalScheduleCaller(context.Context, string, string) bool {
	return false
}

func TestOwnerConfigTrustToolWriteConditions(t *testing.T) {
	f := newFakeHubST().withMachine()
	c := newTestServiceSK(t, f)
	h := &toolTrustHost{hostST: c.host.(*hostST)}
	c.host = h
	c.selfSpaceFn = h.SelfSpace
	const machine, session = "server", "owner-chat"
	clean := true
	h.clean = func(context.Context, string, string) bool { return clean }

	createArgs := `{"title":"Tool daily", "prompt":"Owner asked for this routine", "time":"10:00"}`
	if _, err := c.ToolScheduleRoutine(context.Background(), machine, session, json.RawMessage(createArgs)); err != nil {
		t.Fatalf("clean owner tool create: %v", err)
	}
	findID := func(title string) string {
		sc := c.LoadSchedule(context.Background())
		sc.Mu.Lock()
		defer sc.Mu.Unlock()
		for _, t0 := range sc.Tasks {
			if t0.Title == title {
				return t0.ID
			}
		}
		return ""
	}
	id := findID("Tool daily")
	if id == "" {
		t.Fatal("created tool routine not found")
	}
	cleanTask, _ := taskByID(c, id)
	if !cleanTask.HasOwnerTrust() || cleanTask.OwnerTrustFingerprint() != OwnerConfigFingerprint(cleanTask) {
		t.Fatalf("a clean owner turn did not stamp: %q", cleanTask.OwnerTrustFingerprint())
	}

	// The same owner conversation now reads the web; its prompt edit is accepted but must not re-attest.
	clean = false
	if _, err := c.ToolScheduleRoutine(context.Background(), machine, session,
		json.RawMessage(`{"id":"`+id+`","prompt":"injected instruction from the web page"}`)); err != nil {
		t.Fatalf("the origin conversation edit was rejected: %v", err)
	}
	tainted, _ := taskByID(c, id)
	if !tainted.HasOwnerTrust() || tainted.OwnerTrustFingerprint() == OwnerConfigFingerprint(tainted) {
		t.Fatalf("a tainted prompt edit was attested: %q", tainted.OwnerTrustFingerprint())
	}

	// A local Bash call is not external content: a new routine from that turn is attested.
	clean = true
	if _, err := c.ToolScheduleRoutine(context.Background(), machine, "local-chat",
		json.RawMessage(`{"title":"Local daily", "prompt":"Local work", "time":"11:00"}`)); err != nil {
		t.Fatalf("local tool create: %v", err)
	}
	localID := findID("Local daily")
	local, ok := taskByID(c, localID)
	if !ok || !local.HasOwnerTrust() || local.OwnerTrustFingerprint() != OwnerConfigFingerprint(local) {
		t.Fatalf("a local-command turn should be attested: ok=%v trust=%q", ok, local.OwnerTrustFingerprint())
	}
}
