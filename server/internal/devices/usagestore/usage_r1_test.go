package usagestore

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/usagemeter"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestUsageReplayShardBoundaries(t *testing.T) {
	a := devicewire.UsageOwner{DirectionID: "a", Role: devicewire.UsageWorker}
	manual := devicewire.UsageOwner{DirectionID: devicewire.UsageUnassigned, Role: devicewire.UsageManual}
	unknown := devicewire.UsageOwner{DirectionID: devicewire.UsageUnassigned, Role: devicewire.UsageUnknown}
	lookup := func(_ wireids.MachineID, sid wireids.SessionID, _ int64) devicewire.UsageOwner {
		if sid == "cli" {
			return manual
		}
		if sid == "missing" {
			return unknown
		}
		return a
	}
	counts := func(n int64) proto.UsageCounts { return proto.UsageCounts(replayTokens(n)) }
	locked := replayPart(unknown, 2)
	locked.Locked = true
	mixedUnknown := replayPart(unknown, 4)
	mixedUnknown.Locked, mixedUnknown.Mixed = true, true
	mixedA := replayPart(a, 6)
	mixedA.Mixed = true
	for _, tc := range []struct {
		name           string
		old            usageCredit
		total          int64
		shards         map[wireids.SessionID]proto.UsageCounts
		incoming, want []devicewire.UsageAllocation
	}{
		{name: "nonzero empty session fails closed", old: usageCredit{total: replayTokens(10), parts: []devicewire.UsageAllocation{replayPart(a, 10)}, shards: map[wireids.SessionID]devicewire.UsageTokens{"s": replayTokens(10)}}, total: 12, shards: map[wireids.SessionID]proto.UsageCounts{"s": counts(10), "": counts(2)}, want: []devicewire.UsageAllocation{replayPart(a, 10), locked}},
		{name: "missing parts backfill and mixed unknown lock", old: usageCredit{total: replayTokens(10)}, total: 10, shards: map[wireids.SessionID]proto.UsageCounts{"s": counts(6), "missing": counts(4)}, want: []devicewire.UsageAllocation{mixedUnknown, mixedA}},
		{name: "missing parts backfill ignores zero-token shards", old: usageCredit{total: replayTokens(10)}, total: 10, shards: map[wireids.SessionID]proto.UsageCounts{"missing": counts(10), "idle": {}, "": {}}, want: []devicewire.UsageAllocation{replayPart(unknown, 10)}},
		{name: "single session late filing", old: usageCredit{total: replayTokens(10), parts: []devicewire.UsageAllocation{replayPart(unknown, 10)}, shards: map[wireids.SessionID]devicewire.UsageTokens{"s": replayTokens(10)}}, total: 12, shards: map[wireids.SessionID]proto.UsageCounts{"s": counts(12)}, want: []devicewire.UsageAllocation{replayPart(a, 12)}},
		{name: "single session late filing ignores zero-token shards", old: usageCredit{total: replayTokens(10), parts: []devicewire.UsageAllocation{replayPart(unknown, 10)}, shards: map[wireids.SessionID]devicewire.UsageTokens{"s": replayTokens(10)}}, total: 12, shards: map[wireids.SessionID]proto.UsageCounts{"s": counts(12), "idle": {}, "": {}}, want: []devicewire.UsageAllocation{replayPart(a, 12)}},
		{name: "legacy fallback retains manual", old: usageCredit{total: replayTokens(10), parts: []devicewire.UsageAllocation{replayPart(manual, 10)}}, total: 12, incoming: []devicewire.UsageAllocation{replayPart(a, 12)}, want: []devicewire.UsageAllocation{replayPart(manual, 10), replayPart(a, 2)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.old.reconcileWithShards("box", 60, replayTokens(tc.total), tc.incoming, tc.shards, lookup, false)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestUsageReplayDeferredAndConcurrentPostgres(t *testing.T) {
	d, exec := openUsageStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Minute)
	a := devicewire.UsageOwner{DirectionID: "a", Role: devicewire.UsageWorker}
	b := devicewire.UsageOwner{DirectionID: "b", Role: devicewire.UsageWorker}
	lookup := func(_ wireids.MachineID, sid wireids.SessionID, _ int64) devicewire.UsageOwner {
		if sid == "s1" {
			return a
		}
		return b
	}
	rawLookup := func(_, sid string, minute int64) devicewire.UsageOwner {
		return lookup("box", wireids.SessionID(sid), minute)
	}
	write := func(x, y int64) UsageWrite {
		total := replayTokens(x + y)
		bucket := proto.UsageBucket{Minute: now.Unix(), Agent: "claude", Model: "model", Dir: "/repo/shared", Input: total.Input, Output: total.Output, CacheRead: total.CacheRead, CacheWrite: total.CacheWrite, Requests: total.Requests}
		rawShards := map[string]proto.UsageCounts{"s1": proto.UsageCounts(replayTokens(x)), "s2": proto.UsageCounts(replayTokens(y))}
		shards := map[wireids.SessionID]proto.UsageCounts{"s1": proto.UsageCounts(replayTokens(x)), "s2": proto.UsageCounts(replayTokens(y))}
		return UsageWrite{Machine: "box", Buckets: []proto.UsageBucket{bucket}, SessionShards: []map[wireids.SessionID]proto.UsageCounts{shards}, OwnerLookup: lookup, Directions: [][]devicewire.UsageAllocation{usagemeter.Allocate("box", bucket, rawShards, rawLookup)}}
	}
	put := func(w UsageWrite) error {
		rejected, err := d.PutUsages(ctx, []UsageWrite{w})
		if err != nil {
			return err
		}
		if len(rejected) > 0 {
			return fmt.Errorf("rejected: %v", rejected)
		}
		return nil
	}
	check := func(x, y int64) {
		t.Helper()
		rows, err := d.UsageDirectionSpans(ctx, now.Add(-time.Minute), now.Add(time.Minute))
		if err != nil || len(rows) != 1 || rows[0].Total != replayTokens(x+y) {
			t.Fatalf("totals: %+v %v", rows, err)
		}
		got := map[devicewire.UsageOwner]devicewire.UsageTokens{}
		for _, p := range rows[0].Parts {
			got[p.UsageOwner] = p.UsageTokens
		}
		if len(got) != 2 || got[a] != replayTokens(x) || got[b] != replayTokens(y) {
			t.Fatalf("parts: %+v", got)
		}
	}
	if err := put(write(6, 4)); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int64{1, 2} {
		failed := write(6+n, 4+n)
		failed.OwnerLookup, failed.Directions, failed.DeferOwnership = nil, nil, true
		if err := put(failed); err != nil {
			t.Fatal(err)
		}
		var shardTotal int64
		if err := exec.QueryRow(ctx, `SELECT sum(input) FROM usage_session_shards WHERE machine_id='box'`).Scan(&shardTotal); err != nil || shardTotal != 10 {
			t.Fatalf("failed lookup advanced checkpoint: %d %v", shardTotal, err)
		}
	}
	// Recovery with unchanged counters must assign the outage growth exactly once.
	if err := put(write(8, 6)); err != nil {
		t.Fatal(err)
	}
	check(8, 6)
	for _, n := range []int64{9, 10, 11} {
		var wg sync.WaitGroup
		errs := make(chan error, 6)
		for range 6 {
			wg.Add(1)
			go func() { defer wg.Done(); errs <- put(write(n, n-2)) }()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		check(n, n-2)
	}
	// Overwriting one key with a new session set removes old sibling rows.
	replacement := write(20, 0)
	delete(replacement.SessionShards[0], "s2")
	replacement.SessionShards[0]["s3"] = replacement.SessionShards[0]["s1"]
	delete(replacement.SessionShards[0], "s1")
	if err := put(replacement); err != nil {
		t.Fatal(err)
	}
	var ids []string
	rows, err := exec.Query(ctx, `SELECT session_id FROM usage_session_shards WHERE machine_id='box' ORDER BY session_id`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(ids, []string{"s3"}) {
		t.Fatalf("stale shards: %v %v", ids, err)
	}
}
