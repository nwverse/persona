package mcpdedup

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func decodeAuthzReq(t *testing.T, raw string) Request {
	t.Helper()
	req, err := DecodeRequest(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func originReq(t *testing.T, origin string) Request {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"name": "meeting_list", "args": map[string]any{}, "session_id": "sess-authz",
		"assistant": true, "op_id": "op-authz", "origin": origin})
	if err != nil {
		t.Fatal(err)
	}
	return decodeAuthzReq(t, string(raw))
}

func secretReq(t *testing.T, verified bool) Request {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"name": "secret_store", "args": map[string]any{"action": "list"},
		"session_id": "sess-authz", "op_id": "op-authz", "verified_secret_store_caller": verified})
	if err != nil {
		t.Fatal(err)
	}
	return decodeAuthzReq(t, string(raw))
}

func wantReceiptConflict(t *testing.T, res proto.ToolResult, err error) {
	t.Helper()
	if err != nil || !res.IsError || len(res.Content) != 1 || !strings.Contains(res.Content[0].Text, "different request") {
		t.Fatalf("got (%+v, %v), want an op_id conflict", res, err)
	}
}

func wantReceiptText(t *testing.T, res proto.ToolResult, err error, text string) {
	t.Helper()
	if err != nil || res.IsError || len(res.Content) != 1 || res.Content[0].Text != text {
		t.Fatalf("got (%+v, %v), want %q", res, err, text)
	}
}

// authzContextChanges are pairs of calls that differ only in what the node attested about their caller.
func authzContextChanges(t *testing.T) map[string][2]Request {
	return map[string][2]Request{
		"user receipt, inbox caller":               {originReq(t, "user"), originReq(t, "inbox")},
		"user receipt, aside caller":               {originReq(t, "user"), originReq(t, "aside")},
		"ordinary receipt, inbox caller":           {originReq(t, ""), originReq(t, "inbox")},
		"task receipt, ordinary caller":            {originReq(t, "task"), originReq(t, "")},
		"inbox receipt, channel caller":            {originReq(t, "inbox"), originReq(t, "channel")},
		"attested secret_store, unattested":        {secretReq(t, true), secretReq(t, false)},
		"unattested secret_store denial, attested": {secretReq(t, false), secretReq(t, true)},
	}
}

func TestReceiptIsNotReplayedAcrossAuthzContexts(t *testing.T) {
	for name, pair := range authzContextChanges(t) {
		t.Run(name, func(t *testing.T) {
			st := NewMemStore(nil, 0)
			var runs atomic.Int32
			run := func(context.Context) Outcome {
				runs.Add(1)
				return Done(proto.TextResult("first caller's result", false))
			}
			res, err := New().Do(t.Context(), st, "node-a", pair[0], run)
			wantReceiptText(t, res, err, "first caller's result")
			// Another Deduper over the same store is the manager after a restart: only the stored receipt can tell.
			res, err = New().Do(t.Context(), st, "node-a", pair[1], run)
			wantReceiptConflict(t, res, err)
			res, err = New().Do(t.Context(), st, "node-a", pair[0], run)
			wantReceiptText(t, res, err, "first caller's result")
			if runs.Load() != 1 {
				t.Fatalf("runs = %d, want 1", runs.Load())
			}
		})
	}
}

func TestInFlightCallIsNotSharedAcrossAuthzContexts(t *testing.T) {
	for name, pair := range authzContextChanges(t) {
		t.Run(name, func(t *testing.T) {
			d := New()
			key := opKey{machine: "node-a", session: "sess-authz", opID: "op-authz"}
			started, release := make(chan struct{}), make(chan struct{})
			type reply struct {
				res proto.ToolResult
				err error
			}
			call := func(req Request, run func(context.Context) Outcome) <-chan reply {
				out := make(chan reply, 1)
				go func() {
					res, err := d.Do(t.Context(), nil, "node-a", req, run)
					out <- reply{res, err}
				}()
				return out
			}
			second := func(context.Context) Outcome {
				t.Error("a second call ran under a claimed op_id")
				return Done(proto.TextResult("duplicate", false))
			}
			leader := call(pair[0], func(context.Context) Outcome {
				close(started)
				<-release
				return Done(proto.TextResult("leader's result", false))
			})
			<-started
			joined := call(pair[0], second)
			waitUntil(t, "the same caller's retry to join", func() bool { return d.flightWaiters(key) == 2 })

			// The refusal must not wait for the running call; on a shared flight this would block until release.
			other := call(pair[1], second)
			waitUntil(t, "the other caller's answer", func() bool { return len(other) == 1 || d.flightWaiters(key) == 3 })
			close(release)
			got := <-other
			wantReceiptConflict(t, got.res, got.err)
			for _, c := range []<-chan reply{leader, joined} {
				got := <-c
				wantReceiptText(t, got.res, got.err, "leader's result")
			}
		})
	}
}

