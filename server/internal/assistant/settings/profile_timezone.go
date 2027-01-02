package settings

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const CodeTimezoneOwner = "timezone_owner_required"

var ErrTimezoneOwner = errors.New("changing the time zone requires a full device session")

// TimezoneOwner requires positive hub evidence, including on relayed RPCs.
func TimezoneOwner(r *http.Request) bool {
	return requestrole.OwnPersonFullDevice(r) && assistantwire.DeviceRequest(r) && requestrole.OwnFullDevice(r)
}

func AllowTimezone(w http.ResponseWriter, r *http.Request) bool {
	if TimezoneOwner(r) {
		return true
	}
	apierr.WriteCode(w, http.StatusForbidden, CodeTimezoneOwner, ErrTimezoneOwner)
	return false
}

func TimezoneField(key string) bool {
	return strings.EqualFold(key, "timezone") || strings.EqualFold(key, "timezone_picked")
}

func (fields ProfileFields) OnlyTimezone() bool {
	for key := range fields {
		if !TimezoneField(key) {
			return false
		}
	}
	return len(fields) > 0
}

// PutTimezone compares against the fresh profile under the existing edit
// lock. Skipping a write also skips migration and change notifications.
func PutTimezone[P any](ctx context.Context, patch timezone.Settings,
	update func(context.Context, func(*P) error, func(P) error) (P, error),
	zone func(*P) *timezone.Settings, changed func(context.Context)) error {
	unchanged := errors.New("time zone unchanged")
	_, err := update(ctx, func(p *P) error {
		zone(p).Apply(patch)
		return nil
	}, func(p P) error {
		if !zone(&p).WouldChange(patch) {
			return unchanged
		}
		return nil
	})
	if errors.Is(err, unchanged) {
		return nil
	}
	if err == nil {
		changed(ctx)
	}
	return err
}
