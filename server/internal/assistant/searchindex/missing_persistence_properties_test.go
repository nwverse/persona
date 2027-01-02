package searchindex

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestSearchMissingPersistenceStateMachineProperties verifies the missing-transcript persistence lifecycle across
// restarts, Rev/UpdatedAt (including Rev==0 and version 0) transitions, DB cursor mutations (including empty cursor
// ("", 0)), Drop/ConversationDeleted/searchGoneAfter pruning, SearchReset, staged rebuild + swap + restart, and
// transient deletion-ledger errors during restoreRefusals.
func TestSearchMissingPersistenceStateMachineProperties(t *testing.T) {
	var (
		sawRestartNoReread       bool
		sawCursorlessMissingDone bool
		sawZeroVersionMissing    bool
		sawEmptyCursorInvalid    bool
		sawVersionInvalidated    bool
		sawCursorInvalidated     bool
		sawGonePruned            bool
		sawDeletedPruned         bool
		sawResetInvalidated      bool
		sawStagedSwapPreserved   bool
		sawTransientRestoreError bool
	)

	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		ids := []string{"c0", "c1", "c2", "c3"}
		baseTime := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
		now := baseTime

		type chatState struct {
			listed    bool
			deleted   bool
			missing   bool
			rev       int64
			updatedAt time.Time
			history   string
			bodySeq   int
			liveBody  string
		}

		chats := map[string]*chatState{}
		initSessions := make([]proto.Session, 0, len(ids))
		for i, id := range ids {
			rev := int64(i) // c0 starts with Rev == 0 to cover UpdatedAt and zero-version paths
			updated := baseTime.Add(time.Duration(i) * time.Minute)
			if i == 0 {
				updated = time.Unix(0, 0).UTC() // version == 0 initially
			}
			chats[id] = &chatState{
				listed:    true,
				missing:   rapid.Bool().Draw(rt, fmt.Sprintf("init_missing_%s", id)),
				rev:       rev,
				updatedAt: updated,
				history:   "h1",
				bodySeq:   1,
				liveBody:  fmt.Sprintf("seed-%s", id),
			}
			initSessions = append(initSessions, proto.Session{
				MachineID: "server",
				SessionID: id,
				Assistant: true,
				Rev:       rev,
				UpdatedAt: updated,
			})
		}

		h := newTestHost(t, initSessions...)
		cs := &countingSettingStore{MemStore: h.MemStore()}
		h.SetStore(cs)
		feed := newTestFeed()
		st := newMemIndexStore()

		syncFeed := func() {
			feed.mu.Lock()
			defer feed.mu.Unlock()
			for _, id := range ids {
				ch := chats[id]
				feed.missing[id] = ch.missing
				feed.history[id] = ch.history
				if !ch.missing && ch.bodySeq > 0 {
					feed.items[id] = []proto.Item{tmsg(ch.bodySeq, "user", ch.liveBody)}
				} else {
					delete(feed.items, id)
				}
			}
		}
		syncHost := func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			var list []proto.Session
			for _, id := range ids {
				ch := chats[id]
				h.deleted[id] = ch.deleted
				if ch.listed && !ch.deleted {
					list = append(list, proto.Session{
						MachineID: "server",
						SessionID: id,
						Assistant: true,
						Rev:       ch.rev,
						UpdatedAt: ch.updatedAt,
					})
				}
			}
			h.list = list
		}
		syncFeed()
		syncHost()

		newComp := func() *Component {
			c := newTestComponent(h)
			c.UseIndexFakes(feed.fetch, st)
			fastPacing(c)
			c.search.now = func() time.Time { return now }
			c.search.waitGap = func(context.Context, time.Duration) error { return nil }
			c.search.recheckBatch = 100
			return c
		}
		c := newComp()

		readSnap := func() (refusalSnapshot, bool) {
			var snap refusalSnapshot
			ok, err := h.Store().Setting(ctx, refusalSetting, &snap)
			if err != nil {
				rt.Fatalf("read refusalSetting: %v", err)
			}
			return snap, ok
		}

		// verifySteadyInvariants checks invariants that hold after any completed non-error sweep.
		verifySteadyInvariants := func(c *Component) {
			c.search.mu.Lock()
			inRebuild := c.search.rebuild
			loaded := c.search.loaded
			inMemMissing := make(map[string]int64, len(c.search.missingRev))
			for k, v := range c.search.missingRev {
				if k.machine == "server" {
					inMemMissing[k.session] = v
				}
			}
			inMemCursors := make(map[string]searchCursor, len(c.search.cursors))
			for k, cur := range c.search.cursors {
				if k.machine == "server" {
					inMemCursors[k.session] = cur
				}
			}
			c.search.mu.Unlock()
			if !loaded {
				return
			}
			snap, _ := readSnap()

			// 1. Cursorless missing chats never get a synthetic in-memory cursor.
			for _, id := range ids {
				ch := chats[id]
				_, hasDBCur := st.cursor(!inRebuild, id)
				_, hasMemCur := inMemCursors[id]
				if _, isMissing := inMemMissing[id]; isMissing && !hasDBCur && hasMemCur {
					rt.Fatalf("%s: cursorless missing chat installed synthetic in-memory cursor", id)
				}
				if ch.deleted {
					if _, isMissing := inMemMissing[id]; isMissing {
						rt.Fatalf("%s: deleted chat stayed in missingRev", id)
					}
					if _, persisted := snap.Missing["server"][id]; persisted {
						rt.Fatalf("%s: deleted chat stayed in persisted Missing snapshot", id)
					}
				}
			}

			// 2. searchProgress counts every listed chat with either a cursor or a current-version missing entry.
			list, _ := h.Conversations(ctx)
			wantDone := 0
			for _, s := range list {
				_, hasCur := inMemCursors[s.SessionID]
				ver := searchVersion(s)
				if hasCur {
					wantDone++
				} else if mver, ok := inMemMissing[s.SessionID]; ok && mver == ver {
					wantDone++
					sawCursorlessMissingDone = true
					if ver == 0 {
						sawZeroVersionMissing = true
					}
				}
			}
			ans := c.AnswerQuery(ctx, "")
			if ans.Indexed.Total != len(list) || ans.Indexed.Done != wantDone {
				rt.Fatalf("AnswerQuery progress = %+v, want done=%d total=%d", ans.Indexed, wantDone, len(list))
			}

			// 3. Persisted snapshot matches in-memory missingRev exactly when not dirty.
			if len(snap.Missing["server"]) != len(inMemMissing) {
				rt.Fatalf("persisted Missing count = %d, want %d (persisted=%+v mem=%+v)",
					len(snap.Missing["server"]), len(inMemMissing), snap.Missing["server"], inMemMissing)
			}
			for id, ver := range inMemMissing {
				pm, ok := snap.Missing["server"][id]
				if !ok || pm.Version != ver {
					rt.Fatalf("%s: persisted missing = (%+v, ok=%v), want version %d", id, pm, ok, ver)
				}
				cur, hasCur := inMemCursors[id]
				if pm.HasCursor != hasCur || pm.History != cur.history || pm.AfterSeq != cur.afterSeq {
					rt.Fatalf("%s: persisted missing cursor mismatch: persisted=%+v mem=(has=%v %+v)", id, pm, hasCur, cur)
				}
			}
		}

		steps := rapid.IntRange(15, 35).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 11).Draw(rt, fmt.Sprintf("op_%d", step))
			id := rapid.SampledFrom(ids).Draw(rt, fmt.Sprintf("id_%d", step))
			ch := chats[id]

			switch op {
			case 0: // Toggle transcript missing <-> present
				ch.missing = !ch.missing
				if !ch.missing {
					ch.bodySeq++
					ch.liveBody = fmt.Sprintf("body-%s-%d", id, step)
				}
				syncFeed()

			case 1: // Advance version (Rev or UpdatedAt when Rev==0; occasionally reset to zero-version)
				mode := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("ver_mode_%d", step))
				switch mode {
				case 0:
					ch.rev++
				case 1:
					ch.rev = 0
					ch.updatedAt = ch.updatedAt.Add(time.Minute)
				case 2:
					ch.rev = 0
					ch.updatedAt = time.Unix(0, 0).UTC()
				}
				syncHost()

			case 2: // Mutate or remove live DB cursor directly (including empty cursor ("", 0)) and restart
				if ch.deleted {
					continue
				}
				c.searchSweep(ctx)
				curOp := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("cur_op_%d", step))
				switch curOp {
				case 0: // Drop DB cursor
					_ = st.DropSearchConversation(ctx, "server", id)
				case 1: // Install empty cursor ("", 0)
					_ = st.PutSearchPage(ctx, "server", id, "", 0, "", nil)
				case 2: // Change cursor history/seq
					_ = st.PutSearchPage(ctx, "server", id, fmt.Sprintf("h-ext-%d", step), step+1, "", nil)
				}
				c = newComp()

			case 3: // Run a single sweep and verify steady invariants
				beforeAttempts := map[string]int{}
				for _, sid := range ids {
					beforeAttempts[sid] = feed.attemptCount(sid)
				}
				c.searchSweep(ctx)
				verifySteadyInvariants(c)

			case 4: // Restart Component and verify zero re-reads for unchanged missing chats
				// First settle current state with a sweep so persisted snapshot is up to date.
				c.searchSweep(ctx)
				verifySteadyInvariants(c)

				snapBefore, _ := readSnap()
				c.search.mu.Lock()
				wasRebuild := c.search.rebuild
				c.search.mu.Unlock()

				c = newComp()
				beforeAttempts := map[string]int{}
				for _, sid := range ids {
					beforeAttempts[sid] = feed.attemptCount(sid)
				}
				c.searchSweep(ctx)
				verifySteadyInvariants(c)

				if !wasRebuild {
					for _, sid := range ids {
						s := chats[sid]
						if !s.listed || s.deleted {
							continue
						}
						pm, wasPersisted := snapBefore.Missing["server"][sid]
						if !wasPersisted {
							continue
						}
						cur, hasCur := st.cursor(true, sid)
						wantVer := searchVersion(proto.Session{Rev: s.rev, UpdatedAt: s.updatedAt})
						cursorMatches := hasCur == pm.HasCursor && cur.History == pm.History && cur.AfterSeq == pm.AfterSeq
						if cursorMatches && pm.Version == wantVer {
							if got := feed.attemptCount(sid); got != beforeAttempts[sid] {
								rt.Fatalf("step %d %s: unchanged persisted missing chat re-read across restart (%d -> %d)",
									step, sid, beforeAttempts[sid], got)
							}
							sawRestartNoReread = true
						}
					}
				}

			case 5: // Version change on a persisted missing chat must trigger re-read
				c.searchSweep(ctx)
				snapBefore, _ := readSnap()
				if pm, ok := snapBefore.Missing["server"][id]; ok && ch.listed && !ch.deleted {
					// Bump version so searchVersion changes for sure.
					if ch.rev == 0 {
						if ch.updatedAt.Equal(time.Unix(0, 0).UTC()) {
							ch.updatedAt = baseTime.Add(time.Duration(step+1) * time.Minute)
						} else {
							ch.updatedAt = ch.updatedAt.Add(time.Minute)
						}
					} else {
						ch.rev++
					}
					ch.missing = false
					ch.bodySeq++
					ch.liveBody = fmt.Sprintf("reborn-%s-%d", id, step)
					syncFeed()
					syncHost()

					before := feed.attemptCount(id)
					c = newComp()
					c.searchSweep(ctx)
					if feed.attemptCount(id) <= before {
						rt.Fatalf("step %d %s: version change from %d did not trigger re-read", step, id, pm.Version)
					}
					verifySteadyInvariants(c)
					sawVersionInvalidated = true
				}

			case 6: // Cursor change / empty-cursor removal on persisted missing chat must invalidate across restart
				c.searchSweep(ctx)
				snapBefore, _ := readSnap()
				if pm, ok := snapBefore.Missing["server"][id]; ok && ch.listed && !ch.deleted {
					wasEmptyCur := pm.HasCursor && pm.History == "" && pm.AfterSeq == 0
					if pm.HasCursor {
						_ = st.DropSearchConversation(ctx, "server", id)
					} else {
						_ = st.PutSearchPage(ctx, "server", id, "", 0, "", nil)
					}
					before := feed.attemptCount(id)
					c = newComp()
					c.searchSweep(ctx)
					if feed.attemptCount(id) <= before {
						rt.Fatalf("step %d %s: DB cursor change (had=%v) did not invalidate persisted missing", step, id, pm.HasCursor)
					}
					verifySteadyInvariants(c)
					sawCursorInvalidated = true
					if wasEmptyCur {
						sawEmptyCursorInvalid = true
					}
				}

			case 7: // Unlist chat and advance past searchGoneAfter to prune cursorless missing
				if ch.deleted {
					continue
				}
				if ch.listed {
					// Keep at least one other chat listed so len(list) > 0 enables gone tracking.
					otherListed := false
					for _, oid := range ids {
						if oid != id && chats[oid].listed && !chats[oid].deleted {
							otherListed = true
							break
						}
					}
					if !otherListed {
						continue
					}
					c.searchSweep(ctx)
					snapBefore, _ := readSnap()
					_, hadMissing := snapBefore.Missing["server"][id]
					_, hadCur := st.cursor(true, id)

					ch.listed = false
					syncHost()
					c.searchSweep(ctx) // records gone[id] = now
					now = now.Add(searchGoneAfter + time.Second)
					c.searchSweep(ctx) // prunes id
					verifySteadyInvariants(c)
					if hadMissing && !hadCur {
						snapAfter, _ := readSnap()
						if _, still := snapAfter.Missing["server"][id]; still {
							rt.Fatalf("step %d %s: cursorless missing survived searchGoneAfter pruning", step, id)
						}
						sawGonePruned = true
					}
				} else {
					ch.listed = true
					syncHost()
				}

			case 8: // Delete chat via Drop + deletion ledger
				if ch.deleted {
					continue
				}
				c.searchSweep(ctx)
				snapBefore, _ := readSnap()
				_, hadMissing := snapBefore.Missing["server"][id]
				ch.deleted = true
				ch.listed = false
				syncHost()
				if rapid.Bool().Draw(rt, fmt.Sprintf("drop_direct_%d", step)) {
					if err := c.Drop(ctx, "server", id); err != nil {
						rt.Fatalf("Drop(%s): %v", id, err)
					}
				} else {
					// Simulate pre-load deletion: restart so restoreRefusals filters it out.
					c = newComp()
				}
				c.searchSweep(ctx)
				verifySteadyInvariants(c)
				if hadMissing {
					sawDeletedPruned = true
				}

			case 9: // SearchReset + staged rebuild + swap + restart preserves live rows of missing chats
				// Ensure at least one listed live chat and one listed missing chat with preserved live rows.
				c.searchSweep(ctx)
				preserved := map[string][]db.SearchItemRow{}
				hasListed := false
				for _, sid := range ids {
					s := chats[sid]
					if s.listed && !s.deleted {
						hasListed = true
						if s.missing {
							if rows := st.rows(true, sid); len(rows) > 0 {
								preserved[sid] = slices.Clone(rows)
							}
						}
					}
				}
				if !hasListed {
					continue
				}
				snapBefore, _ := readSnap()
				hadAnyMissing := len(snapBefore.Missing["server"]) > 0

				swapsBefore := st.swaps
				beforeResetAttempts := map[string]int{}
				for _, sid := range ids {
					beforeResetAttempts[sid] = feed.attemptCount(sid)
				}
				st.RequestResetAt(now)

				// Drive sweeps until swap completes (bounded to avoid infinite loops if all chats fail).
				for range 6 {
					c.searchSweep(ctx)
					st.mu.Lock()
					swapped := st.swaps > swapsBefore
					st.mu.Unlock()
					if swapped {
						break
					}
				}
				if hadAnyMissing {
					// At least one previously missing listed chat must have been re-checked under the new reset.
					for _, sid := range ids {
						if chats[sid].listed && !chats[sid].deleted {
							if _, was := snapBefore.Missing["server"][sid]; was {
								if feed.attemptCount(sid) <= beforeResetAttempts[sid] {
									rt.Fatalf("step %d %s: SearchReset did not re-check previously missing chat", step, sid)
								}
								sawResetInvalidated = true
							}
						}
					}
				}
				st.mu.Lock()
				swapped := st.swaps > swapsBefore
				st.mu.Unlock()
				if swapped {
					for sid, wantRows := range preserved {
						gotRows := st.rows(true, sid)
						if len(gotRows) != len(wantRows) || gotRows[0].Body != wantRows[0].Body {
							rt.Fatalf("step %d %s: staged swap overwrote preserved live rows: got=%+v want=%+v", step, sid, gotRows, wantRows)
						}
						sawStagedSwapPreserved = true
					}
					// Restart after swap: unchanged missing chats must not re-read.
					c = newComp()
					beforeRestart := map[string]int{}
					for _, sid := range ids {
						beforeRestart[sid] = feed.attemptCount(sid)
					}
					c.searchSweep(ctx)
					verifySteadyInvariants(c)
					for _, sid := range ids {
						if chats[sid].listed && !chats[sid].deleted && chats[sid].missing {
							if feed.attemptCount(sid) != beforeRestart[sid] {
								rt.Fatalf("step %d %s: missing chat re-read after staged swap + restart (%d -> %d)",
									step, sid, beforeRestart[sid], feed.attemptCount(sid))
							}
						}
					}
				}

			case 10: // Inject transient ConversationDeleted error during restart restoreRefusals, then recover
				c.searchSweep(ctx)
				verifySteadyInvariants(c)
				snapBefore, okBefore := readSnap()
				if !okBefore || (len(snapBefore.Rows["server"]) == 0 && len(snapBefore.Missing["server"]) == 0) {
					continue
				}
				putsBefore := cs.puts
				beforeAttempts := map[string]int{}
				for _, sid := range ids {
					beforeAttempts[sid] = feed.attemptCount(sid)
				}

				h.mu.Lock()
				h.deletedErr = errors.New("transient deletion ledger failure")
				h.mu.Unlock()

				c = newComp()
				delay := c.searchSweep(ctx)
				if delay != searchRetryAfter {
					rt.Fatalf("step %d: sweep under transient deletion error returned %v, want %v", step, delay, searchRetryAfter)
				}
				if cs.puts != putsBefore {
					rt.Fatalf("step %d: transient restore error overwrote snapshot: puts %d -> %d", step, putsBefore, cs.puts)
				}
				snapDuring, okDuring := readSnap()
				if !okDuring || !maps.Equal(snapDuring.Missing["server"], snapBefore.Missing["server"]) ||
					!maps.Equal(snapDuring.Rows["server"], snapBefore.Rows["server"]) {
					rt.Fatalf("step %d: transient restore error corrupted persisted snapshot: before=%+v during=%+v", step, snapBefore, snapDuring)
				}

				// Recover and verify next sweep restores without re-reading unchanged missing chats.
				h.mu.Lock()
				h.deletedErr = nil
				h.mu.Unlock()
				c.searchSweep(ctx)
				verifySteadyInvariants(c)
				for sid := range snapBefore.Missing["server"] {
					if chats[sid].listed && !chats[sid].deleted {
						if feed.attemptCount(sid) != beforeAttempts[sid] {
							rt.Fatalf("step %d %s: recovery after transient restore error re-read missing chat (%d -> %d)",
								step, sid, beforeAttempts[sid], feed.attemptCount(sid))
						}
					}
				}
				sawTransientRestoreError = true

			case 11: // Advance clock moderately without exceeding searchGoneAfter
				now = now.Add(time.Duration(rapid.IntRange(1, 30).Draw(rt, fmt.Sprintf("dt_%d", step))) * time.Minute)
			}
		}
	})

	// Sanity-check that the property generator exercised the key lifecycle branches.
	for name, seen := range map[string]bool{
		"restart_no_reread":       sawRestartNoReread,
		"cursorless_missing_done": sawCursorlessMissingDone,
		"zero_version_missing":    sawZeroVersionMissing,
		"empty_cursor_invalid":    sawEmptyCursorInvalid,
		"version_invalidated":     sawVersionInvalidated,
		"cursor_invalidated":      sawCursorInvalidated,
		"gone_pruned":             sawGonePruned,
		"deleted_pruned":          sawDeletedPruned,
		"reset_invalidated":       sawResetInvalidated,
		"staged_swap_preserved":   sawStagedSwapPreserved,
		"transient_restore_error": sawTransientRestoreError,
	} {
		if !seen {
			t.Errorf("property test did not exercise branch %q", name)
		}
	}
}
