package schedule

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/readiness"
)

// hostDefaults supplies safe zero implementations of the ports the scheduler asks through Host when a test host
// embeds a nil Host interface. When a real Host is embedded, calls delegate to it, so a host's own scripting wins.
type hostDefaults struct {
	Host
}

func (d hostDefaults) DirectionClearInProgress(ctx context.Context, machine, session string) bool {
	if d.Host != nil {
		return d.Host.DirectionClearInProgress(ctx, machine, session)
	}
	return false
}
func (d hostDefaults) RefusalStops(ctx context.Context, machine, session string) bool {
	if d.Host != nil {
		return d.Host.RefusalStops(ctx, machine, session)
	}
	return false
}

func (d hostDefaults) IsDirectionLeader(ctx context.Context, sessionID string) bool {
	if d.Host != nil {
		return d.Host.IsDirectionLeader(ctx, sessionID)
	}
	return false
}
func (d hostDefaults) UnassignedDirectionTodos(ctx context.Context, lead string) string {
	if d.Host != nil {
		return d.Host.UnassignedDirectionTodos(ctx, lead)
	}
	return ""
}

func (d hostDefaults) MachineFallbackConfig(ctx context.Context) ([]string, time.Duration) {
	if d.Host != nil {
		return d.Host.MachineFallbackConfig(ctx)
	}
	return nil, 0
}
func (d hostDefaults) MachinePhysicallyOffline(ctx context.Context, machine string) bool {
	if d.Host != nil {
		return d.Host.MachinePhysicallyOffline(ctx, machine)
	}
	return false
}
func (d hostDefaults) MachinePhysicallyOnline(ctx context.Context, machine string) bool {
	if d.Host != nil {
		return d.Host.MachinePhysicallyOnline(ctx, machine)
	}
	return false
}
func (d hostDefaults) MachineOfflineSince(machine string) (time.Time, bool) {
	if d.Host != nil {
		return d.Host.MachineOfflineSince(machine)
	}
	return time.Time{}, false
}

func (d hostDefaults) ReadinessAssess(ctx context.Context, probe bool, wait time.Duration) readiness.Readiness {
	if d.Host != nil {
		return d.Host.ReadinessAssess(ctx, probe, wait)
	}
	return readiness.Readiness{Mode: readiness.ReadinessFull}
}
func (d hostDefaults) RoutinesWaiting(ctx context.Context, on bool) bool {
	if d.Host != nil {
		return d.Host.RoutinesWaiting(ctx, on)
	}
	return false
}
func (d hostDefaults) MainConversationID(ctx context.Context) string {
	if d.Host != nil {
		return d.Host.MainConversationID(ctx)
	}
	return ""
}
func (d hostDefaults) SpaceRedacts(ctx context.Context, space string) bool {
	if d.Host != nil {
		return d.Host.SpaceRedacts(ctx, space)
	}
	return false
}
func (d hostDefaults) AppendFeedNotice(ctx context.Context, conversation, text string) error {
	if d.Host != nil {
		return d.Host.AppendFeedNotice(ctx, conversation, text)
	}
	return nil
}

func (d hostDefaults) EnsureScheduledTodos(ctx context.Context) error {
	if d.Host != nil {
		return d.Host.EnsureScheduledTodos(ctx)
	}
	return nil
}
func (d hostDefaults) ScheduledTodo(id string) (ScheduledTodo, bool) {
	if d.Host != nil {
		return d.Host.ScheduledTodo(id)
	}
	return nil, false
}
func (d hostDefaults) CanSuperviseScheduledTodo(ctx context.Context, self, id string) bool {
	if d.Host != nil {
		return d.Host.CanSuperviseScheduledTodo(ctx, self, id)
	}
	return false
}
func (d hostDefaults) ScheduledTodoAgent(id string) (machine, session string) {
	if d.Host != nil {
		return d.Host.ScheduledTodoAgent(id)
	}
	return "", ""
}
func (d hostDefaults) SignalScheduledCheck(todoID, report, key, detail string, at time.Time, minutes int64, machine, session string) {
	if d.Host != nil {
		d.Host.SignalScheduledCheck(todoID, report, key, detail, at, minutes, machine, session)
	}
}
func (d hostDefaults) BackfillScheduledReview(ctx context.Context, todoID string, at time.Time, note, verdict string) error {
	if d.Host != nil {
		return d.Host.BackfillScheduledReview(ctx, todoID, at, note, verdict)
	}
	return nil
}
func (d hostDefaults) RaiseScheduledDecision(ctx context.Context, supervisor string, args json.RawMessage) error {
	if d.Host != nil {
		return d.Host.RaiseScheduledDecision(ctx, supervisor, args)
	}
	return nil
}
func (d hostDefaults) SavedPermissionPolicy(ctx context.Context) string {
	if d.Host != nil {
		return d.Host.SavedPermissionPolicy(ctx)
	}
	return ""
}
func (d hostDefaults) ResolveScheduledTodoSupervisor(ctx context.Context, id string) string {
	if d.Host != nil {
		return d.Host.ResolveScheduledTodoSupervisor(ctx, id)
	}
	return ""
}
func (d hostDefaults) TaskOrigins(ctx context.Context) (map[string]TaskOrigin, bool) {
	if d.Host != nil {
		return d.Host.TaskOrigins(ctx)
	}
	return map[string]TaskOrigin{}, true
}
func (d hostDefaults) ScheduledAskAfterOverride() time.Duration {
	if d.Host != nil {
		return d.Host.ScheduledAskAfterOverride()
	}
	return 0
}

func (d hostDefaults) DispatchOverlapTodo(err error) (string, bool) {
	if d.Host != nil {
		return d.Host.DispatchOverlapTodo(err)
	}
	return "", false
}
