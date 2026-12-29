package inboxlink

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

type receiptStore struct {
	mu               sync.Mutex
	rows             map[string][]byte
	failGet, failPut bool
	putHook          func(string)
}

func (s *receiptStore) Setting(_ context.Context, key string, dst any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failGet {
		return false, errors.New("ledger read failed")
	}
	data, ok := s.rows[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(data, dst)
}

func (s *receiptStore) PutSetting(_ context.Context, key string, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failPut && key == ForwardLedgerKey {
		return errors.New("ledger write failed")
	}
	if s.putHook != nil {
		s.putHook(key)
	}
	if s.rows == nil {
		s.rows = make(map[string][]byte)
	}
	data, err := json.Marshal(v)
	if err == nil {
		s.rows[key] = data
	}
	return err
}

func TestInboxTodoForwardLedgerSerializedAndFailedLoadDoesNotClobber(t *testing.T) {
	ctx := context.Background()
	st := &receiptStore{failGet: true}
	// Pre-seed a persisted record in the underlying memStore.
	existingKey := ForwardKey("github:existing", "todo_existing")
	if err := st.PutSetting(ctx, ForwardLedgerKey, map[string]ForwardRecord{
		existingKey: {
			InboxItemID: "github:existing",
			TodoID:      "todo_existing",
			Last:        "c0",
			Status:      "forwarded",
			ForwardedAt: time.Now().UTC(),
		},
	}); err != nil {
		t.Fatal(err)
	}

	var book ForwardLedger

	// Failed initial load must NOT publish an empty map or mark forwardLoaded=true.
	if err := book.Load(ctx, st); err == nil {
		t.Fatal("expected loadTodoForwardLedger to fail when store Setting fails")
	}
	loaded := book.receipts != nil
	if loaded {
		t.Fatal("failed initial load must leave forwardLoaded=false")
	}

	// Once load succeeds, the pre-seeded record must be intact.
	st.mu.Lock()
	st.failGet = false
	st.mu.Unlock()
	if err := book.Load(ctx, st); err != nil {
		t.Fatalf("loadTodoForwardLedger after recovery: %v", err)
	}
	claimed, _, err := book.Claim(ctx, st, "github:existing", "todo_existing", "c0")
	if err != nil || claimed {
		t.Fatalf("pre-seeded record must deduplicate, got claimed=%v err=%v", claimed, err)
	}

	// Concurrent finishTodoForward writes for two distinct keys must serialize so neither clobbers the other.
	enteredFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	var hookOnce sync.Once
	st.mu.Lock()
	st.putHook = func(key string) {
		if key == ForwardLedgerKey {
			hookOnce.Do(func() {
				close(enteredFirst)
				<-releaseFirst
			})
		}
	}
	st.mu.Unlock()

	var wg sync.WaitGroup
	recA := ForwardRecord{InboxItemID: "github:a", TodoID: "todo_a", Last: "1", Status: "forwarded", ForwardedAt: time.Now().UTC()}
	recB := ForwardRecord{InboxItemID: "github:b", TodoID: "todo_b", Last: "1", Status: "forwarded", ForwardedAt: time.Now().UTC()}
	if ok, _, err := book.Claim(ctx, st, recA.InboxItemID.String(), recA.TodoID.String(), recA.Last); err != nil || !ok {
		t.Fatalf("claim A failed: ok=%v err=%v", ok, err)
	}
	if ok, _, err := book.Claim(ctx, st, recB.InboxItemID.String(), recB.TodoID.String(), recB.Last); err != nil || !ok {
		t.Fatalf("claim B failed: ok=%v err=%v", ok, err)
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := book.Finish(ctx, st, recA, true); err != nil {
			t.Errorf("finish A: %v", err)
		}
	}()
	<-enteredFirst
	go func() {
		defer wg.Done()
		if err := book.Finish(ctx, st, recB, true); err != nil {
			t.Errorf("finish B: %v", err)
		}
	}()
	close(releaseFirst)
	wg.Wait()

	var persisted map[string]ForwardRecord
	ok, err := st.Setting(ctx, ForwardLedgerKey, &persisted)
	if err != nil || !ok {
		t.Fatalf("read persisted ledger: ok=%v err=%v", ok, err)
	}
	for _, k := range []string{existingKey, ForwardKey("github:a", "todo_a"), ForwardKey("github:b", "todo_b")} {
		if _, exists := persisted[k]; !exists {
			t.Fatalf("persisted ledger lost concurrent/existing key %q: %+v", k, persisted)
		}
	}
}

func TestForwardIntentSurvivesReceiptLoss(t *testing.T) {
	for _, mode := range []string{"restart before receipt", "failed receipt", "legacy timeout"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			st := &receiptStore{}
			r := ForwardRecord{InboxItemID: "event", TodoID: "owner", Last: "a", MachineID: "node", SessionID: "worker", ClientMsgID: "original", Status: "uncertain"}
			var before, after ForwardLedger
			if won, _, err := before.Claim(ctx, st, r.InboxItemID.String(), r.TodoID.String(), r.Last); !won || err != nil {
				t.Fatalf("initial claim: %v", err)
			}
			if mode == "legacy timeout" {
				if err := before.Finish(ctx, st, r, true); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := before.Intent(ctx, st, r, true); err != nil {
					t.Fatal(err)
				}
				if mode == "failed receipt" {
					st.failPut = true
					sent := r
					sent.Status = "forwarded"
					if err := before.Finish(ctx, st, sent, true); err == nil {
						t.Fatal("expected receipt write to fail")
					}
					st.failPut = false
				}
			}
			if won, _, err := after.Claim(ctx, st, r.InboxItemID.String(), "other", r.Last); won || err != nil {
				t.Fatalf("another task could claim pending delivery: %v", err)
			}
			won, retry, err := after.Claim(ctx, st, r.InboxItemID.String(), r.TodoID.String(), r.Last)
			if !won || err != nil || retry == nil || *retry != r {
				t.Fatalf("lost original destination or message ID: %+v, %v", retry, err)
			}
			r.Status = "forwarded"
			if err := after.Finish(ctx, st, r, true); err != nil {
				t.Fatal(err)
			}
			if won, _, err := after.Claim(ctx, st, r.InboxItemID.String(), "other", r.Last); won || err != nil {
				t.Fatal("terminal receipt did not follow the event")
			}
			if won, retry, err := after.Claim(ctx, st, r.InboxItemID.String(), "other", "b"); !won || retry != nil || err != nil {
				t.Fatal("new cursor blocked")
			}
		})
	}
}

func TestForwardLegacyJSONRoundTrip(t *testing.T) {
	const old = `{"inbox_item_id":"item","todo_id":"task","last":"a","canonical_url":"https://example.com/review","status":"uncertain","machine_id":"node","session_id":"agent","client_msg_id":"original","was_resume":true,"reason":"timeout","forwarded_at":"2026-01-02T03:04:05Z"}`
	var rec ForwardRecord
	if err := json.Unmarshal([]byte(old), &rec); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(rec)
	if err != nil || string(raw) != old {
		t.Fatalf("stored receipt changed: %s, %v", raw, err)
	}
}
