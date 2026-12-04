package assistant

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRelayBatchSurvivesOldWriterReplacingFirstKey(t *testing.T) {
	ctx := context.Background()
	st := newCountingRelayStore()
	s, _ := batchServiceOn(t, st)
	queueEvent(t, s, "a")
	queueEvent(t, s, "b")
	before := queueOf(s, "conv1")
	if len(before) != 1 || len(before[0].parts("conv1")) != 2 {
		t.Fatalf("queue %+v, want one batch with two events", before)
	}

	// The old writer reads only fields it knows. Its replace path compares the outer event identity.
	type oldEvent struct {
		Tool  string    `json:"tool"`
		From  string    `json:"from"`
		Key   string    `json:"key"`
		Title string    `json:"title"`
		Text  string    `json:"text"`
		State string    `json:"state"`
		At    time.Time `json:"at"`
	}
	var old struct {
		Queue map[string][]oldEvent `json:"queue"`
	}
	if _, err := st.Setting(ctx, relayKey, &old); err != nil {
		t.Fatal(err)
	}
	updated := oldEvent{Tool: extensionEventTool, From: "example-monitor", Key: "a", Title: "Rollback update of a", State: "info", At: before[0].At.Add(time.Nanosecond)}
	updated.Text = prompts.RenderExtensionEvent(prompts.ExtensionEvent{
		ID: updated.From, Name: "Example Monitor", Key: updated.Key, Title: updated.Title, Severity: updated.State,
	})
	q := old.Queue["conv1"]
	replaced := false
	for i, queued := range q {
		if queued.Tool == updated.Tool && queued.From == updated.From && queued.Key == updated.Key {
			q[i] = updated
			replaced = true
			break
		}
	}
	if !replaced {
		q = append(q, updated)
	}
	old.Queue["conv1"] = q
	if err := st.PutSetting(ctx, relayKey, old); err != nil {
		t.Fatal(err)
	}

	restarted, f := batchServiceOn(t, st)
	after := queueOf(restarted, "conv1")
	if len(after) != 2 || after[1].Text != updated.Text || after[0].Text != before[0].Text ||
		relayMsgID("conv1", after[0]) != relayMsgID("conv1", before[0]) {
		t.Fatalf("queue %+v, want the original batch and the old writer's update", after)
	}
	parts := after[0].parts("conv1")
	if len(parts) != 2 || parts[0].Key != "a" || parts[1].Key != "b" {
		t.Fatalf("parts %+v, want both original event keys", parts)
	}
	res, err := event(restarted, "example-monitor", `{"key":"b","title":"Newer b"}`)
	if err != nil || res.Delivery != assistantwire.EventReplaced {
		t.Fatalf("replace recovered event: %+v %v", res, err)
	}
	after = queueOf(restarted, "conv1")
	if len(after) != 2 || after[1].Title != updated.Title {
		t.Fatalf("queue %+v, want the batch and the old writer's update", after)
	}
	if titles := partTitles(after[0]); len(titles) != 2 || titles[0] != "Event a" || titles[1] != "Newer b" {
		t.Fatalf("batch titles %v, want Event a and Newer b", titles)
	}

	res, err = event(restarted, "example-monitor", `{"key":"a","title":"Latest version of a"}`)
	if err != nil || res.Delivery != assistantwire.EventReplaced {
		t.Fatalf("replace the batched version of a: %+v %v", res, err)
	}
	after = queueOf(restarted, "conv1")
	// The old queue format cannot say whether the standalone update was queued with replace:false.
	if len(after) != 2 || !slices.Equal(partTitles(after[0]), []string{"Latest version of a", "Newer b"}) || after[1].Text != updated.Text ||
		!slices.Equal(after, storedRelayState(t, st).Queue["conv1"]) {
		t.Fatalf("queue %+v, want the updated batch and the standalone event in memory and storage", after)
	}
	mainStatus(f, proto.StatusIdle)
	drainRelayTest(t, restarted, batchIdle)
	drainRelayTest(t, restarted, batchIdle)
	if sent := f.sentTexts("conv1"); len(sent) != 2 || !strings.Contains(sent[0], "Latest version of a") ||
		!strings.Contains(sent[0], "Newer b") || !strings.Contains(sent[1], updated.Title) ||
		strings.Contains(sent[1], "Latest version of a") || strings.Contains(sent[1], "Newer b") ||
		len(queueOf(restarted, "conv1")) != 0 {
		t.Fatalf("sent %q, want the updated batch followed by the standalone event", sent)
	}
}

func TestRelayBatchHistoryShowsMixedApprovalStatuses(t *testing.T) {
	s, _ := batchService(t)
	at := time.Now().UTC()
	denied := approvalResultMsg("ix_denied", "The first change did not run.\n\nIt needs a new request.", at)
	applied := approvalResultMsg("ix_applied", "The second change ran.", at)
	applied.ApprovalResultMarker = prompts.ApprovalResultMarker("ix_applied", "applied", "approval", "")
	for _, msg := range []relayMsg{denied, applied} {
		if err := s.queueApprovalResult("server", "conv1", msg); err != nil {
			t.Fatal(err)
		}
	}
	q := queueOf(s, "conv1")
	if len(q) != 1 {
		t.Fatalf("queue %+v, want one turn", q)
	}
	text := relayDeliveryText(q[0])
	if want := relayDeliveryText(denied) + "\n\n" + relayDeliveryText(applied); text != want {
		t.Fatalf("model text %q, want %q", text, want)
	}
	in := prompts.ParseInjectedForLanguage(text, i18n.En)
	wantDetail := "Approval denied\n" + denied.Text + "\n\nApproved change applied\n" + applied.Text
	if !prompts.IsApprovalResult(in) || in.Kind != proto.InjectedSystem || in.State != "approvals" ||
		in.Line != "Approval results" || in.Detail != wantDetail {
		t.Fatalf("history %+v, want one approval summary with detail %q", in, wantDetail)
	}
	item := proto.Item{Role: "user", Kind: proto.KindText, Text: text, Injected: in}
	for _, viewer := range []i18n.Lang{i18n.Ja, i18n.ZhHans} {
		got := prompts.LocalizedApprovalResultBatch(viewer, item)
		wantLine := i18n.T(viewer, "injected.approvals")
		want := i18n.T(viewer, "injected.approval_denied") + "\n" + denied.Text + "\n\n" +
			i18n.T(viewer, "injected.approval_applied") + "\n" + applied.Text
		if got == nil || got.Line != wantLine || got.Detail != want {
			t.Fatalf("history in %s: %+v, want %q with detail %q", viewer, got, wantLine, want)
		}
	}
	if in.Line != "Approval results" || in.Detail != wantDetail || item.Text != text {
		t.Fatalf("localizing history changed the original item: %+v", item)
	}
	if in := prompts.ParseInjected(prompts.ProtectUserMessage(text)); in != nil {
		t.Fatalf("pasted results were classified as a system message: %+v", in)
	}
}
