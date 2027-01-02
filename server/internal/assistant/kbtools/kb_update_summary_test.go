package kbtools

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/kb"
)

// A recap sent as summary is refused with the way out; confirmed, the answer says what was locked and kept; and
// summary_policy auto gives the page back, for the owner only.
func TestKBUpdateSummaryGuardAndUnlock(t *testing.T) {
	h := newHost(t)
	ctx := t.Context()
	page := "## Goal\n" + strings.Repeat("Ship it. ", 150) + "\n\n## Decisions\n" + strings.Repeat("Keep it. ", 150)
	args := func(fields map[string]any) json.RawMessage {
		fields["kind"], fields["id"] = "projects", "atlas"
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	out := h.tool(t, ctx, "kb_update", string(args(map[string]any{"summary": page})))
	if !strings.Contains(out, "summary_policy=auto") || strings.Contains(out, ".summary.prev.md") {
		t.Fatalf("first summary: %q", out)
	}

	_, err := New(h).Tool(ctx, "kb_update", args(map[string]any{"summary": "Done for today."}))
	if !errors.Is(err, kb.ErrSummaryShrink) || !strings.Contains(err.Error(), "log") || !strings.Contains(err.Error(), "confirm_shrink=true") {
		t.Fatalf("a recap was not refused with the way out: %v", err)
	}
	if got := h.e.Store.Summary(kb.KindProject, "atlas"); got != page+"\n" && got != strings.TrimSpace(page)+"\n" {
		t.Fatalf("the refused recap changed the page: %.80q", got)
	}

	out = h.tool(t, ctx, "kb_update", string(args(map[string]any{"summary": "Done for today.", "confirm_shrink": true})))
	if !strings.Contains(out, "projects/atlas/.summary.prev.md") {
		t.Fatalf("the answer does not say where the replaced page is: %q", out)
	}

	locked := func() bool {
		p, _ := h.e.Store.Project("atlas")
		return slices.Contains(p.LockedFields, "summary")
	}
	if _, err := New(h).Tool(requestrole.WithNotOwner(ctx, true), "kb_update", args(map[string]any{"summary_policy": "auto"})); err == nil || !locked() {
		t.Fatalf("someone other than the owner unlocked the summary: %v", err)
	}
	h.tool(t, ctx, "kb_update", string(args(map[string]any{"summary_policy": "auto"})))
	if locked() {
		t.Fatal("summary_policy auto left the summary locked")
	}
	if out := h.tool(t, ctx, "kb_update", string(args(map[string]any{"summary": "Restored.", "summary_policy": "auto"}))); strings.Contains(out, "is locked") {
		t.Fatalf("an unlocked summary is called locked: %q", out)
	}
}

// summary_policy auto unlocks a chat's summary, so the answer must not call it unsaved; off means nothing for a chat.
func TestKBUpdateChatSummaryPolicy(t *testing.T) {
	h := newHost(t)
	ctx := t.Context()
	if err := h.e.Store.PutChat(&kb.Chat{ID: "team-chat", Name: "Team"}); err != nil {
		t.Fatal(err)
	}
	locked := func() bool {
		c, _ := h.e.Store.Chat("team-chat")
		return slices.Contains(c.LockedFields, "summary")
	}
	h.tool(t, ctx, "kb_update", `{"kind":"chats","id":"team-chat","summary":"Plans the launch."}`)
	if !locked() {
		t.Fatal("an explicit chat summary was not locked")
	}
	out := h.tool(t, ctx, "kb_update", `{"kind":"chats","id":"team-chat","summary_policy":"off"}`)
	if !strings.Contains(out, "Not saved: summary_policy") || !locked() {
		t.Fatalf("off on a chat: locked %v, %q", locked(), out)
	}
	out = h.tool(t, ctx, "kb_update", `{"kind":"chats","id":"team-chat","summary_policy":"auto"}`)
	if strings.Contains(out, "Not saved") || locked() {
		t.Fatalf("auto on a chat: locked %v, %q", locked(), out)
	}
}
