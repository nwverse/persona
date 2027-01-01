package settings

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ParseMachineIDValue validates a persona_settings value for assistant.machine_id.
func ParseMachineIDValue(raw json.RawMessage) (string, error) {
	var id string
	if err := json.Unmarshal(raw, &id); err != nil {
		return "", i18n.Err("assistant-settings_tool.bad_machine_id")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", i18n.Err("assistant-settings_tool.bad_machine_id")
	}
	return id, nil
}

// PreservedMainMachine returns the main conversation's routing machine to pin before changing MachineID.
// Keeping the legacy route while its inventory is missing is a routing hint only; nodes still attest execution.
func PreservedMainMachine(confirmed, beforeMain, beforeMachine string, changingMachine bool) string {
	if confirmed == "" && beforeMain != "" && changingMachine {
		return beforeMachine
	}
	return confirmed
}

func writeAvailableComputers(b *strings.Builder, devices []assistantwire.Device) {
	if len(devices) == 0 {
		return
	}
	b.WriteString("available computers:\n")
	for _, d := range devices {
		fmt.Fprintf(b, "- %s (%s, %s)\n", d.ID, cmp.Or(d.Name, d.ID), assistantwire.ConnectionState(d))
	}
}

// FormatMachineIDGet formats the get response for assistant.machine_id.
func FormatMachineIDGet(currentMachine, defaultLauncher, mainSession, mainMachine string, devices []assistantwire.Device) string {
	var b strings.Builder
	fmt.Fprintf(&b, "now: %s\n", cmp.Or(strings.TrimSpace(currentMachine), "(none)"))
	if launcher := strings.TrimSpace(defaultLauncher); launcher != "" {
		fmt.Fprintf(&b, "default launcher: %s\n", launcher)
	}
	if strings.TrimSpace(mainSession) != "" {
		fmt.Fprintf(&b, "main conversation computer: %s\n", cmp.Or(strings.TrimSpace(mainMachine), "(none)"))
	}
	writeAvailableComputers(&b, devices)
	return b.String()
}

// FormatMachineFallbacksGet formats the get response for assistant.machine_fallbacks.
func FormatMachineFallbacksGet(fallbacks []string, minutes int, devices []assistantwire.Device) string {
	var b strings.Builder
	if len(fallbacks) == 0 {
		b.WriteString("now: [] (off: automatic cross-machine failover is disabled)\n")
	} else {
		raw, _ := json.Marshal(fallbacks)
		fmt.Fprintf(&b, "now: %s (threshold: %d minutes)\n", raw, minutes)
	}
	writeAvailableComputers(&b, devices)
	return b.String()
}

// MachineIDCardCoreText renders the stable core confirmation proposal naming both computers and placement scope.
func MachineIDCardCoreText(l i18n.Lang, beforeLabel, afterLabel string) string {
	return i18n.T(l, "assistant-settings_tool.change_machine_id", i18n.Args{
		"before": beforeLabel,
		"after":  afterLabel,
	})
}

// MachineIDCardNote renders transient advisory warnings (offline target, missing default launcher) shown on the card
// without making stale-write verification fail when the target computer comes online before confirmation.
func MachineIDCardNote(l i18n.Lang, afterLabel string, targetOffline bool, missingLauncher string) string {
	var notes []string
	if targetOffline {
		notes = append(notes, i18n.T(l, "assistant-settings_tool.machine_id_target_offline", i18n.Args{
			"after": afterLabel,
		}))
	}
	if launcher := strings.TrimSpace(missingLauncher); launcher != "" {
		notes = append(notes, i18n.T(l, "assistant-settings_tool.machine_id_missing_launcher", i18n.Args{
			"after":    afterLabel,
			"launcher": launcher,
		}))
	}
	return strings.Join(notes, "\n")
}

// AppendCardNote appends a non-empty advisory note onto summary on a new line.
func AppendCardNote(summary, note string) string {
	if note == "" {
		return summary
	}
	return summary + "\n" + note
}

// AppendCardNoteFunc evaluates noteFn in l when non-nil and appends any non-empty advisory onto summary.
func AppendCardNoteFunc(summary string, noteFn func(i18n.Lang) string, l i18n.Lang) string {
	if noteFn == nil {
		return summary
	}
	return AppendCardNote(summary, noteFn(l))
}

// CardSummaryWithNote appends noteFn onto summary only when the setting is non-sensitive.
func CardSummaryWithNote(summary string, sensitive bool, noteFn func(i18n.Lang) string, l i18n.Lang) string {
	if sensitive {
		return summary
	}
	return AppendCardNoteFunc(summary, noteFn, l)
}

