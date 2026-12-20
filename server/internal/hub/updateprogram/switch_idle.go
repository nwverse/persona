package updateprogram

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type idlePeer interface {
	Call(context.Context, string, any, any) error
	Done() <-chan struct{}
}

// IdleSource identifies the exact serving connection observed under the machine lock.
// The zero value is unavailable and cannot authorize a handover.
type IdleSource struct {
	peer       idlePeer
	connected  time.Time
	uid, owner string
}

func NewIdleSource(peer idlePeer, connected time.Time, uid, owner string, rows []proto.Session) IdleSource {
	if peer == nil || !reflect.TypeOf(peer).Comparable() || uid == "" || slices.ContainsFunc(rows, proto.BlocksPlannedSwitch) {
		return IdleSource{}
	}
	select {
	case <-peer.Done():
		return IdleSource{}
	default:
	}
	return IdleSource{peer, connected, uid, owner}
}

// VerifyIdleRoster pins fleet membership independently of the filtered list.
// No admission is paused until the whole roster returns fresh native proof.
// The deadline is below Edge's idleCheckWait, including the final native read.
func VerifyIdleRoster[T comparable](roster func() []T, source func(T) IdleSource, busy func() bool, reserve bool) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	machines := roster()
	if len(machines) == 0 || busy() {
		return false
	}
	targets := make([]IdleSource, len(machines))
	seen := map[string]bool{}
	for i, m := range machines {
		t := source(m)
		if t.peer == nil || seen[t.uid] {
			return false
		}
		seen[t.uid] = true
		targets[i] = t
	}
	proofs := make([]string, len(targets))
	for _, seal := range []bool{false, true} {
		if ctx.Err() != nil {
			return false
		}
		var wg sync.WaitGroup
		ok := make([]bool, len(targets))
		for i, t := range targets {
			wg.Go(func() {
				var response struct {
					Proof string `json:"proof"`
					Held  bool   `json:"held"`
				}
				params := map[string]string{"machine_uid": t.uid}
				if seal {
					params["confirm"] = proofs[i]
				}
				if t.peer.Call(ctx, nodeproto.MethodUpdateCheckIdle, params, &response) != nil {
					return
				}
				if seal {
					ok[i] = response.Held
					return
				}
				proofs[i] = response.Proof
				ok[i] = response.Proof != ""
			})
		}
		wg.Wait()
		if ctx.Err() != nil || slices.Contains(ok, false) || !slices.Equal(machines, roster()) || busy() {
			return false
		}
		for i, t := range targets {
			if t != source(machines[i]) {
				return false
			}
		}
		if !reserve {
			break
		}
	}
	return ctx.Err() == nil
}

// AppendBlockers projects the restart blockers shown to the caller. A planned
// Edge release independently verifies the native tasks on every machine.
func AppendBlockers(out []BusyItem, mid, name string, info proto.NodeInfo, local, slot, hubOnly bool,
	list, archived []proto.Session, unwaited map[[2]string][2]int, title func(proto.Session) string) []BusyItem {
	resident := info.NodeUpdate // advertised only by a resident supervisor
	// Sessions hosted by the node's session host (session_host_v1) outlive a Hub restart whatever else the node
	// advertises: the host is unconditional in current nodes, and node_update only says whether the node can
	// update itself right now, which says nothing about the sessions. Requiring it kept such sessions "busy" for
	// hours (the node could not self-update). The legacy node_runner_v1 opt-in keeps its original conditions.
	sessionHost := info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.SessionHost)
	legacyRunner := info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.NodeRunner)
	for _, rows := range [2][]proto.Session{list, archived} {
		for i := range rows {
			s := &rows[i]
			// Terminal-host sessions outlive the node transport: herdr's and the Herdr App's panes, and Orca's
			// terminals and chats, belong to that app's own process. Unknown hosts and direct assistant
			// processes still wait: an ephemeral SSH node may own them.
			if !local && (sessionHost || slot && resident && legacyRunner) {
				continue
			}
			if slot && hubOnly && !local &&
				(resident || s.Host == proto.EngineHerdr || s.Host == proto.EngineHerdrCore || s.Host == proto.EngineOrca) {
				continue
			}
			// On a turn, not working on in the background (#2228): a server an agent left running would hold the
			// update back for as long as it runs, and the restart does not stop it.
			if s.Status == proto.StatusWorking || s.State == proto.StateNeedsYou && !waitsOnlyUnwaited(s, unwaited[[2]string{mid, s.SessionID}]) {
				code := BusyConversationNeedsYou
				if s.Status == proto.StatusWorking {
					code = BusyConversationTurn
				}
				out = append(out, BusyItem{MachineID: mid, Machine: name, SessionID: s.SessionID, Title: title(*s), Code: code})
			}
		}
	}
	return out
}

// waitsOnlyUnwaited: s needs the user only for cards no turn waits on: its turn is not running, nothing blocks its
// terminal, and every card it counts is one from proto.Interaction.UnwaitedAcrossRestart (cards, all and unwaited,
// from unwaitedCards). A card the manager counts that the hub was not shown keeps it busy.
func waitsOnlyUnwaited(s *proto.Session, cards [2]int) bool {
	all, unwaited := cards[0], cards[1]
	return s.Status != proto.StatusWorking && s.Status != proto.StatusBlocked && unwaited > 0 && unwaited == all &&
		s.PendingInteractions <= unwaited
}
