package usagestore

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Deliberately use different weights for all five counters.
func replayTokens(n int64) devicewire.UsageTokens {
	return devicewire.UsageTokens{Input: n, CacheWrite: 2 * n, CacheRead: 3 * n, Output: 4 * n, Requests: int(5 * n)}
}

func replayPart(owner devicewire.UsageOwner, n int64) devicewire.UsageAllocation {
	return devicewire.UsageAllocation{UsageOwner: owner, UsageTokens: replayTokens(n)}
}

func TestUsageReplayKeepsCredits(t *testing.T) {
	a := devicewire.UsageOwner{DirectionID: "a", Role: devicewire.UsageLeader}
	b := devicewire.UsageOwner{DirectionID: "b", Role: devicewire.UsageWorker}
	unknown := devicewire.UsageOwner{DirectionID: devicewire.UsageUnassigned, Role: devicewire.UsageUnknown}
	locked := func(n int64) devicewire.UsageAllocation {
		p := replayPart(unknown, n)
		p.Locked = true
		return p
	}
	type parts = []devicewire.UsageAllocation
	mixed := replayPart(b, 12)
	mixed.Mixed = true
	for _, tc := range []struct {
		name              string
		before, after     int64
		old, report, want parts
	}{
		{"filing changed", 10, 10, parts{replayPart(a, 10)}, parts{replayPart(b, 10)}, parts{replayPart(a, 10)}},
		{"late filing", 10, 10, parts{replayPart(unknown, 10)}, parts{replayPart(b, 10)}, parts{replayPart(b, 10)}},
		{"late evidence", 10, 10, nil, parts{replayPart(a, 10)}, parts{replayPart(a, 10)}},
		{"new owner gets only growth", 10, 12, parts{replayPart(a, 10)}, parts{replayPart(b, 12)}, parts{replayPart(a, 10), replayPart(b, 2)}},
		{"same owner gets growth", 10, 12, parts{replayPart(a, 10)}, parts{replayPart(a, 12)}, parts{replayPart(a, 12)}},
		{"legacy growth stays unsplit", 10, 12, parts{replayPart(a, 10)}, nil, parts{replayPart(a, 10)}},
		{"mixed owners without shards fail closed", 10, 12, parts{replayPart(a, 10)}, parts{replayPart(a, 6), replayPart(b, 6)}, parts{replayPart(a, 10), locked(2)}},
		{"mixed sessions same owner without shards fail closed", 10, 12, parts{replayPart(a, 10)}, parts{mixed}, parts{replayPart(a, 10), locked(2)}},
		{"locked balance", 12, 13, parts{replayPart(a, 10), locked(2)}, parts{replayPart(b, 13)}, parts{replayPart(a, 10), locked(2), replayPart(b, 1)}},
		{"smaller residual", 12, 11, parts{replayPart(a, 10), locked(2)}, parts{replayPart(b, 11)}, parts{replayPart(a, 10), locked(1)}},
		{"claims no longer fit", 12, 9, parts{replayPart(a, 10), replayPart(b, 2)}, parts{replayPart(b, 9)}, parts{locked(9)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			total := replayTokens(tc.after)
			old := usageCredit{total: replayTokens(tc.before), parts: tc.old}
			got := old.reconcile(total, tc.report, false)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			again := usageCredit{total: total, parts: got}.reconcile(total, tc.report, false)
			if !slices.Equal(again, got) {
				t.Fatalf("second replay changed %+v to %+v", got, again)
			}
		})
	}
	// Losing even one count of any kind invalidates an otherwise larger report.
	for _, reduce := range []func(*devicewire.UsageTokens){
		func(v *devicewire.UsageTokens) { v.Input-- },
		func(v *devicewire.UsageTokens) { v.CacheWrite-- },
		func(v *devicewire.UsageTokens) { v.CacheRead-- },
		func(v *devicewire.UsageTokens) { v.Output-- },
		func(v *devicewire.UsageTokens) { v.Requests-- },
	} {
		total := replayTokens(10)
		reduce(&total)
		old := usageCredit{total: replayTokens(10), parts: parts{replayPart(a, 10)}}
		got := old.reconcile(total, parts{{UsageOwner: b, UsageTokens: total}}, false)
		if len(got) != 1 || !got[0].Locked || got[0].UsageOwner != unknown || got[0].UsageTokens != total {
			t.Fatalf("unsafe correction of %+v: %+v", total, got)
		}
	}
}

