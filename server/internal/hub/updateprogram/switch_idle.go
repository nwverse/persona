package updateprogram

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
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
	device     string
	refusal    string
	hosted     bool
}

func unavailableIdleSource(device, reason string) IdleSource {
	return IdleSource{device: device, refusal: reason}
}

// NewIdleSource pins the serving connection. An ordinary Hub update needs
// no native idle proof from a node that keeps all its own sessions.
func NewIdleSource(peer idlePeer, connected time.Time, owner string, m MachineActivity, cards map[[2]string][2]int, online, ready, restart bool) IdleSource {
	mid, info := m.ID, m.Info
	if !online {
		return unavailableIdleSource(mid, "device_offline")
	}
	if !ready {
		return unavailableIdleSource(mid, "session_list_unready")
	}
	if peer == nil || !reflect.TypeOf(peer).Comparable() || info.MachineUID == "" {
		return unavailableIdleSource(mid, "connection_unavailable")
	}
	hosted := restart && m.hosted()
	if !hosted && !slices.Contains(info.Capabilities, nodeproto.NativeIdle) {
		return unavailableIdleSource(mid, "native_idle_unsupported")
	}
	if !hosted {
		for i := range m.Sessions {
			row := &m.Sessions[i]
			if interrupts(*row, cards[[2]string{mid, row.SessionID}], restart) {
				return unavailableIdleSource(mid, "session_busy_or_unknown")
			}
		}
	}
	select {
	case <-peer.Done():
		return unavailableIdleSource(mid, "connection_unavailable")
	default:
	}
	return IdleSource{peer: peer, connected: connected, uid: info.MachineUID, owner: owner, device: mid, hosted: hosted}
}

type idleRefusal struct {
	device string
	reason string
}

func (r *idleRefusal) Error() string {
	if r.device == "" {
		return r.reason
	}
	return fmt.Sprintf("device %q: %s", r.device, r.reason)
}

func IdleRefusal(device, reason string) error {
	return &idleRefusal{device: device, reason: reason}
}

// IdleRefusalParts returns the stable device and reason behind a roster refusal.
// Other errors do not carry them.
func IdleRefusalParts(err error) (device, reason string, ok bool) {
	var refusal *idleRefusal
	if !errors.As(err, &refusal) {
		return "", "", false
	}
	return refusal.device, refusal.reason, true
}

func BusyRefusal(items []BusyItem) error {
	if len(items) == 0 {
		return nil
	}
	return IdleRefusal(items[0].MachineID, items[0].Code)
}

// CheckIdleRoster pins fleet membership independently of the filtered list.
// Reserve admission only on nodes whose work can be interrupted.
// An authoritative empty roster needs no node RPC.
// The deadline is below Edge's idleCheckWait, including the final native read.
func CheckIdleRoster[T comparable](until time.Time, roster func() ([]T, error), source func(T) IdleSource, busy func() error, reserve bool) error {
	limit := time.Now().Add(4 * time.Second)
	if !until.IsZero() && until.Before(limit) {
		limit = until
	}
	ctx, cancel := context.WithDeadline(context.Background(), limit)
	defer cancel()
	machines, err := roster()
	if err != nil {
		return err
	}
	if err := busy(); err != nil {
		return err
	}
	targets := make([]IdleSource, len(machines))
	seen := map[string]bool{}
	for i, m := range machines {
		t := source(m)
		if t.refusal != "" {
			return IdleRefusal(t.device, t.refusal)
		}
		if t.peer == nil {
			return IdleRefusal(t.device, "connection_unavailable")
		}
		if seen[t.uid] {
			return IdleRefusal(t.device, "duplicate_node_identity")
		}
		seen[t.uid] = true
		targets[i] = t
	}
	proofs := make([]string, len(targets))
	for _, seal := range []bool{false, true} {
		if ctx.Err() != nil {
			return IdleRefusal("", "idle_check_timed_out")
		}
		var wg sync.WaitGroup
		refusals := make([]string, len(targets))
		for i, t := range targets {
			if t.hosted {
				continue
			}
			wg.Go(func() {
				var response struct {
					Proof string `json:"proof"`
					Held  bool   `json:"held"`
				}
				params := map[string]string{"machine_uid": t.uid}
				if seal {
					params["confirm"] = proofs[i]
				}
				if err := t.peer.Call(ctx, nodeproto.MethodUpdateCheckIdle, params, &response); err != nil {
					refusals[i] = "native_idle_rpc_failed"
					if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
						refusals[i] = "idle_check_timed_out"
					}
					return
				}
				switch {
				case seal && !response.Held:
					refusals[i] = "native_idle_proof_not_confirmed"
				case !seal && response.Proof == "":
					refusals[i] = "native_idle_proof_missing"
				case !seal:
					proofs[i] = response.Proof
				}
			})
		}
		wg.Wait()
		for i, refusal := range refusals {
			if refusal != "" {
				return IdleRefusal(targets[i].device, refusal)
			}
		}
		current, err := roster()
		if err != nil {
			return err
		}
		if !slices.Equal(machines, current) {
			return IdleRefusal("", "device_roster_changed")
		}
		if err := busy(); err != nil {
			return err
		}
		for i, t := range targets {
			if t != source(machines[i]) {
				return IdleRefusal(t.device, "idle_source_changed")
			}
		}
		if !reserve {
			break
		}
	}
	if ctx.Err() != nil {
		return IdleRefusal("", "idle_check_timed_out")
	}
	return nil
}

