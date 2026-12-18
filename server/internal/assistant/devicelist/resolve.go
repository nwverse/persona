package devicelist

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// DeviceFromSummary converts an in-process devices.Summary into an assistantwire.Device.
func DeviceFromSummary(m devices.Summary) assistantwire.Device {
	return assistantwire.Device{
		ID:             m.ID,
		Name:           m.Name,
		Kind:           m.Kind,
		SSHHost:        m.SSHHost,
		Home:           m.Home,
		DataDir:        m.DataDir,
		HomeReal:       m.HomeReal,
		Online:         m.Online,
		Reachable:      m.Reachable,
		RepoAdapters:   m.RepoAdapters,
		TodoCreationID: m.TodoCreationID,
	}
}

// IsInventoryTransient reports whether an inventory fetch failure is transient (such as a hub bus
// disconnect, RPC transport drop, or timeout) and must not be collapsed into a missing configuration.
func IsInventoryTransient(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, botcard.ErrDeviceInventoryUnavailable) ||
		errors.Is(err, bus.ErrOffline) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, rpc.ErrClosed) ||
		errors.Is(err, rpc.ErrNotSent) {
		return true
	}
	return botcard.IsInboundTransient(err)
}

// Lookup resolves machine id preferring in-process local devices before falling back to the hub
// inventory. Hub inventory errors are preserved as botcard.ErrDeviceInventoryUnavailable instead of
// being swallowed into an empty list.
func Lookup(
	ctx context.Context,
	id string,
	local func(string) (devices.Summary, bool),
	fetch func(context.Context) ([]assistantwire.Device, error),
) (assistantwire.Device, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return assistantwire.Device{}, false, nil
	}
	if local != nil {
		if m, ok := local(id); ok {
			return DeviceFromSummary(m), true, nil
		}
	}
	if fetch == nil {
		return assistantwire.Device{}, false, nil
	}
	list, err := fetch(ctx)
	for _, d := range list {
		if d.ID == id {
			return d, true, nil
		}
	}
	if err != nil {
		return assistantwire.Device{}, false, fmt.Errorf("%w: %w", botcard.ErrDeviceInventoryUnavailable, err)
	}
	return assistantwire.Device{}, false, nil
}

// ResolveTargetMachine picks the target machine for a chat route while preserving explicit bindings,
// space isolation boundaries, and transient inventory errors.
//
// Rules:
//   - An explicit binding (explicitMachine != "") never drifts to fallbacks.
//   - Without an explicit binding, the route inherits primaryMachine.
//   - Only when allowFallback is true (unpinned, non-sensitive ordinary space) and the primary machine
//     is confirmed offline/unreachable or absent from a complete inventory, fallbacks are tried in order
//     for the first online/reachable backup that satisfies spaceNodeOK.
//   - Sensitive spaces (allowFallback == false) stay strictly fail-closed.
//   - Transient inventory failures are returned verbatim (wrapped with ErrDeviceInventoryUnavailable),
//     never converted into ErrNoAssistantMachine.
func ResolveTargetMachine(
	ctx context.Context,
	explicitMachine, primaryMachine string,
	fallbacks []string,
	allowFallback bool,
	spaceNodeOK func(string) bool,
	lookup func(context.Context, string) (assistantwire.Device, bool, error),
) (assistantwire.Device, error) {
	explicitMachine = strings.TrimSpace(explicitMachine)
	primaryMachine = strings.TrimSpace(primaryMachine)
	if explicitMachine != "" {
		d, ok, err := lookup(ctx, explicitMachine)
		if err != nil {
			return assistantwire.Device{}, err
		}
		if !ok {
			return assistantwire.Device{}, botcard.ErrNoAssistantMachine
		}
		return d, nil
	}

	var primary assistantwire.Device
	var primaryOK bool
	var primaryErr error
	if primaryMachine != "" {
		primary, primaryOK, primaryErr = lookup(ctx, primaryMachine)
		if primaryErr != nil {
			return assistantwire.Device{}, primaryErr
		}
		if primaryOK && (primary.Online || primary.Reachable || !allowFallback) {
			return primary, nil
		}
	}

	if allowFallback {
		var seen []string
		if primaryMachine != "" {
			seen = append(seen, primaryMachine)
		}
		var lastErr error
		for _, raw := range fallbacks {
			fb := strings.TrimSpace(raw)
			if fb == "" || slices.Contains(seen, fb) {
				continue
			}
			seen = append(seen, fb)
			d, ok, err := lookup(ctx, fb)
			if err != nil {
				lastErr = err
				continue
			}
			if !ok || (!d.Online && !d.Reachable) {
				continue
			}
			if spaceNodeOK != nil && !spaceNodeOK(d.ID) {
				continue
			}
			return d, nil
		}
		if primaryOK {
			return primary, nil
		}
		if lastErr != nil {
			return assistantwire.Device{}, lastErr
		}
	}

	if primaryOK {
		return primary, nil
	}
	return assistantwire.Device{}, botcard.ErrNoAssistantMachine
}

