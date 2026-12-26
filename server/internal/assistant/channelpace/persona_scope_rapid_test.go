package channelpace_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidPersonaOwnershipDelayedUpdatesNeverDuplicate checks an independent
// reference model across arbitrary sequences of announcements, endings, delayed
// ownership updates, replacement occurrences, and setting toggles:
//   - private interactions and unverified sessions never trigger reannouncement;
//   - each (id, created_at) occurrence reannounces at most once on delayed ownership;
//   - ended occurrences never reannounce;
//   - disabling persona_cards suppresses delayed reannouncement immediately.
func TestRapidPersonaOwnershipDelayedUpdatesNeverDuplicate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := &fakeOwnershipHost{personaCardsOn: rapid.Bool().Draw(rt, "initialScope")}
		sessions := []string{"s0", "s1", "s2"}
		ids := []string{"ix_0", "ix_1", "ix_2", "ix_3"}

		type occKey struct {
			id string
			at time.Time
		}
		type refEntry struct {
			ix   proto.Interaction
			live bool
		}
		liveByID := map[string]refEntry{}
		reannouncedCount := map[occKey]int{}
		privateOcc := map[occKey]bool{}
		endedOcc := map[occKey]bool{}
		ownedNow := map[string]bool{}
		clock := rapidEpoch

		steps := rapid.IntRange(5, 40).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			clock = clock.Add(time.Second)
			op := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("op_%d", step))
			switch op {
			case 0: // announce new or replacement occurrence
				id := ids[rapid.IntRange(0, len(ids)-1).Draw(rt, "id")]
				sid := sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "sid")]
				priv := rapid.Bool().Draw(rt, "private")
				ix := proto.Interaction{
					ID: id, MachineID: "mac", SessionID: sid,
					Kind: proto.IxPermission, Private: priv, CreatedAt: clock,
				}
				if h.ledger.AcceptAnnouncement(ix) {
					liveByID[id] = refEntry{ix: ix, live: true}
					if priv {
						privateOcc[occKey{id: id, at: clock}] = true
					}
				}
			case 1: // end an active interaction
				id := ids[rapid.IntRange(0, len(ids)-1).Draw(rt, "endID")]
				if cur, ok := liveByID[id]; ok && cur.live {
					h.ledger.ApplyEnded(cur.ix, clock)
					cur.live = false
					liveByID[id] = cur
					endedOcc[occKey{id: cur.ix.ID, at: cur.ix.CreatedAt}] = true
				}
			case 2: // delayed session list update with arbitrary StartedByPersona flags
				var rows []proto.Session
				for _, sid := range sessions {
					owned := rapid.Bool().Draw(rt, "owned_"+sid)
					ownedNow[sid] = owned
					rows = append(rows, proto.Session{SessionID: sid, StartedByPersona: owned})
				}
				before := len(h.reannounced)
				channelpace.RecheckOwnershipSessions(context.Background(), h, "mac", rows)
				for _, got := range h.reannounced[before:] {
					k := occKey{id: got.ID, at: got.CreatedAt}
					reannouncedCount[k]++
					if !h.personaCardsOn {
						rt.Fatalf("reannounced %+v while persona_cards was off", got)
					}
					if privateOcc[k] || got.Private {
						rt.Fatalf("private interaction %+v reannounced", got)
					}
					if endedOcc[k] {
						rt.Fatalf("ended interaction %+v reannounced", got)
					}
					if !ownedNow[got.SessionID] {
						rt.Fatalf("unverified session %q reannounced", got.SessionID)
					}
					if reannouncedCount[k] > 1 {
						rt.Fatalf("duplicate reannouncement for occurrence %+v", k)
					}
				}
			case 3: // toggle persona_cards on/off
				h.personaCardsOn = rapid.Bool().Draw(rt, "toggleScope")
			case 4: // manager launch record arrives for one session
				sid := sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "launchSid")]
				before := len(h.reannounced)
				channelpace.RecheckOwnershipSession(context.Background(), h, "mac", sid)
				for _, got := range h.reannounced[before:] {
					k := occKey{id: got.ID, at: got.CreatedAt}
					reannouncedCount[k]++
					if !h.personaCardsOn {
						rt.Fatalf("reannounced %+v while persona_cards was off", got)
					}
					if privateOcc[k] || got.Private {
						rt.Fatalf("private interaction %+v reannounced", got)
					}
					if endedOcc[k] {
						rt.Fatalf("ended interaction %+v reannounced", got)
					}
					if reannouncedCount[k] > 1 {
						rt.Fatalf("duplicate reannouncement for occurrence %+v", k)
					}
				}
			}
		}
	})
}

