package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// PrepareBoolSetting validates and prepares the standard boolean settings
// used by the assistant profile. The root owns the profile type, persistence
// and settings-change notification.
func PrepareBoolSetting[S any](
	ctx context.Context,
	raw json.RawMessage,
	current func(context.Context) bool,
	unchanged string,
	card func(l i18n.Lang, before, after string) string,
	read func(S) any,
	write func(*S, bool),
	applied string,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
) (PreparedChange[S], error) {
	var on bool
	if err := json.Unmarshal(raw, &on); err != nil {
		return PreparedChange[S]{}, errors.New("value must be true or false")
	}
	before := current(ctx)
	if on == before {
		return PreparedChange[S]{summary: unchanged}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	message := fmt.Sprintf(applied, on)
	assign := func(v *S) error { write(v, on); return nil }
	return PreparedChange[S]{
		cardText: func(l i18n.Lang) string {
			return card(l, i18n.T(l, word[before]), i18n.T(l, word[on]))
		},
		apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			return message, nil
		},
		reversible: &PreparedReversible[S]{
			before:  before,
			after:   on,
			current: read,
			assign:  assign,
			applied: message,
		},
	}, nil
}

// PrepareAdoptedFoldChange builds a PreparedChange for assistant.main_background_folded after shared timeline
// takeover, using the caller's atomic layout+profile commit function and optional batch row stager.
func PrepareAdoptedFoldChange[S any](
	unchanged bool,
	before, after bool,
	hasStore bool,
	card func(l i18n.Lang, before, after string) string,
	assign func(*S) error,
	applied string,
	commit func(context.Context) error,
) (PreparedChange[S], error) {
	if unchanged {
		return PreparedChange[S]{summary: "assistant.main_background_folded is unchanged"}, nil
	}
	if !hasStore {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	message := fmt.Sprintf(applied, after)
	applyFn := func(ctx context.Context) (string, error) {
		if err := commit(ctx); err != nil {
			return "", err
		}
		return message, nil
	}
	return PreparedChange[S]{
		cardText: func(l i18n.Lang) string {
			return card(l, i18n.T(l, word[before]), i18n.T(l, word[after]))
		},
		apply: applyFn,
		reversible: &PreparedReversible[S]{
			rawBefore: SettingJSON(before),
			rawAfter:  SettingJSON(after),
			assign:    assign,
			applied:   message,
		},
	}, nil
}

// AdoptedFoldInput carries the layout-side fold preparation result into PrepareBackgroundFoldSetting.
type AdoptedFoldInput struct {
	adopted   bool
	unchanged bool
	before    bool
	after     bool
	changed   bool
	layoutKey string
	layoutRaw json.RawMessage
	stored    json.RawMessage
	publish   func(context.Context)
}

// NewAdoptedFoldInput builds an AdoptedFoldInput for PrepareBackgroundFoldSetting.
func NewAdoptedFoldInput(adopted, unchanged, before, after, changed bool, layoutKey string, layoutRaw, stored json.RawMessage, publish func(context.Context)) AdoptedFoldInput {
	return AdoptedFoldInput{
		adopted: adopted, unchanged: unchanged, before: before, after: after, changed: changed,
		layoutKey: layoutKey, layoutRaw: layoutRaw, stored: stored, publish: publish,
	}
}

// PrepareBackgroundFoldSetting prepares persona_settings writes to assistant.main_background_folded, routing
// adopted public-owner writes through atomic layout+profile commit and delegating unadopted writes to the
// legacy reversible bool helper.
func PrepareBackgroundFoldSetting[S, Stored any](
	ctx context.Context,
	raw json.RawMessage,
	auto bool,
	current func(context.Context) bool,
	beforeRaw json.RawMessage,
	readRaw func(S) json.RawMessage,
	field func(*S) **bool,
	hasStore func() bool,
	prepareAdopted func(context.Context, func(string) json.RawMessage) (AdoptedFoldInput, error),
	updateProfile func(context.Context, func(*S, ProfileEdit) error) error,
	applyFold func(context.Context, *S, ProfileEdit, *bool) (func(context.Context), error),
	saveLegacy func(context.Context, func(*S) error) error,
	changed func(context.Context),
) (PreparedChange[S], func(*BatchRows) error, bool, error) {
	card := func(l i18n.Lang, b, a string) string {
		return i18n.T(l, "assistant-settings_tool.change_main_background_folded", i18n.Args{"before": b, "after": a})
	}
	const applied = "assistant.main_background_folded is %v; the apps redraw the main conversation with it."
	batch := BatchFrom[S, Stored](ctx)
	snap := func(key string) json.RawMessage {
		if ptr, ok := batch.Snapshot(key).(*json.RawMessage); ok && ptr != nil {
			return *ptr
		}
		return nil
	}
	tool, err := prepareAdopted(ctx, snap)
	if err != nil {
		return PreparedChange[S]{}, nil, false, err
	}
	if tool.adopted {
		val := tool.after
		commit := func(ctx context.Context) error {
			var publish func(context.Context)
			if err := updateProfile(ctx, func(v *S, w ProfileEdit) error {
				var err error
				publish, err = applyFold(ctx, v, w, &val)
				return err
			}); err != nil {
				return err
			}
			if publish != nil {
				publish(ctx)
			}
			changed(ctx)
			return nil
		}
		prep, err := PrepareAdoptedFoldChange(tool.unchanged, tool.before, tool.after, hasStore(), card, func(v *S) error { *field(v) = &val; return nil }, applied, commit)
		if err != nil {
			return PreparedChange[S]{}, nil, true, err
		}
		var stage func(*BatchRows) error
		if tool.changed {
			stage = func(b *BatchRows) error {
				b.AfterCommit(tool.publish)
				return b.Replace(tool.layoutKey, tool.layoutRaw, tool.stored)
			}
		}
		return prep, stage, true, nil
	}
	prep, err := PrepareReversibleBoolSetting(ctx, raw, auto, true, current(ctx), beforeRaw,
		"assistant.main_background_folded is unchanged", card, readRaw,
		func(v *S, next *bool) error { *field(v) = next; return nil }, applied, hasStore, saveLegacy, changed)
	return prep, nil, false, err
}

// ChangeCard builds the standard before -> after localized approval card text for a boolean setting.
func ChangeCard(cardKey string) func(i18n.Lang, string, string) string {
	return func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool."+cardKey, i18n.Args{"before": before, "after": after})
	}
}

