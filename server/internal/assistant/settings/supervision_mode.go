package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Automatic supervision mode values, in the settings page's order.
const (
	SupervisionModeAll      = "all"
	SupervisionModeOutcomes = "outcomes"
	SupervisionModeOff      = "off"
)

// MaxSupervisionBatchMinutes is the largest assistant.supervision_batch_minutes value.
const MaxSupervisionBatchMinutes = 1440

var SupervisionModes = []string{SupervisionModeAll, SupervisionModeOutcomes, SupervisionModeOff}

// SupervisionModeOf resolves the effective mode. Unset or unknown values fall
// back to the older boolean switch: false is off, otherwise all.
func SupervisionModeOf(mode string, messages *bool) string {
	if contains(SupervisionModes, mode) {
		return mode
	}
	if messages != nil && !*messages {
		return SupervisionModeOff
	}
	return SupervisionModeAll
}

// AutoSupervisionOf reports whether automatic supervision messages are on.
func AutoSupervisionOf(mode string, messages *bool) bool {
	return SupervisionModeOf(mode, messages) != SupervisionModeOff
}

// SupervisionModeValid reports whether mode is one of the supported values.
func SupervisionModeValid(mode string) bool {
	return contains(SupervisionModes, mode)
}

// SupervisionBatchMinutesOf validates the saved optional interval. Zero keeps
// the legacy shared gather and spacing behavior.
func SupervisionBatchMinutesOf(value *int) int {
	if value == nil || *value < 0 || *value > MaxSupervisionBatchMinutes {
		return 0
	}
	return *value
}

// PreparedReversible is the exact restore image of one setting change. The
// root package supplies typed profile accessors because this package must not
// import the root package.
type PreparedReversible[S any] struct {
	Before      any
	After       any
	CheckRaw    any
	RawBefore   json.RawMessage
	RawAfter    json.RawMessage
	RawCheck    json.RawMessage
	RawCurrent  func(S) json.RawMessage
	Current     func(S) any
	Assign      func(*S) error
	Applied     string
	AfterSave   func(context.Context)
	RestoreArgs json.RawMessage
}

// PreparedChange is the package-independent result of validating a setting.
// A nil Apply means the setting was unchanged.
type PreparedChange[S any] struct {
	Summary    string
	CardText   func(i18n.Lang) string
	Apply      func(context.Context) (string, error)
	Reversible *PreparedReversible[S]
}

// PrepareAutoSupervisionMode validates assistant.auto_supervision_mode and
// builds its card, apply and restore image.
func PrepareAutoSupervisionMode[S any](
	raw json.RawMessage,
	currentMode string,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
	current func(S) any,
	write func(*S, string, bool) error,
) (PreparedChange[S], error) {
	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil || !SupervisionModeValid(mode) {
		return PreparedChange[S]{}, errors.New("value must be all, outcomes or off")
	}
	if mode == currentMode {
		return PreparedChange[S]{Summary: "assistant.auto_supervision_mode is unchanged"}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	name := func(l i18n.Lang, m string) string {
		return i18n.T(l, "assistant-settings_tool.auto_supervision_mode_"+m)
	}
	on := mode != SupervisionModeOff
	applied := fmt.Sprintf("assistant.auto_supervision_mode is %s now (applied at once; what the new mode drops is withdrawn, nothing withdrawn is replayed).", mode)
	assign := func(v *S) error { return write(v, mode, on) }
	return PreparedChange[S]{
		CardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_auto_supervision_mode", i18n.Args{"before": name(l, currentMode), "after": name(l, mode)})
		},
		Apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			return applied, nil
		},
		Reversible: &PreparedReversible[S]{
			Before:  currentMode,
			After:   mode,
			Current: current,
			Assign:  assign,
			Applied: applied,
		},
	}, nil
}