// MachineIDCardText renders the full localized owner confirmation card text for changing assistant.machine_id.
func MachineIDCardText(l i18n.Lang, beforeLabel, afterLabel string, targetOffline bool, missingLauncher string) string {
	return AppendCardNote(MachineIDCardCoreText(l, beforeLabel, afterLabel), MachineIDCardNote(l, afterLabel, targetOffline, missingLauncher))
}

// MachineIDCardDiff builds the structured diff shown on the assistant.machine_id confirmation card.
// Group.Note carries the placement scope and any transient offline/missing-launcher advisories so Web, iOS, and
// Android (which hide plain Summary when settings_diff is present) still show them without affecting proposal/digest.
func MachineIDCardDiff(l i18n.Lang, beforeLabel, afterLabel string, targetOffline bool, missingLauncher string) *CardDiff {
	note := AppendCardNote(
		i18n.T(l, "assistant-settings_tool.machine_id_scope_note", i18n.Args{"after": afterLabel}),
		MachineIDCardNote(l, afterLabel, targetOffline, missingLauncher),
	)
	return NewCardDiff(l, []CardDiffGroup{{
		Title:  i18n.T(l, "assistant-settings_tool.title_machine_id"),
		Note:   note,
		Fields: []CardDiffField{DiffField(DiffLabel(l, "host"), beforeLabel, afterLabel)},
	}})
}

// MachineIDHost carries the narrow root callbacks needed to prepare and persist assistant.machine_id.
type MachineIDHost[P any] struct {
	lookupDevice    func(context.Context, string) (assistantwire.Device, bool)
	readBefore      func(context.Context) (beforeMachine, beforeMain, mainMachine string, readable bool)
	unreadErr       error
	hasStore        func() bool
	launcherNow     func(context.Context) string
	missingLauncher func(context.Context, string, string) string
	machineNames    func(context.Context, []string) map[string]string
	lang            func(context.Context) i18n.Lang
	assignFor       func(target, launcher, beforeMain, mainMachine string) func(*P) error
	save            func(context.Context, func(*P) error) error
	onChanged       func(context.Context)
}

// NewMachineIDHost constructs a MachineIDHost from root service callbacks.
func NewMachineIDHost[P any](
	lookupDevice func(context.Context, string) (assistantwire.Device, bool),
	readBefore func(context.Context) (beforeMachine, beforeMain, mainMachine string, readable bool),
	unreadErr error,
	hasStore func() bool,
	launcherNow func(context.Context) string,
	missingLauncher func(context.Context, string, string) string,
	machineNames func(context.Context, []string) map[string]string,
	lang func(context.Context) i18n.Lang,
	assignFor func(target, launcher, beforeMain, mainMachine string) func(*P) error,
	save func(context.Context, func(*P) error) error,
	onChanged func(context.Context),
) MachineIDHost[P] {
	return MachineIDHost[P]{
		lookupDevice: lookupDevice, readBefore: readBefore, unreadErr: unreadErr, hasStore: hasStore,
		launcherNow: launcherNow, missingLauncher: missingLauncher, machineNames: machineNames,
		lang: lang, assignFor: assignFor, save: save, onChanged: onChanged,
	}
}

// MachineIDGet builds the persona_settings get handler for assistant.machine_id.
func MachineIDGet(read func(context.Context) (currentMachine, defaultLauncher, mainSession, mainMachine string, devices []assistantwire.Device)) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		cur, launcher, mainSess, mainMach, devs := read(ctx)
		return FormatMachineIDGet(cur, launcher, mainSess, mainMach, devs), nil
	}
}

// MachineIDSet builds the persona_settings set handler for assistant.machine_id.
func MachineIDSet[P, C any](
	h MachineIDHost[P],
	adapt func(summary string, cardText, cardNote func(i18n.Lang) string, cardDiff func(i18n.Lang) *CardDiff, details json.RawMessage, digest, applied string, assign func(*P) error, apply func(context.Context) (string, error)) C,
) func(context.Context, json.RawMessage) (C, error) {
	return func(ctx context.Context, raw json.RawMessage) (C, error) {
		return PrepareMachineID(ctx, raw, h, adapt)
	}
}