// Observe PostgreSQL's wait graph, rather than assuming a goroutine reached a lock based on elapsed time.
func waitForBlockedWriter(t *testing.T, ctx context.Context, q db.Querier, holder uint32, done <-chan error) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		var blocked bool
		if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database() AND $1::int=ANY(pg_blocking_pids(pid)))`, int32(holder)).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("writer finished before lock release: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
}

// Keep the first insert uncommitted until PostgreSQL reports a blocked
// second writer. Locking only existing rows lets both writers read an
// empty snapshot, then the second upsert replaces the first claim.
func overlapUsageReports(t *testing.T, d *Store, exec db.SQLHandle, first, second UsageWrite) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	if err := exec.Transaction(ctx, func(tx pgx.Tx) error {
		prior, err := usageSnapshots(ctx, tx, []UsageWrite{first})
		if err != nil {
			return err
		}
		batch := &pgx.Batch{}
		queueUsage(batch, first, prior[first.Machine])
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		go func() {
			_, err := d.PutUsages(ctx, []UsageWrite{second})
			done <- err
		}()
		waitForBlockedWriter(t, ctx, exec, tx.Conn().PgConn().PID(), done)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestUsageReplayPostgres(t *testing.T) {
	d, exec := openUsageStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Minute)
	a := devicewire.UsageOwner{DirectionID: "a", Role: devicewire.UsageLeader}
	b := devicewire.UsageOwner{DirectionID: "b", Role: devicewire.UsageWorker}
	report := func(owner devicewire.UsageOwner, n int64) UsageWrite {
		v := replayTokens(n)
		bucket := proto.UsageBucket{Minute: now.Unix(), Agent: "claude", Model: "raw", Dir: "~/app",
			Input: v.Input, CacheWrite: v.CacheWrite, CacheRead: v.CacheRead, Output: v.Output, Requests: v.Requests}
		return UsageWrite{Machine: "box", Buckets: []proto.UsageBucket{bucket}, ReplaceFrom: now,
			Directions: [][]devicewire.UsageAllocation{{replayPart(owner, n)}}}
	}
	write := func(ws ...UsageWrite) {
		t.Helper()
		if rejected, err := d.PutUsages(ctx, ws); err != nil || rejected != nil {
			t.Fatalf("write failed: %v, %v", rejected, err)
		}
	}
	check := func(want int64, parts ...devicewire.UsageAllocation) {
		t.Helper()
		rows, err := d.UsageDirectionSpans(ctx, now, now.Add(time.Minute))
		if err != nil || len(rows) != 1 || rows[0].Total != replayTokens(want) || !slices.Equal(rows[0].Parts, parts) {
			t.Fatalf("got %+v, %v, want %d %+v", rows, err, want, parts)
		}
	}
	overlapUsageReports(t, d, exec, report(a, 10), report(b, 11))
	check(11, replayPart(a, 10), replayPart(b, 1))

	// In-batch writes and retries must see their predecessors. Both
	// endpoints of the time range matter, including the full scan cutoff.
	before, after := report(b, 1), report(b, 2)
	before.ReplaceFrom, after.ReplaceFrom = time.Time{}, time.Time{}
	before.Buckets[0].Minute -= 60
	after.Buckets[0].Minute += 60
	write(before, report(b, 12), report(a, 12), after)
	check(12, replayPart(a, 10), replayPart(b, 2))
	write(report(b, 12))
	check(12, replayPart(a, 10), replayPart(b, 2))
	rows, err := d.UsageDirectionSpans(ctx, now.Add(-time.Minute), now)
	if err != nil || len(rows) != 1 || rows[0].Total != replayTokens(1) {
		t.Fatalf("outside the replaced range: %+v %v", rows, err)
	}

	// Full and partial writes race to correct the same balance. The existing
	// credits must survive and the two competing owners can claim it only once.
	growth := report(b, 15)
	growth.Directions = nil
	write(growth)
	start := make(chan struct{})
	done := make(chan error, 8)
	for i := range cap(done) {
		w := report(a, 15)
		if i%2 == 0 {
			w = report(b, 15)
			w.ReplaceFrom = time.Time{}
		}
		go func() {
			<-start
			_, err := d.PutUsages(ctx, []UsageWrite{w})
			done <- err
		}()
	}
	close(start)
	for range cap(done) {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	rows, err = d.UsageDirectionSpans(ctx, now, now.Add(time.Minute))
	if err != nil || len(rows) != 1 || len(rows[0].Parts) != 2 {
		t.Fatalf("concurrent replay: %+v %v", rows, err)
	}
	winner := rows[0].Parts[0].Input
	if winner != 10 && winner != 13 {
		t.Fatalf("split a single claim: %+v", rows)
	}
	write(report(a, 15), report(b, 15))
	check(15, replayPart(a, winner), replayPart(b, 15-winner))

	// A renamed bucket is counted once but cannot inherit today's owner.
	moved := report(b, 15)
	moved.Buckets[0].Dir = "~/moved"
	write(moved)
	write(moved)
	check(15, replayPart(devicewire.UsageOwner{DirectionID: devicewire.UsageUnassigned, Role: devicewire.UsageUnknown}, 15))
}

func TestUsageReplayShardAttribution(t *testing.T) {
	a := devicewire.UsageOwner{DirectionID: "dir-a", Role: devicewire.UsageWorker}
	b := devicewire.UsageOwner{DirectionID: "dir-b", Role: devicewire.UsageWorker}
	manual := devicewire.UsageOwner{DirectionID: devicewire.UsageUnassigned, Role: devicewire.UsageManual}
	unknown := devicewire.UsageOwner{DirectionID: devicewire.UsageUnassigned, Role: devicewire.UsageUnknown}
	locked := func(n int64) devicewire.UsageAllocation {
		p := replayPart(unknown, n)
		p.Locked = true
		return p
	}
	counts := func(n int64) proto.UsageCounts { return proto.UsageCounts(replayTokens(n)) }
	owners := map[wireids.SessionID]devicewire.UsageOwner{
		"s1":     a,
		"s2":     b,
		"s3":     a,
		"cli":    manual,
		"orphan": unknown,
	}
	lookup := func(machine wireids.MachineID, session wireids.SessionID, minute int64) devicewire.UsageOwner {
		return owners[session]
	}
	const minute int64 = 1700000040

	t.Run("shared directory concurrent workers attribute deltas cleanly", func(t *testing.T) {
		old := usageCredit{
			total:  replayTokens(10),
			parts:  []devicewire.UsageAllocation{replayPart(a, 6), replayPart(b, 4)},
			shards: map[wireids.SessionID]devicewire.UsageTokens{"s1": replayTokens(6), "s2": replayTokens(4)},
		}
		nextShards := map[wireids.SessionID]proto.UsageCounts{"s1": counts(9), "s2": counts(7)}
		got := old.reconcileWithShards("box", minute, replayTokens(16), nil, nextShards, lookup, false)
		want := []devicewire.UsageAllocation{replayPart(a, 9), replayPart(b, 7)}
		if !slices.Equal(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
		// Replaying identical counts after a filing change preserves credited allocations.
		owners["s1"] = b
		defer func() { owners["s1"] = a }()
		again := usageCredit{total: replayTokens(16), parts: got, shards: usageShardTokens(nextShards)}.
			reconcileWithShards("box", minute, replayTokens(16), nil, nextShards, lookup, false)
		if !slices.Equal(again, want) {
			t.Fatalf("replay moved credited tokens: got %+v, want %+v", again, want)
		}
		// New growth on the re-filed session goes to the new owner while old credits stay put.
		grownShards := map[wireids.SessionID]proto.UsageCounts{"s1": counts(11), "s2": counts(7)}
		grown := usageCredit{total: replayTokens(16), parts: got, shards: usageShardTokens(nextShards)}.
			reconcileWithShards("box", minute, replayTokens(18), nil, grownShards, lookup, false)
		wantGrown := []devicewire.UsageAllocation{replayPart(a, 9), replayPart(b, 9)}
		if !slices.Equal(grown, wantGrown) {
			t.Fatalf("re-filed delta: got %+v, want %+v", grown, wantGrown)
		}
	})

	t.Run("mixed sessions same owner no longer lock", func(t *testing.T) {
		old := usageCredit{
			total:  replayTokens(10),
			parts:  []devicewire.UsageAllocation{replayPart(a, 10)},
			shards: map[wireids.SessionID]devicewire.UsageTokens{"s1": replayTokens(6), "s3": replayTokens(4)},
		}
		nextShards := map[wireids.SessionID]proto.UsageCounts{"s1": counts(8), "s3": counts(7)}
		got := old.reconcileWithShards("box", minute, replayTokens(15), nil, nextShards, lookup, false)
		want := []devicewire.UsageAllocation{replayPart(a, 15)}
		if !slices.Equal(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("manual and unknown stay separate alongside workers", func(t *testing.T) {
		old := usageCredit{
			total:  replayTokens(10),
			parts:  []devicewire.UsageAllocation{replayPart(a, 6), replayPart(manual, 4)},
			shards: map[wireids.SessionID]devicewire.UsageTokens{"s1": replayTokens(6), "cli": replayTokens(4)},
		}
		nextShards := map[wireids.SessionID]proto.UsageCounts{"s1": counts(9), "cli": counts(6), "orphan": counts(5)}
		got := old.reconcileWithShards("box", minute, replayTokens(20), nil, nextShards, lookup, false)
		want := []devicewire.UsageAllocation{replayPart(a, 9), replayPart(manual, 6), replayPart(unknown, 5)}
		if !slices.Equal(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("single session counter regression fails closed even when total grows", func(t *testing.T) {
		old := usageCredit{
			total:  replayTokens(10),
			parts:  []devicewire.UsageAllocation{replayPart(a, 6), replayPart(b, 4)},
			shards: map[wireids.SessionID]devicewire.UsageTokens{"s1": replayTokens(6), "s2": replayTokens(4)},
		}
		regressed := map[wireids.SessionID]proto.UsageCounts{"s1": counts(5), "s2": counts(8)}
		got := old.reconcileWithShards("box", minute, replayTokens(13), nil, regressed, lookup, false)
		want := []devicewire.UsageAllocation{replayPart(a, 6), replayPart(b, 4), locked(3)}
		if !slices.Equal(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("missing shard or non-conserving sum fails closed", func(t *testing.T) {
		old := usageCredit{
			total:  replayTokens(10),
			parts:  []devicewire.UsageAllocation{replayPart(a, 6), replayPart(b, 4)},
			shards: map[wireids.SessionID]devicewire.UsageTokens{"s1": replayTokens(6), "s2": replayTokens(4)},
		}
		missing := map[wireids.SessionID]proto.UsageCounts{"s1": counts(12)}
		got := old.reconcileWithShards("box", minute, replayTokens(12), nil, missing, lookup, false)
		want := []devicewire.UsageAllocation{replayPart(a, 6), replayPart(b, 4), locked(2)}
		if !slices.Equal(got, want) {
			t.Fatalf("missing shard: got %+v, want %+v", got, want)
		}
		badSum := map[wireids.SessionID]proto.UsageCounts{"s1": counts(7), "s2": counts(4)}
		got = old.reconcileWithShards("box", minute, replayTokens(12), nil, badSum, lookup, false)
		if !slices.Equal(got, want) {
			t.Fatalf("non-conserving sum: got %+v, want %+v", got, want)
		}
	})
}

func TestUsageReplayShardsPostgres(t *testing.T) {
	d, _ := openUsageStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Hour).Add(-20 * time.Minute)
	a := devicewire.UsageOwner{DirectionID: "dir-alpha", Role: devicewire.UsageWorker}
	b := devicewire.UsageOwner{DirectionID: "dir-beta", Role: devicewire.UsageWorker}
	manual := devicewire.UsageOwner{DirectionID: devicewire.UsageUnassigned, Role: devicewire.UsageManual}
	unknown := devicewire.UsageOwner{DirectionID: devicewire.UsageUnassigned, Role: devicewire.UsageUnknown}
	owners := map[wireids.SessionID]devicewire.UsageOwner{
		"worker-a": a,
		"worker-b": b,
		"cli-user": manual,
		"orphan-p": unknown,
	}
	lookup := func(machine wireids.MachineID, session wireids.SessionID, minute int64) devicewire.UsageOwner {
		if machine != "box" {
			t.Fatalf("unexpected machine %q", machine)
		}
		return owners[session]
	}
	buildWrite := func(shards map[wireids.SessionID]int64, full bool) UsageWrite {
		var total devicewire.UsageTokens
		sc := make(map[wireids.SessionID]proto.UsageCounts, len(shards))
		byOwner := map[devicewire.UsageOwner]int{}
		var parts []devicewire.UsageAllocation
		for sid, n := range shards {
			tok := replayTokens(n)
			total.Input += tok.Input
			total.CacheWrite += tok.CacheWrite
			total.CacheRead += tok.CacheRead
			total.Output += tok.Output
			total.Requests += tok.Requests
			sc[sid] = proto.UsageCounts(tok)
			o := lookup("box", sid, now.Unix())
			idx, ok := byOwner[o]
			if !ok {
				idx = len(parts)
				byOwner[o] = idx
				parts = append(parts, devicewire.UsageAllocation{UsageOwner: o, Mixed: len(shards) > 1})
			}
			parts[idx].Input += tok.Input
			parts[idx].CacheWrite += tok.CacheWrite
			parts[idx].CacheRead += tok.CacheRead
			parts[idx].Output += tok.Output
			parts[idx].Requests += tok.Requests
		}
		w := UsageWrite{
			Machine: "box",
			Buckets: []proto.UsageBucket{{
				Minute: now.Unix(), Agent: "claude", Model: "model-x", Launcher: "default", Dir: "~/shared-repo",
				Input: total.Input, CacheWrite: total.CacheWrite, CacheRead: total.CacheRead, Output: total.Output, Requests: total.Requests,
			}},
			Directions:    [][]devicewire.UsageAllocation{parts},
			SessionShards: []map[wireids.SessionID]proto.UsageCounts{sc},
			OwnerLookup:   lookup,
		}
		if full {
			w.ReplaceFrom = now
		}
		return w
	}
	put := func(shards map[wireids.SessionID]int64, full bool) {
		t.Helper()
		if rejected, err := d.PutUsages(ctx, []UsageWrite{buildWrite(shards, full)}); err != nil || rejected != nil {
			t.Fatalf("PutUsages: rejected=%v err=%v", rejected, err)
		}
	}
	assertParts := func(wantTotal int64, want map[devicewire.UsageOwner]int64) {
		t.Helper()
		rows, err := d.UsageDirectionSpans(ctx, now.Add(-time.Hour), now.Add(time.Hour))
		if err != nil || len(rows) != 1 || rows[0].Total != replayTokens(wantTotal) {
			t.Fatalf("spans: rows=%+v err=%v wantTotal=%d", rows, err, wantTotal)
		}
		got := map[devicewire.UsageOwner]devicewire.UsageTokens{}
		var sum devicewire.UsageTokens
		for _, p := range rows[0].Parts {
			got[p.UsageOwner] = p.UsageTokens
			sum.Input += p.Input
			sum.CacheWrite += p.CacheWrite
			sum.CacheRead += p.CacheRead
			sum.Output += p.Output
			sum.Requests += p.Requests
		}
		if sum != replayTokens(wantTotal) {
			t.Fatalf("token conservation violated: sum=%+v want=%+v parts=%+v", sum, replayTokens(wantTotal), rows[0].Parts)
		}
		if len(got) != len(want) {
			t.Fatalf("owner count = %d, want %d: %+v", len(got), len(want), got)
		}
		for o, n := range want {
			if got[o] != replayTokens(n) {
				t.Fatalf("owner %+v = %+v, want %+v", o, got[o], replayTokens(n))
			}
		}
	}

	// Report 1: two concurrent workers + manual CLI session in the same shared repo.
	put(map[wireids.SessionID]int64{"worker-a": 4, "worker-b": 5, "cli-user": 3}, false)
	assertParts(12, map[devicewire.UsageOwner]int64{a: 4, b: 5, manual: 3})

	// Report 2: all three grow and an unlinked Persona session joins the same shared repo.
	put(map[wireids.SessionID]int64{"worker-a": 10, "worker-b": 9, "cli-user": 5, "orphan-p": 2}, false)
	assertParts(26, map[devicewire.UsageOwner]int64{a: 10, b: 9, manual: 5, unknown: 2})

	// Report 3: full-window replay after filing change keeps credited totals immutable.
	owners["worker-a"] = b
	put(map[wireids.SessionID]int64{"worker-a": 10, "worker-b": 9, "cli-user": 5, "orphan-p": 2}, true)
	assertParts(26, map[devicewire.UsageOwner]int64{a: 10, b: 9, manual: 5, unknown: 2})
	owners["worker-a"] = a

	// Rollup to 10-minute and 1-hour tiers preserves manual vs unknown role separation.
	if _, err := d.RollupUsage(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	assertParts(26, map[devicewire.UsageOwner]int64{a: 10, b: 9, manual: 5, unknown: 2})
	if _, err := d.RollupUsageHours(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	assertParts(26, map[devicewire.UsageOwner]int64{a: 10, b: 9, manual: 5, unknown: 2})
}
