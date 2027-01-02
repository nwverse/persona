package pgstore_test

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraph/pgstore"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openStore(t testing.TB) *pgstore.Store {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(context.Background(), url, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	return pgstore.NewFromDB(d)
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0).UTC()
	a := nodegraphwire.NewNodeID("task", "", "a")
	b := nodegraphwire.NewNodeID("task", "", "b")
	conn := nodegraphwire.Connection{ID: "e1", Src: a, Dst: b, Kind: "lease"}
	claim := nodegraphwire.Claim{SignalID: "sig1", Generation: 1}

	for _, tc := range []struct {
		name  string
		store *pgstore.Store
	}{
		{"nil_store", nil},
		{"zero_store", &pgstore.Store{}},
		{"nil_exec", pgstore.New(nil)},
		{"nil_db", pgstore.NewFromDB(nil)},
		{"detached_db", pgstore.NewFromDB(&db.DB{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.store.GetGraphNode(ctx, a); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("GetGraphNode() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.ListGraphNodes(ctx, nodegraphwire.NodeFilter{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ListGraphNodes() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.UpsertGraphNode(ctx, nodegraphwire.Node{ID: a}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("UpsertGraphNode() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.ListGraphConnections(ctx, nodegraphwire.ConnFilter{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ListGraphConnections() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.PutGraphConnection(ctx, conn); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("PutGraphConnection() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.RemoveGraphConnection(ctx, conn.ID); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("RemoveGraphConnection() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.RemoveGraphConnections(ctx, nodegraphwire.ConnFilter{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("RemoveGraphConnections() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.GraphGrantEdges(ctx, []nodegraphwire.ConnectionID{conn.ID}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("GraphGrantEdges() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.CommitGraph(ctx, nodegraphwire.CommitRequest{PutNodes: []nodegraphwire.Node{{ID: a}}}, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("CommitGraph() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.ClaimDueSignals(ctx, nil, "worker", 1, time.Minute, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ClaimDueSignals() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.RetrySignalAfter(ctx, claim, time.Second, "retry", now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("RetrySignalAfter() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.store.DiscardSignal(ctx, claim, nodegraphwire.SignalDead, "dead", now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("DiscardSignal() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.ListGraphSignals(ctx, nodegraphwire.SignalFilter{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ListGraphSignals() err = %v, want ErrNilExecutor", err)
			}
		})
	}
}

func TestPostgresNodeGraphCRUDCommitAndSignals(t *testing.T) {
	st := openStore(t)
	start := time.Unix(1700000000, 0).UTC()
	clk := clocktest.NewFake(start)
	k := nodegraph.NewStoreAdapterWithClock(st, clk)
	ctx := t.Context()

	a := nodegraphwire.NewNodeID("task", "", "a")
	b := nodegraphwire.NewNodeID("task", "", "b")
	c := nodegraphwire.NewNodeID("task", "", "c")
	edge := nodegraph.Connection{ID: "lease", Src: a, Dst: b, Kind: "lease"}
	sig := nodegraph.Signal{Kind: "retry_due", Dst: a, IdempotencyKey: "retry-a"}

	// Initial CRUD + serializable compare-and-swap commit.
	first, err := k.Commit(ctx, nodegraph.CommitRequest{
		CheckNodes: []nodegraph.NodeCheck{{ID: a}},
		PutNodes:   []nodegraph.Node{{ID: a, Labels: map[string]string{"env": "test"}}},
		PutEdges:   []nodegraph.Connection{edge},
	})
	if err != nil {
		t.Fatalf("initial commit: %v", err)
	}
	if len(first.Nodes) != 1 || first.Nodes[0].ExpectedRevision == nil || len(first.Edges) != 1 {
		t.Fatalf("initial receipt = %+v", first)
	}

	gotNode, err := k.GetNode(ctx, a)
	if err != nil || gotNode == nil || gotNode.Labels["env"] != "test" {
		t.Fatalf("GetNode(a) = %+v, %v", gotNode, err)
	}
	nodes, err := k.ListNodes(ctx, nodegraph.NodeFilter{Kind: "task", Labels: map[string]string{"env": "test"}})
	if err != nil || len(nodes) != 1 || nodes[0].ID != a {
		t.Fatalf("ListNodes = %+v, %v", nodes, err)
	}

	// Concurrent writers against the same node revision: exactly one wins, one gets ErrConflict.
	startWriters := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-startWriters
			_, err := k.Commit(ctx, nodegraph.CommitRequest{
				CheckNodes: first.Nodes,
				PutNodes:   []nodegraph.Node{{ID: a}},
			})
			results <- err
		}()
	}
	close(startWriters)
	x, y := <-results, <-results
	if !((x == nil && errors.Is(y, nodegraph.ErrConflict)) || (y == nil && errors.Is(x, nodegraph.ErrConflict))) {
		t.Fatalf("concurrent writers = %v, %v", x, y)
	}

	// BumpEpoch + stale epoch fencing + removal.
	check := first.Edges[0]
	check.ID = ""
	bumped, err := k.Commit(ctx, nodegraph.CommitRequest{
		CheckEdges: []nodegraph.EdgeCheck{check},
		BumpEpoch:  []nodegraph.ConnectionID{edge.ID},
	})
	if err != nil || len(bumped.Edges) != 1 || bumped.Edges[0].ExpectedEpoch == nil || *bumped.Edges[0].ExpectedEpoch != 1 {
		t.Fatalf("bumped = %+v, %v", bumped, err)
	}
	check.ExpectedRevision = nil
	if _, err := k.Commit(ctx, nodegraph.CommitRequest{
		CheckEdges:  []nodegraph.EdgeCheck{check},
		RemoveEdges: []nodegraph.ConnectionID{edge.ID},
	}); !errors.Is(err, nodegraph.ErrFenced) {
		t.Fatalf("stale epoch = %v, want ErrFenced", err)
	}

	// Enqueue, concurrent exclusive claim, expiry redelivery, and ack.
	enq, err := k.Commit(ctx, nodegraph.CommitRequest{Signals: []nodegraph.Signal{sig, sig}})
	if err != nil || len(enq.Signals) != 2 || enq.Signals[0] != enq.Signals[1] {
		t.Fatalf("idempotent enqueue = %+v, %v", enq, err)
	}
	type claimResult struct {
		rows []nodegraph.Delivery
		err  error
	}
	startClaimers := make(chan struct{})
	claimResults := make(chan claimResult, 6)
	for worker := range cap(claimResults) {
		go func() {
			<-startClaimers
			owner := nodegraph.LeaseOwner("worker-" + strconv.Itoa(worker))
			rows, err := k.ClaimDue(ctx, nil, owner, 1, time.Minute)
			claimResults <- claimResult{rows, err}
		}()
	}
	close(startClaimers)
	var leased []nodegraph.Delivery
	for range cap(claimResults) {
		r := <-claimResults
		if r.err != nil {
			t.Fatal(r.err)
		}
		leased = append(leased, r.rows...)
	}
	if len(leased) != 1 || !leased[0].LeaseUntil.Equal(start.Add(time.Minute)) {
		t.Fatalf("concurrent claims = %+v", leased)
	}

	oldClaim := leased[0].Claim
	clk.Advance(time.Minute)
	if _, err := k.Commit(ctx, nodegraph.CommitRequest{Ack: &oldClaim}); !errors.Is(err, nodegraph.ErrInvalidClaim) {
		t.Fatalf("ack at expiry = %v, want ErrInvalidClaim", err)
	}
	reclaimed, err := k.ClaimDue(ctx, nil, "worker-fresh", 1, time.Minute)
	if err != nil || len(reclaimed) != 1 || reclaimed[0].Claim.Generation <= oldClaim.Generation {
		t.Fatalf("reclaim = %+v, %v", reclaimed, err)
	}
	if _, err := k.Commit(ctx, nodegraph.CommitRequest{Ack: &reclaimed[0].Claim, PutNodes: []nodegraph.Node{{ID: c}}}); err != nil {
		t.Fatalf("ack commit = %v", err)
	}
	sigs, err := k.ListSignals(ctx, nodegraph.SignalFilter{State: nodegraphwire.SignalDelivered})
	if err != nil || len(sigs) != 1 || sigs[0].ID != enq.Signals[0] {
		t.Fatalf("delivered signals = %+v, %v", sigs, err)
	}

	// RetryAfter + Discard lifecycle.
	sig2 := nodegraph.Signal{Kind: "retry_due", Dst: b, IdempotencyKey: "retry-b"}
	if _, err := k.Commit(ctx, nodegraph.CommitRequest{Signals: []nodegraph.Signal{sig2}}); err != nil {
		t.Fatalf("enqueue sig2: %v", err)
	}
	d2, err := k.ClaimDue(ctx, []nodegraph.SignalKind{"retry_due"}, "worker-2", 1, time.Minute)
	if err != nil || len(d2) != 1 {
		t.Fatalf("claim sig2 = %+v, %v", d2, err)
	}
	if err := k.RetryAfter(ctx, d2[0].Claim, 30*time.Second, "temporary"); err != nil {
		t.Fatalf("RetryAfter: %v", err)
	}
	clk.Advance(30 * time.Second)
	d2Retry, err := k.ClaimDue(ctx, []nodegraph.SignalKind{"retry_due"}, "worker-2", 1, time.Minute)
	if err != nil || len(d2Retry) != 1 {
		t.Fatalf("reclaim sig2 = %+v, %v", d2Retry, err)
	}
	if err := k.Discard(ctx, d2Retry[0].Claim, nodegraphwire.SignalCancelled, "cancelled"); err != nil {
		t.Fatalf("Discard: %v", err)
	}

	// Verify authority chain through GraphGrantEdges.
	grant := nodegraph.Connection{
		ID:    "grant-ab",
		Src:   a,
		Dst:   b,
		Kind:  "grant",
		Perms: []nodegraph.Perm{nodegraphwire.PermRead},
	}
	if _, err := k.PutConnection(ctx, grant); err != nil {
		t.Fatalf("PutConnection: %v", err)
	}
	decision, err := k.Verify(ctx, nodegraph.Authority{
		Principal: a,
		Target:    b,
		Action:    nodegraphwire.ActionRead,
		Perms:     []nodegraph.Perm{nodegraphwire.PermRead},
		Chain:     []nodegraph.GrantHop{{Edge: grant.ID}},
	})
	if err != nil || !decision.Allowed {
		t.Fatalf("Verify = %+v, %v", decision, err)
	}
	if err := k.RemoveConnection(ctx, grant.ID); err != nil {
		t.Fatalf("RemoveConnection: %v", err)
	}
	if err := k.RemoveConnections(ctx, nodegraph.ConnFilter{Src: &a}); err != nil {
		t.Fatalf("RemoveConnections: %v", err)
	}
	remaining, err := k.ListConnections(ctx, nodegraph.ConnFilter{IncludeExpired: true})
	if err != nil || len(remaining) != 0 {
		t.Fatalf("remaining connections = %+v, %v", remaining, err)
	}
}
