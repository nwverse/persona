package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/nwverse/persona/server/internal/i18n"
)

const RelayMaxHopsKey = "assistant.relay_max_hops"
const relayHopCeiling = 10

func ValidRelayMaxHops(value int) bool { return value >= 1 && value <= relayHopCeiling }

func PrepareRelayMaxHops[Profile any](raw json.RawMessage, saved, fallback int, hasStore bool,
	field func(*Profile) *int, save func(context.Context, func(*Profile) error) error, changed func(context.Context),
) (PreparedChange[Profile], error) {
	var next int
	if !bytes.Equal(bytes.TrimSpace(raw), []byte(`"default"`)) {
		if err := json.Unmarshal(raw, &next); err != nil || !ValidRelayMaxHops(next) {
			return PreparedChange[Profile]{}, i18n.Err("assistant-settings_tool.bad_relay_max_hops", i18n.Args{"max": relayHopCeiling})
		}
	}
	if next == saved {
		return PreparedChange[Profile]{summary: RelayMaxHopsKey + " is unchanged"}, nil
	}
	if !hasStore {
		return PreparedChange[Profile]{}, errors.New("no database on this manager")
	}
	describe := func(lang i18n.Lang, value int) string {
		if ValidRelayMaxHops(value) {
			return strconv.Itoa(value)
		}
		return i18n.T(lang, "assistant-settings_tool.relay_max_hops_default", i18n.Args{"value": fallback})
	}
	assign := func(profile *Profile) error {
		*field(profile) = next
		return nil
	}
	message := RelayMaxHopsKey + " = " + strconv.Itoa(next)
	if next == 0 {
		message = RelayMaxHopsKey + " = default (" + strconv.Itoa(fallback) + ")"
	}
	return PreparedChange[Profile]{
		cardText: func(lang i18n.Lang) string {
			return i18n.T(lang, "assistant-settings_tool.change_relay_max_hops", i18n.Args{
				"before": describe(lang, saved), "after": describe(lang, next),
			})
		},
		apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			return message, nil
		},
		reversible: &PreparedReversible[Profile]{
			before: saved, after: next, current: func(profile Profile) any { return *field(&profile) },
			assign: assign, applied: message,
		},
	}, nil
}
