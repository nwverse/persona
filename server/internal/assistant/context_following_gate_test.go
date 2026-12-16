//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func followingGateSnapshot(t *testing.T, h *inboxHub) string {
	t.Helper()
	done := make(chan struct{})
	h.Service.takeSnapshot(done)
	<-done
	if h.Service.live.snap == nil {
		t.Fatal("takeSnapshot did not store a snapshot")
	}
	return fitSnapshot(*h.Service.live.snap)
}

func TestTakeSnapshotReadsInboxBeforeKnowledge(t *testing.T) {
	h, e := newInboxHubKB(t)
	h.in.configHook = func() {
		_ = e.Store.PutProject(&kb.Project{Slug: "sample", Name: "Sample project", Status: "active"})
	}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })

	text := followingGateSnapshot(t, h)
	if !strings.Contains(h.Service.live.snap.KB, "Sample project") {
		t.Fatal("knowledge read before inbox")
	}
	const want = "- 在跟的事：没有"
	var sectionLines []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "- 在跟的事") {
			sectionLines = append(sectionLines, line)
		}
	}
	if len(sectionLines) != 1 || sectionLines[0] != want {
		t.Fatalf("Following up section lines = %q, want exactly %q:\n%s", sectionLines, want, text)
	}
}

func TestSnapshotFollowingDisabledOmitsSectionAndItemTitles(t *testing.T) {
	h := newInboxHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
	waiting := followingReviewItem("gate-disabled", &InboxFollow{Who: "对方", Next: "再问一次"},
		&InboxHandling{State: HandlingWaiting}, TierAction)
	h.Service.inbox.mu.Lock()
	h.Service.inbox.items[waiting.ID] = waiting
	h.Service.inbox.mu.Unlock()

	text := followingGateSnapshot(t, h)
	if strings.Contains(text, "- 在跟的事") {
		t.Errorf("a disabled inbox still has a Following up section:\n%s", text)
	}
	if strings.Contains(text, waiting.Title) {
		t.Errorf("a disabled inbox leaked the waiting matter title %q:\n%s", waiting.Title, text)
	}
}

func TestSnapshotFollowingStoreUnavailableOmitsSection(t *testing.T) {
	h := newInboxHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	h.st.imu.Lock()
	h.st.fail = errors.New("inbox store unavailable")
	h.st.imu.Unlock()

	text := followingGateSnapshot(t, h)
	if strings.Contains(text, "- 在跟的事") {
		t.Fatalf("an unavailable inbox store produced a Following up section instead of leaving it out:\n%s", text)
	}
}

func TestInboxConfigUnlockedAndFresh(t *testing.T) {
	h := newInboxHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	b := &h.Service.inbox
	h.in.configHook = func() {
		if !b.cfgMu.TryLock() {
			t.Fatal("locked during read")
		}
		b.cfgMu.Unlock()
	}
	h.Service.inboxConfig(t.Context())
	b.cfgAt = b.cfgAt.Add(-inboxConfigFor)
	h.in.configErr = errors.New("unavailable")
	if _, err := h.Service.inboxConfigFresh(t.Context()); err == nil {
		t.Fatal("accepted cached policy")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	h.in.configHook = func() { t.Fatal("called after cancellation") }
	if !h.Service.inboxConfig(ctx).Agent.Enabled {
		t.Fatal("lost cached switch")
	}
}
