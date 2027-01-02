package runtimeowner

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexclaims"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type propConnState int

const (
	propOpened propConnState = iota
	propActive
	propSuperseded
	propRemoved
)

type propReplyMode int

const (
	propReplyUnanswered propReplyMode = iota
	propReplyOfferedFalse
	propReplyOfferedTrue
)

type propConn struct {
	conn       *Conn
	runtimeID  string
	instance   string
	state      propConnState
	enforceCap bool
	replyMode  propReplyMode
	reported   map[string]bool // listed session ID to live status
}

// TestDirectoryLifecycleProperties exercises replacement, retire, late writes,
// both disconnect orders, legacy empty-instance hellos, and readonly handshake
// admission via rapid property testing against an explicit reference model.
func TestDirectoryLifecycleProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
		dir := NewWith(nil, nil, NewTiming().WithNow(func() time.Time { return now }))
		records := new(record.Store)

		var conns []*propConn
		// unlistedByRuntime mirrors Directory.unlisted per runtime ID (set + gone time).
		type propUnlisted struct {
			set  map[string]bool
			gone time.Time
		}
		unlistedByRuntime := map[string]propUnlisted{}
		type retainedClaim struct {
			serial int
			home   string
			gone   time.Time
		}
		claims := map[string]retainedClaim{}
		nextInst := 0

		runtimeIDs := []string{"rt-a", "rt-b"}
		sessionIDs := []string{"s-1", "s-2", "s-3"}
		unlistedIDs := []string{"u-1", "u-2"}

		activeOf := func(rtID string) []*propConn {
			var out []*propConn
			for _, c := range conns {
				if c.state == propActive && c.runtimeID == rtID {
					out = append(out, c)
				}
			}
			return out
		}

		lastLeft := func(id string) {
			if len(activeOf(id)) != 0 {
				return
			}
			if c, ok := claims[id]; ok && c.gone.IsZero() {
				c.gone = now
				claims[id] = c
			}
			if u, ok := unlistedByRuntime[id]; ok && u.gone.IsZero() {
				u.gone = now
				unlistedByRuntime[id] = u
			}
		}

		checkInvariants := func() {
			// 1. Peers() and Ready() contain ONLY active connections, and every active connection appears.
			peers := dir.Candidates()
			ready := dir.Ready()
			var wantActive []*Conn
			for _, c := range conns {
				if c.state == propActive {
					wantActive = append(wantActive, c.conn)
				}
			}
			if len(peers) != len(wantActive) || len(ready) != len(wantActive) {
				rt.Fatalf("active count mismatch: peers=%d ready=%d want=%d", len(peers), len(ready), len(wantActive))
			}
			for _, p := range peers {
				if !slices.Contains(wantActive, p.Conn()) {
					rt.Fatalf("non-active connection %v appeared in Peers()", p.Conn())
				}
			}
			for _, r := range ready {
				if !slices.Contains(wantActive, r) {
					rt.Fatalf("non-active connection %v appeared in Ready()", r)
				}
			}
			// 2. Runtime(id) returns the newest active connection for id (or nil).
			for _, id := range runtimeIDs {
				act := activeOf(id)
				got := dir.Runtime(id)
				if len(act) == 0 && got != nil {
					rt.Fatalf("Runtime(%q) = %v, want nil", id, got)
				}
				if len(act) > 0 && got != act[len(act)-1].conn {
					rt.Fatalf("Runtime(%q) = %v, want %v", id, got, act[len(act)-1].conn)
				}
			}
			// Model traversal is in open order. Prefer a live listing, with
			// the most recently opened connection breaking ties.
			for _, sid := range sessionIDs {
				var want *Conn
				live := false
				for _, c := range conns {
					if working, listed := c.reported[sid]; c.state == propActive && listed && (working || !live) {
						want, live = c.conn, working
					}
				}
				if got := dir.OwnerOf(sid); got != want {
					rt.Fatalf("OwnerOf(%q)=%p, want %p", sid, got, want)
				}
			}
			var wantClaims []HeldCodexClaim
			for _, id := range runtimeIDs {
				if c, ok := claims[id]; ok {
					if !c.gone.IsZero() && now.Sub(c.gone) > codexclaims.Keep {
						delete(claims, id)
						continue
					}
					wantClaims = append(wantClaims, NewHeldCodexClaim(id, c.home, ""))
				}
			}
			if got := dir.HeldCodexClaims(); !slices.Equal(got, wantClaims) {
				rt.Fatalf("HeldCodexClaims()=%v, want %v", got, wantClaims)
			}
			// 4. UnlistedTranscripts matches non-expired unlisted entries across runtimes.
			wantUnlisted := map[string]bool{}
			for rtID, u := range unlistedByRuntime {
				if !u.gone.IsZero() && now.Sub(u.gone) >= runtimereg.UnlistedKeep {
					delete(unlistedByRuntime, rtID)
					continue
				}
				for id := range u.set {
					wantUnlisted[id] = true
				}
			}
			gotUnlisted := dir.UnlistedTranscripts()
			if len(gotUnlisted) != len(wantUnlisted) {
				rt.Fatalf("UnlistedTranscripts = %v, want %v", gotUnlisted, wantUnlisted)
			}
			for u := range wantUnlisted {
				if !gotUnlisted[u] {
					rt.Fatalf("UnlistedTranscripts missing %q: got=%v want=%v", u, gotUnlisted, wantUnlisted)
				}
			}
		}

		steps := rapid.IntRange(15, 45).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			action := rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("action_%d", step))
			switch action {
			case 0: // Open a new connection.
				if len(conns) >= 10 {
					continue
				}
				c := dir.Open(NewOpenConn(nil))
				conns = append(conns, &propConn{conn: c, state: propOpened})

			case 1: // RegisterHello (initial, replacement, empty-instance, or late on superseded/removed).
				if len(conns) == 0 {
					continue
				}
				pc := conns[rapid.IntRange(0, len(conns)-1).Draw(rt, "hello_conn")]
				rtID := runtimeIDs[rapid.IntRange(0, len(runtimeIDs)-1).Draw(rt, "hello_rt")]
				if pc.state == propActive {
					rtID = pc.runtimeID
				}
				emptyInst := rapid.Bool().Draw(rt, "empty_inst")
				preempt := rapid.Bool().Draw(rt, "preempt")
				enforceCap := rapid.Bool().Draw(rt, "enforce_cap")
				inst := ""
				if !emptyInst {
					nextInst++
					inst = fmt.Sprintf("inst-%d", nextInst)
				}
				hello := runtimewire.Hello{
					Runtime:   rtID,
					Agent:     opencodeAgent,
					Instance:  inst,
					Launchers: []runtimewire.Launcher{{Name: "l-" + rtID, Agent: opencodeAgent}},
				}
				hello.Caps.Start = true
				hello.Caps.Assistant = true
				hello.Caps.Workspaces = true
				hello.Caps.EnforceReadonly = enforceCap

				var preemptFn *HelloClaim
				if preempt {
					preemptFn = &HelloClaim{replacements: dir.Candidates()}
				}
				stale, _, err := dir.RegisterHello(pc.conn, hello, nil, preemptFn)
				switch pc.state {
				case propSuperseded, propRemoved:
					if err == nil {
						rt.Fatalf("late RegisterHello succeeded on state=%d conn", pc.state)
					}
				case propOpened, propActive:
					// Evaluate exact RegisterHello conflict & preemption semantics across all other active conns of rtID.
					var wantStale []*propConn
					conflict := false
					for _, o := range activeOf(rtID) {
						if o == pc {
							continue
						}
						if preempt {
							wantStale = append(wantStale, o)
							continue
						}
						if o.instance == "" || inst == "" {
							continue // legacy SDK empty instance coexists without conflict
						}
						if o.instance != inst {
							conflict = true
							break
						}
						wantStale = append(wantStale, o)
					}
					if conflict {
						if err == nil {
							rt.Fatalf("RegisterHello unexpectedly succeeded despite instance conflict on %q", rtID)
						}
						continue
					}
					if err != nil {
						rt.Fatalf("valid RegisterHello failed: %v", err)
					}
					if len(stale) != len(wantStale) {
						rt.Fatalf("stale len = %d, want %d", len(stale), len(wantStale))
					}
					for _, ws := range wantStale {
						if !slices.Contains(stale, ws.conn) {
							rt.Fatalf("expected replaced conn %v in stale %v", ws.conn, stale)
						}
						ws.state = propSuperseded
					}
					pc.state = propActive
					pc.runtimeID = rtID
					pc.instance = inst
					pc.enforceCap = enforceCap
				}

			case 2: // Offered (distinguish unanswered vs Offered(false,false) vs Offered(true,false)).
				if len(conns) == 0 {
					continue
				}
				pc := conns[rapid.IntRange(0, len(conns)-1).Draw(rt, "offer_conn")]
				if pc.state != propActive {
					continue
				}
				offerRO := rapid.Bool().Draw(rt, "offer_ro")
				pc.conn.Offered(offerRO, false)
				if offerRO {
					pc.replyMode = propReplyOfferedTrue
				} else {
					pc.replyMode = propReplyOfferedFalse
				}

			case 3: // Retire an active peer (sorted by Serial so rapid shrinking is deterministic).
				peers := dir.Candidates()
				if len(peers) == 0 {
					continue
				}
				slices.SortFunc(peers, func(a, b CandidateView) int {
					if a.Conn().Serial() < b.Conn().Serial() {
						return -1
					}
					if a.Conn().Serial() > b.Conn().Serial() {
						return 1
					}
					return 0
				})
				p := peers[rapid.IntRange(0, len(peers)-1).Draw(rt, "retire_peer")]
				if !dir.RetireOutdated(p) {
					rt.Fatal("Retire returned false for live Peer")
				}
				for _, pc := range conns {
					if pc.conn == p.Conn() {
						pc.state = propSuperseded
						lastLeft(pc.runtimeID)
					}
				}

			case 4: // TakeSessionList (active or stale/superseded/unready/removed).
				if len(conns) == 0 {
					continue
				}
				pc := conns[rapid.IntRange(0, len(conns)-1).Draw(rt, "list_conn")]
				sid := sessionIDs[rapid.IntRange(0, len(sessionIDs)-1).Draw(rt, "list_sid")]
				uid := unlistedIDs[rapid.IntRange(0, len(unlistedIDs)-1).Draw(rt, "list_uid")]
				includeRow := rapid.Bool().Draw(rt, "include_row")
				sayUnlisted := rapid.Bool().Draw(rt, "say_unlisted")
				var rows []proto.Session
				if includeRow {
					status := proto.StatusWorking
					if rapid.Bool().Draw(rt, "offline") {
						status = proto.StatusOffline
					}
					rows = []proto.Session{{SessionID: sid, Agent: "claude", Status: status}}
				}
				extras := &runtimewire.RowExtras{}
				if sayUnlisted {
					extras.UnlistedSaid = true
					extras.Unlisted = map[string]bool{uid: true}
				}
				_, ok := dir.TakeSessionList(pc.conn, NewListPush(rows).WithExtras(extras), nil)
				if pc.state == propActive {
					if !ok {
						rt.Fatal("TakeSessionList rejected active connection")
					}
					pc.reported = map[string]bool{}
					for _, row := range rows {
						pc.reported[row.SessionID] = row.Status != proto.StatusOffline
					}
					if sayUnlisted {
						unlistedByRuntime[pc.runtimeID] = propUnlisted{set: map[string]bool{uid: true}}
					}
				} else if ok {
					rt.Fatalf("TakeSessionList accepted non-active connection (state=%d)", pc.state)
				}

			case 5: // Late metadata writes (NB-14 / RO-RETIRE).
				if len(conns) == 0 {
					continue
				}
				pc := conns[rapid.IntRange(0, len(conns)-1).Draw(rt, "meta_conn")]
				wantOK := pc.state == propActive
				if got := dir.SetLaunchers(pc.conn, []runtimewire.Launcher{{Name: "l-updated", Agent: opencodeAgent}}); got != wantOK {
					rt.Fatalf("SetLaunchers(state=%d) = %v, want %v", pc.state, got, wantOK)
				}
				if got := dir.SetWorkspaces(pc.conn, []Workspace{NewWorkspace("w1", "/tmp", WorkspaceFolder)}); got != wantOK {
					rt.Fatalf("SetWorkspaces(state=%d) = %v, want %v", pc.state, got, wantOK)
				}
				if got := dir.SetPools(pc.conn, []runtimereg.PoolReport{{Name: "p", Limit: 1}}); got != wantOK {
					rt.Fatalf("SetPools(state=%d) = %v, want %v", pc.state, got, wantOK)
				}
				if got := dir.SetHostPIDs(pc.conn, []int{42}); got != wantOK {
					rt.Fatalf("SetHostPIDs(state=%d) = %v, want %v", pc.state, got, wantOK)
				}
				if got := dir.SetSessionPIDs(pc.conn, map[string]int{"s-1": 42}); got != wantOK {
					rt.Fatalf("SetSessionPIDs(state=%d) = %v, want %v", pc.state, got, wantOK)
				}

			case 6: // BeginReadonlyStart verifying unanswered vs Offered(false,false) vs Offered(true,false).
				if len(conns) == 0 {
					continue
				}
				pc := conns[rapid.IntRange(0, len(conns)-1).Draw(rt, "ro_conn")]
				sid := fmt.Sprintf("ro-%d", step)
				start, ok := dir.BeginReadonlyStart(pc.conn, NewReadonlyAsk(pc.conn.CurrentProfileGen(), pc.conn.CurrentCapGen()).
					WithIDs([]string{sid}).WithPredicted([]string{sid}), records)
				wantAllow := pc.state == propActive && pc.enforceCap && pc.replyMode != propReplyOfferedFalse
				if ok != wantAllow {
					rt.Fatalf("BeginReadonlyStart(state=%d, cap=%v, replyMode=%d) = %v, want %v",
						pc.state, pc.enforceCap, pc.replyMode, ok, wantAllow)
				}
				if ok {
					dir.FinishReadonlyStart(start, false, sid)
				}

			case 7: // Remove any non-removed connection (traverses both disconnect orders).
				var live []*propConn
				for _, c := range conns {
					if c.state != propRemoved {
						live = append(live, c)
					}
				}
				if len(live) == 0 {
					continue
				}
				pc := live[rapid.IntRange(0, len(live)-1).Draw(rt, "remove_conn")]
				wasActive := pc.state == propActive
				rtID := pc.runtimeID
				dir.Remove(pc.conn)
				pc.state = propRemoved
				if wasActive {
					lastLeft(rtID)
				}

			case 8: // Advance clock past UnlistedKeep so retired/departed retention timers expire cleanly.
				now = now.Add(runtimereg.UnlistedKeep + time.Second)
			case 9: // A late report may not replace a newer runtime's claims.
				if len(conns) == 0 {
					continue
				}
				pc := conns[rapid.IntRange(0, len(conns)-1).Draw(rt, "claim_conn")]
				if pc.state == propRemoved {
					continue
				}
				id := pc.runtimeID
				serial := pc.conn.Serial()
				want := pc.state == propActive && claims[id].serial <= serial
				for _, other := range activeOf(id) {
					if other.conn.Serial() > serial {
						want = false
					}
				}
				home := fmt.Sprintf("/claim-%d", step)
				if got := dir.SetCodexClaims(pc.conn, []codexclaims.Claim{{Home: home}}); got != want {
					rt.Fatalf("SetCodexClaims(%d)=%v, want %v", serial, got, want)
				}
				if want {
					claims[id] = retainedClaim{serial: serial, home: home}
				}
			}
			checkInvariants()
		}
	})
}