// previousRelease is a store as the release before authz_digest uses it: it neither writes nor reads the column.
type previousRelease struct{ Store }

func (p previousRelease) BeginMCPCallOp(ctx context.Context, op db.MCPCallOp) (*db.MCPCallOp, bool, error) {
	op.AuthzDigest = ""
	stored, claimed, err := p.Store.BeginMCPCallOp(ctx, op)
	return withoutAuthzDigest(stored), claimed, err
}

func (p previousRelease) MCPCallOp(ctx context.Context, machineID, sessionID, opID string) (*db.MCPCallOp, error) {
	stored, err := p.Store.MCPCallOp(ctx, machineID, sessionID, opID)
	return withoutAuthzDigest(stored), err
}

func withoutAuthzDigest(op *db.MCPCallOp) *db.MCPCallOp {
	if op != nil {
		op.AuthzDigest = ""
	}
	return op
}

// The previous release compares digest byte for byte, so what it computed for these calls is frozen here.
func TestDigestStaysThePreviousReleases(t *testing.T) {
	for _, origin := range []string{"", "user", "inbox"} {
		if got := Digest("node-a", originReq(t, origin)); got != "21a2e76e770382c1e297adb04b460d48773c72f835e5cddfee2e272739a056ec" {
			t.Errorf("origin %q: digest = %s", origin, got)
		}
	}
	for _, verified := range []bool{true, false} {
		if got := Digest("node-a", secretReq(t, verified)); got != "3ed348faa488391967b60368ef790206b6d64a78a03c290656ddd874e4719402" {
			t.Errorf("secret_store verified=%v: digest = %s", verified, got)
		}
	}
}

func TestReceiptsReplayAcrossUpgradeAndRollback(t *testing.T) {
	for name, req := range map[string]Request{"inbox": originReq(t, "inbox"), "attested secret_store": secretReq(t, true)} {
		for _, tc := range []struct {
			name           string
			claims, retry  func(Store) Store
			recordsContext bool
		}{
			{"old to new", func(s Store) Store { return previousRelease{s} }, func(s Store) Store { return s }, false},
			{"new to old", func(s Store) Store { return s }, func(s Store) Store { return previousRelease{s} }, true},
			{"new to new", func(s Store) Store { return s }, func(s Store) Store { return s }, true},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				st := NewMemStore(nil, 0)
				res, err := New().Do(t.Context(), tc.claims(st), "node-a", req, func(context.Context) Outcome {
					return Done(proto.TextResult("sent", false))
				})
				wantReceiptText(t, res, err, "sent")
				res, err = New().Do(t.Context(), tc.retry(st), "node-a", req, func(context.Context) Outcome {
					t.Error("the retry ran the call again")
					return Done(proto.TextResult("sent twice", false))
				})
				wantReceiptText(t, res, err, "sent")
				op, err := st.MCPCallOp(t.Context(), "node-a", "sess-authz", "op-authz")
				if err != nil || op == nil || (op.AuthzDigest != "") != tc.recordsContext {
					t.Fatalf("receipt = %+v, %v, want a recorded context: %v", op, err, tc.recordsContext)
				}
			})
		}
	}
}

// A retry on the new slot waits for a call the old slot claimed and is still running.
func TestPendingReceiptOfThePreviousReleaseIsAwaited(t *testing.T) {
	st := NewMemStore(nil, 0)
	req := originReq(t, "inbox")
	if _, claimed, err := (previousRelease{st}).BeginMCPCallOp(t.Context(), db.MCPCallOp{
		MachineID: "node-a", SessionID: "sess-authz", OpID: "op-authz", Digest: Digest("node-a", req),
	}); err != nil || !claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	raw, err := json.Marshal(proto.TextResult("old slot's result", false))
	if err != nil {
		t.Fatal(err)
	}
	polled := &polledStore{Store: st, onPoll: func() {
		if err := st.FinishMCPCallOp(t.Context(), "node-a", "sess-authz", "op-authz", db.MCPCallOpDone, raw); err != nil {
			t.Error(err)
		}
	}}
	res, err := New(WithPollInterval(time.Millisecond)).Do(t.Context(), polled, "node-a", req, func(context.Context) Outcome {
		t.Error("the retry ran a pending call")
		return Done(proto.TextResult("duplicate", false))
	})
	wantReceiptText(t, res, err, "old slot's result")
}