// UnwaitedCards counts each session's authoritative pending cards (by machine and session): all of them, and those
// that no live turn waits on and restart recovery restores without changing the decision. Display copies never make a
// destination conversation block a restart on their own.
func UnwaitedCards(cards []proto.Interaction) map[[2]string][2]int {
	out := map[[2]string][2]int{}
	for _, ix := range cards {
		if ix.MirrorOf != "" {
			continue // restart interruption is counted from authoritative operations only
		}
		k := [2]string{ix.MachineID, ix.SessionID}
		n := out[k]
		n[0]++
		if ix.UnwaitedAcrossRestart() {
			n[1]++
		}
		out[k] = n
	}
	return out
}

// SessionHost and NodeResume are announced only by nodes which keep
// conversations across a disconnect. A local connection can be resident too.
// Older supervisors without either signal can only be identified on a remote
// slot. Publishing node packages later has no bearing on a Hub restart.
func (m machineActivity) hosted() bool {
	info := m.Info
	return info.Protocol > 0 && (slices.Contains(info.Capabilities, nodeproto.SessionHost) ||
		slices.Contains(info.Capabilities, nodeproto.NodeResume) ||
		!m.Local && m.LocalSlot && info.NodeUpdate)
}

// interrupts is shared by the busy list, precheck and last look. A pane's
// process belongs to the terminal app. A migration still needs its idle proof.
// Work queued by another conversation is durable at the manager (#42059).
func interrupts(s proto.Session, cards [2]int, restart bool) bool {
	if restart && (s.Host == proto.EngineHerdr || s.Host == proto.EngineHerdrCore || s.Host == proto.EngineOrca) {
		return false
	}
	if s.State == proto.StateNeedsYou && waitsOnlyUnwaited(&s, cards) {
		s.State, s.PendingInteractions = "", 0
	}
	s.Queued = s.Queued[:max(0, len(s.Queued)-int(s.QueuedRelayed))]
	s.QueuedRelayed = 0
	return proto.BlocksHubSwitch(s)
}

func (m machineActivity) appendBlockers(out []BusyItem, cards map[[2]string][2]int, lang i18n.Lang) []BusyItem {
	if m.hosted() {
		return out
	}
	// An uncertain computer needs one check. Only name conversations for
	// which we know there is a turn or an unanswered request.
	unknown := false
	for _, rows := range [2][]proto.Session{m.Sessions, m.Archived} {
		for i := range rows {
			row := &rows[i]
			if !interrupts(*row, cards[[2]string{m.ID, row.SessionID}], true) {
				continue
			}
			code := BusyConversationTurn
			if row.Status != proto.StatusWorking {
				if row.State != proto.StateNeedsYou {
					unknown = true
					continue
				}
				code = BusyConversationNeedsYou
			}
			title := agentTitle(*row)
			if title == "" {
				title = updateText(lang, "broadcast_busy")
			}
			out = append(out, BusyItem{MachineID: m.ID, Machine: m.Name, SessionID: row.SessionID, Title: title, Code: code})
		}
	}
	if unknown {
		out = append(out, BusyItem{MachineID: m.ID, Machine: m.Name, Title: updateText(lang, "busy_idle_unconfirmed"), Code: BusyOther})
	}
	return out
}

// waitsOnlyUnwaited: s needs the user only for cards no turn waits on: its turn is not running, nothing blocks its
// terminal, and every card it counts is one from proto.Interaction.UnwaitedAcrossRestart (cards, all and unwaited,
// from UnwaitedCards). A card the manager counts that the hub was not shown keeps it busy.
func waitsOnlyUnwaited(s *proto.Session, cards [2]int) bool {
	all, unwaited := cards[0], cards[1]
	return s.Status != proto.StatusWorking && s.Status != proto.StatusBlocked && unwaited > 0 && unwaited == all &&
		s.PendingInteractions <= unwaited
}