// TestSetLaunchersCapGenProperty verifies that Directory.SetLaunchers increments
// capGen if and only if the normalized launcher list changes, and that in-flight
// read-only starts succeed across unchanged advertisements and fail closed on
// any actual change.
func TestSetLaunchersCapGenProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := New()
		h := dir.Open(NewOpenConn(nil))
		hello := runtimewire.Hello{Runtime: opencodeRuntimeID, Agent: opencodeAgent}
		hello.Caps.Start = true
		hello.Caps.Assistant = true
		hello.Caps.EnforceReadonly = true
		if _, _, err := dir.RegisterHello(h, hello, nil, nil); err != nil {
			rt.Fatal(err)
		}
		h.Offered(true, false)
		records := new(record.Store)

		canonicalJSON := func(list []runtimewire.Launcher) string {
			// Normalize nil vs empty slices/maps into canonical JSON for the reference oracle.
			norm := make([]runtimewire.Launcher, len(list))
			for i, l := range list {
				cp := l.Clone()
				if len(cp.Models) == 0 {
					cp.Models = nil
				} else {
					for j := range cp.Models {
						m := &cp.Models[j]
						if len(m.Efforts) == 0 {
							m.Efforts = nil
						}
						if len(m.EffortOptions) == 0 {
							m.EffortOptions = nil
						}
						if len(m.ServiceTiers) == 0 {
							m.ServiceTiers = nil
						}
						if len(m.Aliases) == 0 {
							m.Aliases = nil
						}
						if len(m.EffortModels) == 0 {
							m.EffortModels = nil
						}
					}
				}
				norm[i] = cp
			}
			if len(norm) == 0 {
				norm = nil
			}
			raw, err := json.Marshal(norm)
			if err != nil {
				rt.Fatal(err)
			}
			return string(raw)
		}

		drawLaunchers := func(label string) []runtimewire.Launcher {
			count := rapid.IntRange(0, 2).Draw(rt, label+"_n")
			if count == 0 {
				if rapid.Bool().Draw(rt, label+"_nil") {
					return nil
				}
				return []runtimewire.Launcher{}
			}
			out := make([]runtimewire.Launcher, count)
			for i := range count {
				modelCount := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("%s_%d_mn", label, i))
				var models []proto.AgentModel
				if modelCount == 0 {
					if !rapid.Bool().Draw(rt, fmt.Sprintf("%s_%d_mnil", label, i)) {
						models = []proto.AgentModel{}
					}
				} else {
					models = make([]proto.AgentModel, modelCount)
					for j := range modelCount {
						var efforts []string
						switch rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("%s_%d_%d_ef", label, i, j)) {
						case 0:
							efforts = nil
						case 1:
							efforts = []string{}
						case 2:
							efforts = []string{rapid.SampledFrom([]string{"low", "high"}).Draw(rt, fmt.Sprintf("%s_%d_%d_efv", label, i, j))}
						}
						var effortModels map[string]string
						switch rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("%s_%d_%d_em", label, i, j)) {
						case 0:
							effortModels = nil
						case 1:
							effortModels = map[string]string{}
						case 2:
							effortModels = map[string]string{"high": rapid.SampledFrom([]string{"m-a", "m-b"}).Draw(rt, fmt.Sprintf("%s_%d_%d_emv", label, i, j))}
						}
						var price *proto.ModelPrice
						if rapid.Bool().Draw(rt, fmt.Sprintf("%s_%d_%d_pr", label, i, j)) {
							p := &proto.ModelPrice{Input: rapid.SampledFrom([]float64{1.0, 2.0}).Draw(rt, fmt.Sprintf("%s_%d_%d_pi", label, i, j))}
							if rapid.Bool().Draw(rt, fmt.Sprintf("%s_%d_%d_cr", label, i, j)) {
								p.CacheRead = new(rapid.SampledFrom([]float64{0.1, 0.5}).Draw(rt, fmt.Sprintf("%s_%d_%d_crv", label, i, j)))
							}
							price = p
						}
						models[j] = proto.AgentModel{
							ID:           rapid.SampledFrom([]string{"m1", "m2"}).Draw(rt, fmt.Sprintf("%s_%d_%d_id", label, i, j)),
							Name:         rapid.SampledFrom([]string{"M1", "M2"}).Draw(rt, fmt.Sprintf("%s_%d_%d_nm", label, i, j)),
							Default:      rapid.Bool().Draw(rt, fmt.Sprintf("%s_%d_%d_df", label, i, j)),
							Efforts:      efforts,
							EffortModels: effortModels,
							Price:        price,
						}
					}
				}
				var modes proto.PermissionModeSet
				if rapid.Bool().Draw(rt, fmt.Sprintf("%s_%d_pm", label, i)) {
					modes = proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan)
				}
				out[i] = runtimewire.Launcher{
					Name:            rapid.SampledFrom([]string{opencodeRuntimeID, "other"}).Draw(rt, fmt.Sprintf("%s_%d_name", label, i)),
					Agent:           opencodeAgent,
					Model:           rapid.SampledFrom([]string{"", "m1", "m2"}).Draw(rt, fmt.Sprintf("%s_%d_model", label, i)),
					PermissionModes: modes,
					Models:          models,
				}
			}
			return out
		}

		wantJSON := canonicalJSON(nil)
		wantCapGen := h.CurrentCapGen()
		steps := rapid.IntRange(10, 35).Draw(rt, "steps")
		for step := range steps {
			pg := h.CurrentProfileGen()
			sid := fmt.Sprintf("ro-prop-%d", step)
			start, ok := dir.BeginReadonlyStart(h, NewReadonlyAsk(pg, wantCapGen).WithIDs([]string{sid}).WithPredicted([]string{sid}), records)
			if !ok {
				rt.Fatalf("step %d: BeginReadonlyStart failed at expected capGen %d", step, wantCapGen)
			}
			var next []runtimewire.Launcher
			if rapid.Bool().Draw(rt, fmt.Sprintf("repeat_%d", step)) {
				next = h.Facts().Hello().Launchers
			} else {
				next = drawLaunchers(fmt.Sprintf("l_%d", step))
			}
			nextJSON := canonicalJSON(next)
			changed := nextJSON != wantJSON
			if !dir.SetLaunchers(h, next) {
				rt.Fatalf("step %d: SetLaunchers returned false on active conn", step)
			}
			if changed {
				wantCapGen++
				wantJSON = nextJSON
			}
			if got := h.CurrentCapGen(); got != wantCapGen {
				rt.Fatalf("step %d: capGen=%d, want %d (changed=%v)", step, got, wantCapGen, changed)
			}
			_, _, accepted := dir.AcceptStart(h, NewStartReply(start, proto.Session{SessionID: sid, Status: proto.StatusWorking}).
				WithGens(pg, wantCapGen-btoi(changed)).WithCheckIDs([]string{sid}), records, nil, nil)
			dir.FinishReadonlyStart(start, accepted, sid)
			if accepted == changed {
				rt.Fatalf("step %d: AcceptStart accepted=%v, want %v (changed=%v)", step, accepted, !changed, changed)
			}
		}
	})
}

func btoi(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}