// polledStore runs onPoll before the first read of a receipt a caller waits for.
type polledStore struct {
	Store
	once   sync.Once
	onPoll func()
}

func (p *polledStore) MCPCallOp(ctx context.Context, machineID, sessionID, opID string) (*db.MCPCallOp, error) {
	p.once.Do(p.onPoll)
	return p.Store.MCPCallOp(ctx, machineID, sessionID, opID)
}

// The executor lets go of the op_id while a retry waits, and a caller of another context claims it first.
func TestWaitingRetryRefusesAReceiptReclaimedByAnotherContext(t *testing.T) {
	st := NewMemStore(nil, 0)
	claim := func(req Request) {
		id := identityOf("node-a", req)
		if _, claimed, err := st.BeginMCPCallOp(t.Context(), db.MCPCallOp{MachineID: "node-a", SessionID: "sess-authz",
			OpID: "op-authz", Digest: id.digest, AuthzDigest: id.authz}); err != nil || !claimed {
			t.Errorf("claim = %v, %v", claimed, err)
		}
	}
	claim(originReq(t, "inbox"))
	polled := &polledStore{Store: st, onPoll: func() {
		if err := st.ForgetMCPCallOp(t.Context(), "node-a", "sess-authz", "op-authz"); err != nil {
			t.Error(err)
		}
		claim(originReq(t, "user"))
	}}
	res, err := New(WithPollInterval(time.Millisecond)).Do(t.Context(), polled, "node-a", originReq(t, "inbox"), func(context.Context) Outcome {
		t.Error("the retry ran another caller's call")
		return Done(proto.TextResult("duplicate", false))
	})
	wantReceiptConflict(t, res, err)
}

func TestReceiptOfAnotherAuthzVersionIsMatchedOnDigestAlone(t *testing.T) {
	id := identityOf("node-a", originReq(t, "inbox"))
	for stored, want := range map[string]bool{
		"":                         true,
		"v2:" + id.authz[3:]:       true,
		"v10:0000":                 true,
		id.authz:                   true,
		authzDigestVersion:         false,
		authzDigestVersion + "000": false,
	} {
		if got := id.owns(&db.MCPCallOp{Digest: id.digest, AuthzDigest: stored}); got != want {
			t.Errorf("stored %q: owns = %v, want %v", stored, got, want)
		}
		if id.owns(&db.MCPCallOp{Digest: "other", AuthzDigest: stored}) {
			t.Errorf("stored %q: another request's receipt was accepted", stored)
		}
	}
}

// What the node sends for one call before and after a restart (sessionops TestMCPCallOriginAcrossNodeRestart): inbox and
// aside are attested again, and a conversation the owner started loses its "user".
func TestRetryAfterRestartKeepsItsReceipt(t *testing.T) {
	for _, tc := range []struct{ before, after string }{{"inbox", "inbox"}, {"aside", "aside"}, {"user", ""}, {"", "user"}} {
		t.Run(tc.before+" then "+tc.after, func(t *testing.T) {
			st := NewMemStore(nil, 0)
			res, err := New().Do(t.Context(), st, "node-a", originReq(t, tc.before), func(context.Context) Outcome {
				return Done(proto.TextResult("sent", false))
			})
			wantReceiptText(t, res, err, "sent")
			res, err = New().Do(t.Context(), st, "node-a", originReq(t, tc.after), func(context.Context) Outcome {
				t.Error("the retry ran the call again")
				return Done(proto.TextResult("sent twice", false))
			})
			wantReceiptText(t, res, err, "sent")
		})
	}
}

func TestAuthzDigestIgnoresWhatMayChangeBetweenTries(t *testing.T) {
	first := decodeAuthzReq(t, `{"name":"meeting_list","session_id":"s","assistant":true,"op_id":"op","origin":"inbox"}`)
	retry := decodeAuthzReq(t, `{"name":"meeting_list","session_id":"s","assistant":true,"op_id":"op","origin":"inbox",`+
		`"session_profile":"router","router_start_op_id":"start-1","caller_cwd":"/work","call_id":"2","wait_updates":true,`+
		`"client_schema_hash":"abc","via":"fold"}`)
	if identityOf("node-a", first) != identityOf("node-a", retry) {
		t.Fatal("a retry over a new connection no longer matches its receipt")
	}
	// An attestation that does not count for this call (VerifiedSecretStoreCaller) is no other context.
	stray := decodeAuthzReq(t, `{"name":"meeting_list","session_id":"s","assistant":true,"op_id":"op","origin":"inbox",`+
		`"verified_secret_store_caller":true}`)
	if authzDigest(first) != authzDigest(stray) {
		t.Fatal("an attestation out of scope changed the digest")
	}
}