// TestRapidPersonaStartedOracle pins the pure Fail-Closed ownership predicate
// against an independent boolean specification across every combination of
// node state, manager launch records, custody rows, and conversation origins.
func TestRapidPersonaStartedOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hasMachine := rapid.Bool().Draw(rt, "hasMachine")
		hasSession := rapid.Bool().Draw(rt, "hasSession")
		nodeFound := rapid.Bool().Draw(rt, "nodeFound")
		nodeOwned := rapid.Bool().Draw(rt, "nodeOwned")
		nodeErr := rapid.Bool().Draw(rt, "nodeErr")
		fallbackOwned := rapid.Bool().Draw(rt, "fallbackOwned")
		subagent := rapid.Bool().Draw(rt, "subagent")
		custodyFound := rapid.Bool().Draw(rt, "custodyFound")
		custodyResolved := rapid.Bool().Draw(rt, "custodyResolved")
		origins := []string{"", "todo", "assistant_start", "dispatch", "a2a", "spawned"}
		custodyOrigin := origins[rapid.IntRange(0, len(origins)-1).Draw(rt, "custodyOrigin")]
		originFound := rapid.Bool().Draw(rt, "originFound")
		originByStart := rapid.Bool().Draw(rt, "originByStart")
		originVisitor := rapid.Bool().Draw(rt, "originVisitor")
		originMatches := rapid.Bool().Draw(rt, "originMatches")
		starting := rapid.Bool().Draw(rt, "starting")

		h := &fakeOwnershipHost{
			nodeSessions:    map[[2]string]proto.Session{},
			nodeErr:         map[[2]string]bool{},
			subagentLaunch:  map[[2]string]bool{},
			custodyFound:    map[[2]string]bool{},
			custodyResolved: map[[2]string]bool{},
			custodyOrigin:   map[[2]string]string{},
			originFound:     map[string]bool{},
			originByStart:   map[string]bool{},
			originVisitor:   map[string]bool{},
			originMachine:   map[string]string{},
			starting:        map[[2]string]bool{},
		}
		ix := proto.Interaction{ID: "ix_prop", Kind: proto.IxPermission}
		if hasMachine {
			ix.MachineID = "mac"
		}
		if hasSession {
			ix.SessionID = "s1"
		}
		key := [2]string{"mac", "s1"}
		if nodeErr {
			h.nodeErr[key] = true
		} else if nodeFound {
			h.nodeSessions[key] = proto.Session{SessionID: "s1", StartedByPersona: nodeOwned}
		}
		if fallbackOwned {
			h.ledger.UpdateNodeOwned("mac", []proto.Session{{SessionID: "s1", StartedByPersona: true}})
		}
		h.subagentLaunch[key] = subagent
		h.custodyFound[key] = custodyFound
		h.custodyResolved[key] = custodyResolved
		h.custodyOrigin[key] = custodyOrigin
		h.originFound["s1"] = originFound
		h.originByStart["s1"] = originByStart
		h.originVisitor["s1"] = originVisitor
		if originMatches {
			h.originMachine["s1"] = "mac"
		} else {
			h.originMachine["s1"] = "other-machine"
		}
		h.starting[key] = starting

		want := false
		if hasMachine && hasSession {
			nodeVerified := (!nodeErr && nodeFound && nodeOwned) || (!nodeErr && !nodeFound && fallbackOwned)
			custodyVerified := custodyFound && (custodyResolved || (custodyOrigin != "" && custodyOrigin != "todo"))
			originVerified := originFound && originByStart && !originVisitor && originMatches
			want = nodeVerified || subagent || custodyVerified || originVerified || starting
		}
		if got := channelpace.PersonaStarted(context.Background(), h, ix); got != want {
			rt.Fatalf("PersonaStarted=%v, want %v (nodeFound=%v nodeOwned=%v nodeErr=%v fallback=%v subagent=%v custodyFound=%v custodyResolved=%v custodyOrigin=%q originFound=%v originByStart=%v visitor=%v match=%v starting=%v)",
				got, want, nodeFound, nodeOwned, nodeErr, fallbackOwned, subagent, custodyFound, custodyResolved, custodyOrigin, originFound, originByStart, originVisitor, originMatches, starting)
		}
	})
}
