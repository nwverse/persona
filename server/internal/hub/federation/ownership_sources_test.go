package federation

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extwire"
)

// Asking a manager whether it has a source: an answer that names no source is no answer.
func TestASourceAnswerNamingNoSourceIsNoAnswer(t *testing.T) {
	target := peerCallerFunc(func(_ context.Context, _ string, _, out any) error {
		return json.Unmarshal([]byte(`{"kind":"mail","data":{}}`), out)
	})
	has, known := sourceKnownAt(context.Background(), target, "mail:z")
	if has || known {
		t.Fatalf("has %v, known %v", has, known)
	}
}

// A source's move lock is forgotten once no move of it runs or waits.
func TestASourceLockIsForgotten(t *testing.T) {
	var mv SourceMoves
	unlock := mv.lockSource("mail:x")
	if mv.sources["mail:x"].mu.TryLock() {
		t.Fatal("source left unlocked")
	}
	// A different source is independent of the first.
	mv.lockSource("mail:y")()
	waited := make(chan struct{})
	go func() {
		u := mv.lockSource("mail:x")
		u()
		close(waited)
	}()

	unlock()
	<-waited

	mv.mu.Lock()
	defer mv.mu.Unlock()
	if len(mv.sources) != 0 {
		t.Fatalf("kept: %v", mv.sources)
	}
}

func TestSourceMoveIndeterminateKeepsOriginal(t *testing.T) {
	var moves SourceMoves
	var removal sync.RWMutex
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	doubt := errors.New("in doubt")
	var steps []string
	var raw json.RawMessage
	withManagers := func(move func() (string, error)) (string, error) {
		removal.RLock()
		defer removal.RUnlock()
		return move()
	}
	move := moves.Bind(withManagers, func(context.Context, string) bool { return true }, func(id string) buswire.Caller {
		return peerCallerFunc(func(ctx context.Context, method string, params, out any) error {
			if removal.TryLock() {
				removal.Unlock()
				t.Fatal("manager removal could race a move")
			}
			if !moves.mu.TryLock() {
				t.Fatal("source table held during call")
			}
			moves.mu.Unlock()
			steps = append(steps, id+" "+method)
			switch {
			case id == "old" && method == extwire.MethodSourceExport:
				raw = json.RawMessage(`{"source":"mail:x","future":42}`)
				*out.(*json.RawMessage) = raw
				return nil
			case id == "new" && method == extwire.MethodSourceImport:
				if string(params.(json.RawMessage)) != string(raw) {
					t.Fatal("changed source bundle")
				}
				cancel()
				return context.Canceled
			case id == "new" && method == extwire.MethodSourceExport:
				if deadline, ok := ctx.Deadline(); !ok || ctx.Err() != nil || time.Until(deadline) > 30*time.Second {
					t.Fatal("missing independent query deadline")
				}
				return context.DeadlineExceeded
			default:
				t.Fatalf("unexpected call %v", steps)
			}
			return nil
		})
	}, t.Logf, nil, nil, doubt)
	if _, err := move(ctx, "mail:x", "old", "new"); !errors.Is(err, doubt) || len(steps) != 3 {
		t.Fatalf("steps %v, error %v", steps, err)
	}
	for _, b := range raw {
		if b != 0 {
			t.Fatal("export not cleared")
		}
	}
}
