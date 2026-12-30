package settings

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// PrepareEnumSetting validates a string setting and builds its card, apply
// and restore image. The root owns the profile type and notifications.
func PrepareEnumSetting[S any](
	raw json.RawMessage,
	key string,
	values []string,
	before string,
	invalid string,
	card func(l i18n.Lang, before, after string) string,
	applied func(value string) string,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed []func(context.Context),
	afterSave func(context.Context),
	current func(S) any,
	write func(*S, string) error,
) (PreparedChange[S], error) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return PreparedChange[S]{}, errors.New(invalid)
	}
	value = strings.TrimSpace(value)
	if !slices.Contains(values, value) {
		return PreparedChange[S]{}, errors.New(invalid)
	}
	if value == before {
		return PreparedChange[S]{summary: key + " is unchanged"}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	message := applied(value)
	assign := func(v *S) error { return write(v, value) }
	return PreparedChange[S]{
		cardText: func(l i18n.Lang) string { return card(l, before, value) },
		apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			for _, notify := range changed {
				if notify != nil {
					notify(ctx)
				}
			}
			return message, nil
		},
		reversible: &PreparedReversible[S]{
			before:    before,
			after:     value,
			current:   current,
			assign:    assign,
			applied:   message,
			afterSave: afterSave,
		},
	}, nil
}
