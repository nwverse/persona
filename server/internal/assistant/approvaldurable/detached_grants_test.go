package approvaldurable

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// grantMemStore is the two-method settings store the book persists to.
type grantMemStore struct {
	mu         sync.Mutex
	vals       map[string][]byte
	putErr     error
	settingErr error
	puts       int
}

func (s *grantMemStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settingErr != nil {
		return false, s.settingErr
	}
	raw, ok := s.vals[key]
	if !ok {
		return false, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, err
	}
	return true, nil
}

func (s *grantMemStore) PutSetting(_ context.Context, key string, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.putErr != nil {
		return s.putErr
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if s.vals == nil {
		s.vals = map[string][]byte{}
	}
	s.vals[key] = raw
	s.puts++
	return nil
}

type minimalPlatformStore struct {
	platform.Store
	*grantMemStore
}

func (s *minimalPlatformStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	return s.grantMemStore.Setting(ctx, key, out)
}

func (s *minimalPlatformStore) PutSetting(ctx context.Context, key string, v any) error {
	return s.grantMemStore.PutSetting(ctx, key, v)
}

func detachedGrantCard(id string) proto.Interaction {
	return proto.Interaction{
		ID: id, MachineID: "mac", SessionID: "s1", Cwd: "/home/u/.persona/assistant",
		ExecutionCwd: "/home/u/.persona/assistant", Kind: proto.IxPermission, OutwardWrite: true,
		ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"printf approved"}`),
		Detachable: true, Resumable: true,
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC(),
	}
}

func noJournal(context.Context, string, string, time.Time) (string, string, bool, bool, error) {
	return "", "", false, false, nil
}

func TestDetachedGrantBookPutConsumesExactlyOnce(t *testing.T) {
	ctx := context.Background()
	st := &grantMemStore{}
	b := &DetachedGrantBook{}
	ix := detachedGrantCard("ix_one")
	if err := b.Put(ctx, st, ix, proto.Resolution{}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if !b.contains("ix_one") {
		t.Fatal("grant not held after Put")
	}

	retry := ix
	retry.ID = "ix_one_retry"
	res, ok, err := b.Consume(ctx, st, retry, noJournal, func(context.Context, string, string, func(string, time.Time) bool) {})
	if err != nil || !ok {
		t.Fatalf("first Consume = %+v ok=%v err=%v", res, ok, err)
	}
	if res.Allow == nil || !*res.Allow || res.ApprovalID != "ix_one" {
		t.Fatalf("consume resolution = %+v", res)
	}
	if b.contains("ix_one") {
		t.Fatal("grant still present after consume")
	}

	// A second retry finds no grant and creates no Allow.
	if _, ok, err := b.Consume(ctx, st, retry, noJournal, func(context.Context, string, string, func(string, time.Time) bool) {}); err != nil || ok {
		t.Fatalf("second Consume ok=%v err=%v, want no match", ok, err)
	}
}

func TestDetachedGrantBookPutIsIdempotentButRejectsConflict(t *testing.T) {
	ctx := context.Background()
	st := &grantMemStore{}
	b := &DetachedGrantBook{}
	ix := detachedGrantCard("ix_idem")
	if err := b.Put(ctx, st, ix, proto.Resolution{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Put(ctx, st, ix, proto.Resolution{}); err != nil {
		t.Fatalf("repeated identical Apply must be idempotent: %v", err)
	}

	changed := ix
	changed.ToolInput = json.RawMessage(`{"command":"printf something else"}`)
	if err := b.Put(ctx, st, changed, proto.Resolution{}); err == nil {
		t.Fatal("a different grant under the same id must be refused")
	}
}

func TestDetachedGrantBookExpiresAndCaps(t *testing.T) {
	ctx := context.Background()
	st := &grantMemStore{}
	now := time.Now().UTC()
	expired := map[string]detachedGrant{
		"ix_old_expired": {Fingerprint: "fp-old", CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour)},
	}
	raw, _ := json.Marshal(expired)
	st.vals = map[string][]byte{DetachedGrantSetting: raw}

	b := &DetachedGrantBook{}
	if err := b.Put(ctx, st, detachedGrantCard("ix_new"), proto.Resolution{}); err != nil {
		t.Fatal(err)
	}
	if b.contains("ix_old_expired") {
		t.Fatal("expired grant must be evicted on Put")
	}
	if !b.contains("ix_new") {
		t.Fatal("new grant missing after Put")
	}

	// Capacity keeps at most detachedGrantKeep grants, evicting the oldest.
	capBook := &DetachedGrantBook{}
	capStore := &grantMemStore{}
	for i := 0; i < detachedGrantKeep+2; i++ {
		if err := capBook.Put(ctx, capStore, detachedGrantCard(fmt.Sprintf("ix_cap_%03d", i)), proto.Resolution{}); err != nil {
			t.Fatal(err)
		}
	}
	capBook.mu.Lock()
	n := len(capBook.grants)
	capBook.mu.Unlock()
	if n != detachedGrantKeep {
		t.Fatalf("grant count = %d, want cap %d", n, detachedGrantKeep)
	}
}

func TestDetachedGrantBookConsumeSaveFailureStaysFailClosed(t *testing.T) {
	ctx := context.Background()
	st := &grantMemStore{}
	b := &DetachedGrantBook{}
	ix := detachedGrantCard("ix_failclosed")
	if err := b.Put(ctx, st, ix, proto.Resolution{}); err != nil {
		t.Fatal(err)
	}
	saveErr := errors.New("synthetic grant write failure")
	st.putErr = saveErr
	retry := ix
	retry.ID = "ix_failclosed_retry"
	if _, ok, err := b.Consume(ctx, st, retry, noJournal, func(context.Context, string, string, func(string, time.Time) bool) {}); !errors.Is(err, saveErr) || ok {
		t.Fatalf("failed consume = ok=%v err=%v, want wrapped save error", ok, err)
	}
	if !b.contains("ix_failclosed") {
		t.Fatal("a failed consume must retain the in-memory grant")
	}
	st.putErr = nil
	if _, ok, err := b.Consume(ctx, st, retry, noJournal, func(context.Context, string, string, func(string, time.Time) bool) {}); err != nil || !ok {
		t.Fatalf("retry after recovered write failed: ok=%v err=%v", ok, err)
	}
}

func TestDetachedGrantBookInlineConsumeRetires(t *testing.T) {
	ctx := context.Background()
	st := &grantMemStore{}
	b := &DetachedGrantBook{}
	ix := detachedGrantCard("ix_inline")
	if err := b.Put(ctx, st, ix, proto.Resolution{}); err != nil {
		t.Fatal(err)
	}
	fp, _ := commandgate.Fingerprint(ix)
	digest, _ := commandgate.StoredFingerprintDigest(fp)
	retry := ix
	retry.ContinueApprovalID = proto.ApprovalID("ix_inline")
	var matchFn func(string, time.Time) bool
	retired := false
	_, ok, err := b.Consume(ctx, st, retry, noJournal, func(_ context.Context, sessionID, id string, match func(string, time.Time) bool) {
		retired = true
		matchFn = match
		if sessionID != "s1" || id != "ix_inline" {
			t.Fatalf("retire hook args session=%q id=%q", sessionID, id)
		}
	})
	if err != nil || !ok {
		t.Fatalf("inline Consume ok=%v err=%v", ok, err)
	}
	if !retired || matchFn == nil {
		t.Fatal("inline consume must invoke the retire hook with a matcher")
	}
	if !matchFn(digest, time.Time{}) {
		t.Fatal("retire matcher must match the grant's canonical digest")
	}
	if matchFn("different-digest", time.Time{}) {
		t.Fatal("retire matcher must reject another digest")
	}
}

func TestDetachedGrantMatchesJournal(t *testing.T) {
	fp, err := commandgate.Fingerprint(detachedGrantCard("ix_j"))
	if err != nil {
		t.Fatal(err)
	}
	digest, ok := commandgate.StoredFingerprintDigest(fp)
	if !ok || digest == "" {
		t.Fatal("fingerprint did not yield a stored digest")
	}
	created := time.Now().Add(-time.Minute)
	updatedAfterGrant := created.Add(30 * time.Second) // the entry was last updated after this grant was born
	updatedBeforeGrant := created.Add(-30 * time.Second)

	// An entry updated at or after the grant's creation covers it regardless of status.
	if !DetachedGrantMatchesJournal(fp, created, "", updatedAfterGrant, "denied") {
		t.Fatal("entry newer than the grant creation must match")
	}
	if !DetachedGrantMatchesJournal(fp, created, "", created, "denied") {
		t.Fatal("an entry at the grant creation cutoff matches even when denied")
	}
	// A terminal entry older than a newer grant cannot cover that grant.
	for _, status := range []string{"denied", "expired", "cancelled", "covered"} {
		if DetachedGrantMatchesJournal(fp, created, "", updatedBeforeGrant, status) {
			t.Fatalf("terminal legacy status %q older than the grant must not match", status)
		}
	}
	// A non-terminal older entry still fails closed across the whole ID.
	if !DetachedGrantMatchesJournal(fp, created, "", updatedBeforeGrant, "failed") {
		t.Fatal("a non-terminal legacy status older than the grant must still match")
	}
	if !DetachedGrantMatchesJournal(fp, created, digest, updatedAfterGrant, "approved") {
		t.Fatal("canonical digest must match the grant fingerprint")
	}
	if DetachedGrantMatchesJournal(fp, created, "00000000000000000000000000000000", updatedAfterGrant, "approved") {
		t.Fatal("a different digest must not match")
	}
}

func TestDetachedGrantContinuationPending(t *testing.T) {
	ctx := context.Background()
	st := &grantMemStore{}
	b := &DetachedGrantBook{}
	ix := detachedGrantCard("ix_pending")
	if err := b.Put(ctx, st, ix, proto.Resolution{}); err != nil {
		t.Fatal(err)
	}
	fp, _ := commandgate.Fingerprint(ix)
	digest, _ := commandgate.StoredFingerprintDigest(fp)

	b.mu.Lock()
	pending, err := b.continuationPendingLocked(ctx, st, "ix_pending", digest, time.Time{})
	b.mu.Unlock()
	if err != nil || !pending {
		t.Fatalf("digest continuation pending=%v err=%v", pending, err)
	}

	b.mu.Lock()
	pending, err = b.continuationPendingLocked(ctx, st, "ix_pending", "", time.Now().Add(time.Hour))
	b.mu.Unlock()
	if err != nil || !pending {
		t.Fatalf("cutoff after creation should be pending: %v err=%v", pending, err)
	}
	b.mu.Lock()
	pending, err = b.continuationPendingLocked(ctx, st, "ix_pending", "", time.Now().Add(-time.Hour))
	b.mu.Unlock()
	if err != nil || pending {
		t.Fatalf("cutoff before creation must not be pending: pending=%v err=%v", pending, err)
	}
}

func TestDetachedGrantBookRevoke(t *testing.T) {
	ctx := context.Background()
	st := &grantMemStore{}
	b := &DetachedGrantBook{}
	ix := detachedGrantCard("ix_revoke")
	if err := b.Put(ctx, st, ix, proto.Resolution{}); err != nil {
		t.Fatal(err)
	}
	alwaysMatch := func(string, time.Time) bool { return true }
	if err := b.Revoke(ctx, st, "ix_revoke", alwaysMatch); err != nil {
		t.Fatal(err)
	}
	if b.contains("ix_revoke") {
		t.Fatal("matching revoke must remove the grant")
	}

	// A non-matching occurrence leaves the grant in place.
	if err := b.Put(ctx, st, ix, proto.Resolution{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Revoke(ctx, st, "ix_revoke", func(string, time.Time) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if !b.contains("ix_revoke") {
		t.Fatal("non-matching revoke must keep the grant")
	}
}

func (b *DetachedGrantBook) contains(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.grants[id]
	return ok
}

func TestDetachedApprovalEditedTextDualFingerprint(t *testing.T) {
	ctx := context.Background()
	st := &grantMemStore{}
	b := &DetachedGrantBook{}
	ix := detachedGrantCard("ix_dual_fingerprint")
	ix.ToolName = "message_send"
	ix.ToolInput = json.RawMessage(`{"channel":"larkcli","target":"oc_123","text":"orig msg","idempotency_key":"k1"}`)
	ix.EditableText = "orig msg"
	allow := true
	if err := b.Put(ctx, st, ix, proto.Resolution{Allow: &allow, EditedText: "edited msg"}); err != nil {
		t.Fatalf("Put edited grant: %v", err)
	}

	b.mu.Lock()
	grant := b.grants[ix.ID]
	b.mu.Unlock()
	if grant.Fingerprint == "" || grant.EditedFingerprint == "" {
		t.Fatalf("grant fingerprints = %+v, want original and edited fingerprints", grant)
	}
	originalFP, err := commandgate.Fingerprint(ix)
	if err != nil {
		t.Fatal(err)
	}
	if !commandgate.FingerprintMatches(grant.Fingerprint, originalFP) {
		t.Fatalf("original fingerprint %q does not match %q", grant.Fingerprint, originalFP)
	}
	editedIX := ix
	editedIX.ToolInput = json.RawMessage(`{"channel":"larkcli","target":"oc_123","text":"edited msg","idempotency_key":"k1"}`)
	editedIX.EditableText = "edited msg"
	editedFP, err := commandgate.Fingerprint(editedIX)
	if err != nil {
		t.Fatal(err)
	}
	if !commandgate.FingerprintMatches(grant.EditedFingerprint, editedFP) {
		t.Fatalf("edited fingerprint %q does not match %q", grant.EditedFingerprint, editedFP)
	}

	retry := editedIX
	retry.ID = "ix_dual_fingerprint_retry"
	res, ok, err := b.Consume(ctx, st, retry, noJournal, func(context.Context, string, string, func(string, time.Time) bool) {})
	if err != nil || !ok || res.Allow == nil || !*res.Allow || res.ApprovalID != ix.ID {
		t.Fatalf("edited retry consume = %+v ok=%v err=%v", res, ok, err)
	}
}

type queuedContinuationAttempt struct {
	received []relay.Message
}

func (a *queuedContinuationAttempt) TryQueuedRelayText(_ context.Context, _, _ string, _ *relay.Message, msg relay.Message) (relay.Message, time.Duration, error) {
	a.received = append(a.received, msg)
	return msg, time.Minute, nil
}

func TestConsumedContinuationReplacedWhileQueued(t *testing.T) {
	ctx := context.Background()
	st := &grantMemStore{}
	ix := detachedGrantCard("ix_queued_replaced")
	flow := &JournalFlow{detached: DetachedGrantBook{}}
	allow := true
	if err := flow.detached.Put(ctx, st, ix, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	fp, err := commandgate.Fingerprint(ix)
	if err != nil {
		t.Fatal(err)
	}
	digest, ok := commandgate.StoredFingerprintDigest(fp)
	if !ok || digest == "" {
		t.Fatal("stored digest missing")
	}
	if _, ok, err := flow.detached.Consume(ctx, st, ix, noJournal, func(context.Context, string, string, func(string, time.Time) bool) {}); err != nil || !ok {
		t.Fatalf("Consume = ok=%v err=%v", ok, err)
	}

	// A newer approval for the same id with a different call input replaces the
	// consumed grant while the old result is still queued. The delivery book is
	// the same instance Delivery reads.
	replacement := detachedGrantCard(ix.ID)
	replacement.ToolInput = json.RawMessage(`{"command":"printf replacement"}`)
	if err := flow.detached.Put(ctx, st, replacement, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatalf("Put replacement grant: %v", err)
	}
	if !flow.detached.contains(ix.ID) {
		t.Fatal("the delivery book does not hold the replacement grant")
	}

	attempt := &queuedContinuationAttempt{}
	base := platformtest.NewBase(t)
	base.SetStore(&minimalPlatformStore{grantMemStore: st})
	port := &flowPort{Base: base}
	delivery := &Delivery{p: port, f: flow, attempt: attempt}

	heads := []relay.Message{
		{From: relay.ApprovalResultFrom + ix.ID, Tool: relay.AskAnswerTool, Text: "old result", Continuation: true, ContinuationDigest: digest, At: time.Now()},
		{From: relay.ApprovalResultFrom + ix.ID, Tool: relay.AskAnswerTool, Text: "old result", Continuation: true, ContinuationDigest: "", At: time.Now().Add(-time.Hour)},
	}
	for i := range heads {
		head := heads[i]
		wantHead := heads[i]
		got, wait, err := delivery.TryQueued(ctx, "mac", "s1", &head)
		if err != nil || wait != time.Minute {
			t.Fatalf("TryQueued %d = %+v wait=%s err=%v", i, got, wait, err)
		}
		if !reflect.DeepEqual(head, wantHead) {
			t.Fatalf("original queued head %d mutated: %+v want %+v", i, head, wantHead)
		}
		if got.Text != ConsumedContinuationText(ix.ID) {
			t.Fatalf("queued message %d text = %q, want consumed marker %q", i, got.Text, ConsumedContinuationText(ix.ID))
		}
	}
	if len(attempt.received) != 2 {
		t.Fatalf("attempts = %d, want 2", len(attempt.received))
	}
	for _, msg := range attempt.received {
		if msg.Text != ConsumedContinuationText(ix.ID) || strings.Contains(msg.Text, "run the same command") {
			t.Fatalf("attempt text = %q, want consumed text without retry instruction", msg.Text)
		}
	}

	// The stale delivery did not consume the replacement: its exact retry is allowed once.
	retry := replacement
	retry.ID = "ix_queued_replaced_retry"
	noopRetire := func(context.Context, string, string, func(string, time.Time) bool) {}
	res, ok, err := flow.detached.Consume(ctx, st, retry, noJournal, noopRetire)
	if err != nil || !ok || res.ApprovalID != ix.ID || res.Allow == nil || !*res.Allow {
		t.Fatalf("replacement Consume = %+v ok=%v err=%v", res, ok, err)
	}
	if _, ok, err := flow.detached.Consume(ctx, st, retry, noJournal, noopRetire); err != nil || ok {
		t.Fatalf("second replacement Consume ok=%v err=%v, want the grant consumed once", ok, err)
	}
}