// FormatUndeliveredAlert formats a low-noise structured alert for the owner and main conversation
// when an inbound Lark message could not be delivered after recovery and retries.
func FormatUndeliveredAlert(lang i18n.Lang, chatID, threadID, messageID, space, code string) (title, body string) {
	title = i18n.T(lang, "assistant-feishu.undelivered_alert_title")
	body = i18n.T(lang, "assistant-feishu.undelivered_alert_body", i18n.Args{
		"chat_id":    cmp.Or(strings.TrimSpace(chatID), "-"),
		"thread_id":  cmp.Or(strings.TrimSpace(threadID), "-"),
		"message_id": cmp.Or(strings.TrimSpace(messageID), "-"),
		"space":      cmp.Or(strings.TrimSpace(space), "-"),
		"code":       cmp.Or(strings.TrimSpace(code), "delivery_failed"),
	})
	return title, body
}

// PickChannelStartMachine chooses the starting machine for an inbound channel message from explicit
// or candidate machine preferences, preferring a reachable explicit machine or a recommended candidate.
func PickChannelStartMachine(
	devices []assistantwire.Device,
	requested string,
	candidatesList []string,
	named func([]assistantwire.Device, string) (assistantwire.Device, bool),
	dedicated func(string) bool,
	managed func(string) bool,
	recommend func(func(assistantwire.Device) bool) (assistantwire.Device, bool),
) string {
	if id := strings.TrimSpace(requested); id != "" {
		if machine, found := named(devices, id); found && machine.Reachable {
			return machine.ID
		}
	}
	candidates := make(map[string]bool, len(candidatesList))
	var unmeasured string
	for _, raw := range candidatesList {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		machine, found := named(devices, id)
		if !found || !machine.Reachable || (dedicated != nil && dedicated(machine.ID)) {
			continue
		}
		candidates[machine.ID] = true
		if managed != nil && !managed(machine.ID) && unmeasured == "" {
			unmeasured = machine.ID
		}
	}
	if len(candidates) > 0 && recommend != nil {
		if machine, found := recommend(func(d assistantwire.Device) bool { return candidates[d.ID] }); found {
			return machine.ID
		}
	}
	return unmeasured
}

// CheckAgentTarget returns a localized user-facing error if sess cannot accept an inbound chat turn.
func CheckAgentTarget(l i18n.Lang, sess proto.Session, stopped bool) error {
	if sess.SourceKind != "" && (sess.Capabilities == nil || !sess.Capabilities.Send) {
		return botcard.WrapUserError("agent_read_only", i18n.T(l, "assistant-feishu.agent_read_only", i18n.Args{"reason": sess.ReadOnlyReason}))
	}
	if stopped {
		return botcard.WrapUserError("agent_stopped", i18n.T(l, "assistant-feishu.agent_stopped"))
	}
	return nil
}