// PrepareMachineID validates and prepares a persona_settings change to assistant.machine_id,
// reusing the host's PUT /api/v1/assistant validation and persistence callbacks.
func PrepareMachineID[P, C any](
	ctx context.Context,
	raw json.RawMessage,
	h MachineIDHost[P],
	adapt func(summary string, cardText, cardNote func(i18n.Lang) string, cardDiff func(i18n.Lang) *CardDiff, details json.RawMessage, digest, applied string, assign func(*P) error, apply func(context.Context) (string, error)) C,
) (C, error) {
	var zero C
	id, err := ParseMachineIDValue(raw)
	if err != nil {
		return zero, err
	}
	targetDev, ok := h.lookupDevice(ctx, id)
	if !ok {
		return zero, i18n.Err("assistant-settings_tool.machine_id_unknown_machine", i18n.Args{"machine": id})
	}
	beforeMachine, beforeMain, mainMachine, readable := h.readBefore(ctx)
	if !readable {
		return zero, h.unreadErr
	}
	if beforeMachine == id {
		return adapt(i18n.T(h.lang(ctx), "assistant-settings_tool.machine_id_unchanged"), nil, nil, nil, nil, "", "", nil, nil), nil
	}
	if !h.hasStore() {
		return zero, errors.New("no database on this hub")
	}
	targetOffline := !targetDev.Online && !targetDev.Reachable
	launcher := h.launcherNow(ctx)
	probeLauncher := launcher
	if batchLauncher, hasBatchLauncher := BatchTargetLauncher(ctx); hasBatchLauncher {
		probeLauncher = batchLauncher
		if batchLauncher != "" {
			launcher = batchLauncher
		}
	}
	var missingLauncher string
	if !targetOffline && probeLauncher != "" {
		missingLauncher = h.missingLauncher(ctx, id, probeLauncher)
	}
	nameIDs := []string{id}
	if beforeMachine != "" {
		nameIDs = []string{beforeMachine, id}
	}
	namesByID := h.machineNames(ctx, nameIDs)
	show := func(l i18n.Lang, machineID string) string {
		if machineID == "" {
			return i18n.T(l, "assistant-settings_tool.none")
		}
		return cmp.Or(namesByID[machineID], machineID)
	}
	assign := h.assignFor(id, launcher, beforeMain, mainMachine)
	savedMsg := i18n.T(h.lang(ctx), "assistant-settings_tool.machine_id_saved", i18n.Args{"value": show(h.lang(ctx), id)})
	details, _ := json.Marshal(map[string]string{"before": beforeMachine, "after": id})
	digest := ProposalDigest(MachineIDKey, "set", beforeMachine, id)
	cardText := func(l i18n.Lang) string {
		return MachineIDCardCoreText(l, show(l, beforeMachine), show(l, id))
	}
	cardNote := func(l i18n.Lang) string {
		return MachineIDCardNote(l, show(l, id), targetOffline, missingLauncher)
	}
	cardDiff := func(l i18n.Lang) *CardDiff {
		return MachineIDCardDiff(l, show(l, beforeMachine), show(l, id), targetOffline, missingLauncher)
	}
	apply := func(ctx context.Context) (string, error) {
		if err := h.save(ctx, assign); err != nil {
			return "", err
		}
		h.onChanged(ctx)
		return savedMsg, nil
	}
	return adapt("", cardText, cardNote, cardDiff, details, digest, savedMsg, assign, apply), nil
}

// PrepareMachineFallbackMinutes validates and prepares a change to assistant.machine_fallback_minutes.
func PrepareMachineFallbackMinutes[P, C any](
	ctx context.Context,
	raw json.RawMessage,
	valid func(int) bool,
	before int,
	hasStore bool,
	lang i18n.Lang,
	setField func(*P, int),
	save func(context.Context, func(*P) error) error,
	onChanged func(context.Context),
	adapt func(summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), before, after int, assign func(*P) error, savedMsg string) C,
) (C, error) {
	var zero C
	var minutes *int
	if err := json.Unmarshal(raw, &minutes); err != nil || minutes == nil || !valid(*minutes) {
		return zero, i18n.Err("assistant-settings_tool.bad_machine_fallback_minutes")
	}
	value := *minutes
	if before == value {
		return adapt(i18n.T(lang, "assistant-settings_tool.machine_fallback_minutes_unchanged"), nil, nil, 0, 0, nil, ""), nil
	}
	if !hasStore {
		return zero, errors.New("no database on this hub")
	}
	savedMsg := i18n.T(lang, "assistant-settings_tool.machine_fallback_minutes_saved", i18n.Args{"value": value})
	assign := func(v *P) error { setField(v, value); return nil }
	cardText := func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_machine_fallback_minutes", i18n.Args{"before": before, "after": value})
	}
	apply := func(ctx context.Context) (string, error) {
		if err := save(ctx, assign); err != nil {
			return "", err
		}
		onChanged(ctx)
		return savedMsg, nil
	}
	return adapt("", cardText, apply, before, value, assign, savedMsg), nil
}