// PrepareSupervisionBatchMinutes validates assistant.supervision_batch_minutes
// and builds its card, apply and restore image.
func PrepareSupervisionBatchMinutes[S any](
	raw json.RawMessage,
	before int,
	lang i18n.Lang,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
	afterSave func(context.Context),
	current func(S) any,
	write func(*S, int) error,
) (PreparedChange[S], error) {
	var input *int
	if err := json.Unmarshal(raw, &input); err != nil || input == nil || *input < 0 || *input > MaxSupervisionBatchMinutes {
		return PreparedChange[S]{}, i18n.Err("assistant-settings_tool.bad_supervision_batch_minutes")
	}
	value := *input
	if value == before {
		return PreparedChange[S]{Summary: i18n.T(lang, "assistant-settings_tool.supervision_batch_minutes_unchanged")}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	savedMsg := i18n.T(lang, "assistant-settings_tool.supervision_batch_minutes_saved", i18n.Args{"value": value})
	assign := func(v *S) error { return write(v, value) }
	return PreparedChange[S]{
		CardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_supervision_batch_minutes", i18n.Args{"before": before, "after": value})
		},
		Apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			if afterSave != nil {
				afterSave(ctx)
			}
			return savedMsg, nil
		},
		Reversible: &PreparedReversible[S]{
			Before:    before,
			After:     value,
			Current:   current,
			Assign:    assign,
			Applied:   savedMsg,
			AfterSave: afterSave,
		},
	}, nil
}

// PrepareAutoSupervisionMessages prepares the older boolean switch. A true
// value resolves to all; false resolves to off and withdraws waiting signals.
func PrepareAutoSupervisionMessages[S any](
	ctx context.Context,
	raw json.RawMessage,
	currentMode string,
	currentOn bool,
	currentPair func(S) any,
	write func(*S, bool) error,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
) (PreparedChange[S], error) {
	var on bool
	if err := json.Unmarshal(raw, &on); err != nil {
		return PreparedChange[S]{}, errors.New("value must be true or false")
	}
	if on == currentOn {
		return PreparedChange[S]{Summary: "assistant.auto_supervision_messages is unchanged"}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	applied := fmt.Sprintf("assistant.auto_supervision_messages is %v now (settingsChanged applies the switch at once; turning it off withdraws what waited, turning it on replays nothing).", on)
	assign := func(v *S) error { return write(v, on) }
	return PreparedChange[S]{
		CardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_auto_supervision_messages", i18n.Args{
				"before": i18n.T(l, word[currentOn]), "after": i18n.T(l, word[on]),
			})
		},
		Apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			return applied, nil
		},
		Reversible: &PreparedReversible[S]{
			Before:      currentOn,
			After:       on,
			Current:     currentPair,
			Assign:      assign,
			Applied:     applied,
			RestoreArgs: autoSupervisionRestoreArgs(currentMode),
		},
	}, nil
}

func autoSupervisionRestoreArgs(mode string) json.RawMessage {
	if mode != SupervisionModeOutcomes {
		return nil
	}
	raw, _ := json.Marshal(map[string]any{
		"action": "set", "key": "assistant.auto_supervision_mode", "value": mode,
	})
	return raw
}

// PrepareReversibleBoolSetting prepares the two legacy boolean settings that
// distinguish an explicit default from an unset pointer. The root supplies
// the administrator switch state and typed profile accessors.
func PrepareReversibleBoolSetting[S any](
	ctx context.Context,
	raw json.RawMessage,
	auto bool,
	defaultValue bool,
	current bool,
	beforeRaw json.RawMessage,
	unchanged string,
	card func(l i18n.Lang, before, after string) string,
	readRaw func(S) json.RawMessage,
	write func(*S, *bool) error,
	applied string,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
) (PreparedChange[S], error) {
	var next *bool
	if err := json.Unmarshal(raw, &next); err != nil {
		return PreparedChange[S]{}, errors.New("value must be true or false")
	}
	if next == nil && !auto {
		next = new(bool)
	}
	after := defaultValue
	if next != nil {
		after = *next
	}
	if auto {
		if bytes.Equal(beforeRaw, SettingJSON(next)) {
			return PreparedChange[S]{Summary: unchanged}, nil
		}
	} else if after == current {
		return PreparedChange[S]{Summary: unchanged}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	message := fmt.Sprintf(applied, after)
	assign := func(v *S) error { return write(v, next) }
	return PreparedChange[S]{
		CardText: func(l i18n.Lang) string {
			return card(l, i18n.T(l, word[current]), i18n.T(l, word[after]))
		},
		Apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			return message, nil
		},
		Reversible: &PreparedReversible[S]{
			RawBefore: beforeRaw,
			RawAfter:  SettingJSON(next),
			RawCurrent: func(v S) json.RawMessage {
				return readRaw(v)
			},
			Assign:  assign,
			Applied: message,
		},
	}, nil
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