// PrepareStrictBoolSetting validates a strict non-null boolean setting (rejecting null with badKey) before delegating
// to PrepareBoolSetting.
func PrepareStrictBoolSetting[S any](
	ctx context.Context,
	raw json.RawMessage,
	badKey string,
	current func(context.Context) bool,
	unchanged string,
	card func(l i18n.Lang, before, after string) string,
	read func(S) any,
	write func(*S, bool),
	applied string,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
) (PreparedChange[S], error) {
	var value *bool
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return PreparedChange[S]{}, i18n.Err(badKey)
	}
	return PrepareBoolSetting(ctx, raw, current, unchanged, card, read, write, applied, hasStore, save, changed)
}

// ParseRetentionDays parses a persona_settings retention value: 0 or "forever", or 1–3650 days.
func ParseRetentionDays(v json.RawMessage, valid func(*int, bool) bool) (int, bool) {
	var word string
	if json.Unmarshal(v, &word) == nil && strings.EqualFold(strings.TrimSpace(word), "forever") {
		return 0, true
	}
	var days int
	if strings.TrimSpace(string(v)) == "null" || json.Unmarshal(v, &days) != nil || !valid(&days, false) {
		return 0, false
	}
	return days, true
}

// MinutesDaysLabel spells out the forever sentinel instead of showing a misleading zero-day retention.
func MinutesDaysLabel(l i18n.Lang, days int) string {
	if days == 0 {
		return i18n.T(l, "assistant-settings_tool.minutes_forever")
	}
	return i18n.T(l, "assistant-settings_tool.minutes_days_value", i18n.Args{"days": days})
}

// PrepareRecordingRetention validates and prepares a recording retention setting change.
func PrepareRecordingRetention[S any](
	v json.RawMessage,
	before int,
	key, card string,
	valid func(*int, bool) bool,
	hasStore func() bool,
	save func(*S, *int),
	update func(context.Context, func(*S) error) error,
	changed func(context.Context),
	wake func(),
	effect string,
) (PreparedChange[S], func(*S) error, func(context.Context), error) {
	days, ok := ParseRetentionDays(v, valid)
	if !ok {
		return PreparedChange[S]{}, nil, nil, i18n.Err("assistant-profile.bad_recording_days")
	}
	if days == before {
		return PreparedChange[S]{summary: key + " is unchanged"}, nil, nil, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, nil, nil, errors.New("no database on this hub")
	}
	assign := func(s *S) error { save(s, &days); return nil }
	afterSave := func(context.Context) { wake() }
	return PreparedChange[S]{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool."+card, i18n.Args{"before": MinutesDaysLabel(l, before), "after": MinutesDaysLabel(l, days)})
		},
		apply: func(ctx context.Context) (string, error) {
			if err := update(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			wake()
			if days == 0 {
				return key + " is forever: nothing is deleted for its age.", nil
			}
			return fmt.Sprintf("%s is %d days: %s.", key, days, effect), nil
		},
	}, assign, afterSave, nil
}
