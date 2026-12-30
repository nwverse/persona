package taskapp

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ForwardBinding is an active task session considered for delivery.
type ForwardBinding struct {
	MachineID, SessionID string
	LinkedAt             time.Time
}

// LatestForwardSession resolves the newest live binding, keeping the newest
// stopped one only if no live binding is available. An unavailable listing
// is distinct from a confirmed missing session during recovery.
func LatestForwardSession(ctx context.Context, active []ForwardBinding, reachable func(string) bool, sessions func(context.Context, string) ([]proto.Session, error), eligible ...func(proto.Session) bool) (session proto.Session, found bool, reason string, unreachable bool) {
	if len(active) == 0 {
		return proto.Session{}, false, "no bound agent on to-do", false
	}
	// Later bindings win ties.
	slices.Reverse(active)
	slices.SortStableFunc(active, func(a, b ForwardBinding) int { return b.LinkedAt.Compare(a.LinkedAt) })
	machineCache := map[string][]proto.Session{}
	machineErr := map[string]error{}
	var firstStopped *proto.Session
	var lastReason string

	for _, a := range active {
		if !reachable(a.MachineID) {
			if lastReason == "" {
				lastReason = fmt.Sprintf("machine %s is offline", a.MachineID)
			}
			continue
		}
		list, cached := machineCache[a.MachineID]
		if !cached {
			var err error
			list, err = sessions(ctx, a.MachineID)
			machineCache[a.MachineID], machineErr[a.MachineID] = list, err
		}
		if machineErr[a.MachineID] != nil {
			if lastReason == "" {
				lastReason = fmt.Sprintf("machine %s unreachable: %v", a.MachineID, machineErr[a.MachineID])
			}
			continue
		}
		var matched *proto.Session
		for i := range list {
			if list[i].SessionID == a.SessionID {
				sess := list[i]
				sess.MachineID = a.MachineID
				matched = &sess
				break
			}
		}
		if matched == nil {
			if lastReason == "" {
				lastReason = fmt.Sprintf("bound session %s/%s not found", a.MachineID, textfmt.Short(a.SessionID))
			}
			continue
		}
		if len(eligible) > 0 && !eligible[0](*matched) {
			continue
		}
		stopped := matched.Status == proto.StatusOffline || matched.ReadOnlyReason == "stopped"
		if !stopped {
			return *matched, true, "", false
		}
		if firstStopped == nil {
			firstStopped = matched
		}
	}
	if firstStopped != nil {
		return *firstStopped, true, "", false
	}
	if lastReason == "" {
		lastReason = "no usable bound agent"
	}
	return proto.Session{}, false, lastReason, machineErr[active[0].MachineID] != nil
}
