package settings

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// CodeTimezoneOwnerDevice names a refused time zone edit to clients, apart from a route's other 403 answers.
const CodeTimezoneOwnerDevice = "timezone_owner_device"

var (
	// ErrTimezoneOwnerDevice refuses a time zone edit from anything but the owner's own signed-in full device.
	ErrTimezoneOwnerDevice = i18n.ErrEnglish("assistant-profile.timezone_owner_device")
	// ErrTimezoneUnverified refuses a time zone edit while the hub cannot say whether the device is still signed in.
	ErrTimezoneUnverified = i18n.ErrEnglish("http-status.unavailable")
)

// TimezoneAuthority decides who may change the saved time zone or whether it follows the devices. Every route that
// can write either asks it before any effect, so a profile edit, a template and an audit rollback share one rule.
type TimezoneAuthority struct {
	revoked func(ctx context.Context, credential string) (bool, error)
}

// NewTimezoneAuthority checks devices with revoked, the hub's answer from its device records: true for a credential
// that was signed out, has expired or was never stored.
func NewTimezoneAuthority(revoked func(ctx context.Context, credential string) (bool, error)) TimezoneAuthority {
	return TimezoneAuthority{revoked: revoked}
}

// Check is nil only for the owner's own full device whose stored credential still stands now. The relayed role is
// not enough: a trusted proxy's assertion has a full role and an ID too, with no device record behind it, and the
// credential may have been replaced since the hub admitted the request.
func (a TimezoneAuthority) Check(r *http.Request) error {
	if !requestrole.OwnPersonFullDevice(r) {
		return ErrTimezoneOwnerDevice
	}
	var ids []string
	for name, values := range r.Header { // a second ID in any spelling refuses, as with the role
		if strings.EqualFold(name, assistantwire.DeviceIDHeader) {
			ids = append(ids, values...)
		}
	}
	if len(ids) != 1 || strings.TrimSpace(ids[0]) == "" {
		return ErrTimezoneOwnerDevice
	}
	if a.revoked == nil {
		return ErrTimezoneUnverified
	}
	revoked, err := a.revoked(r.Context(), ids[0])
	switch {
	case revoked:
		return ErrTimezoneOwnerDevice
	case err != nil:
		return ErrTimezoneUnverified
	}
	return nil
}

// Allow answers a refused edit: 403 for a caller without the authority, 503 while it cannot be checked.
func (a TimezoneAuthority) Allow(w http.ResponseWriter, r *http.Request) bool {
	err := a.Check(r)
	if err != nil {
		WriteTimezoneRefusal(w, err)
	}
	return err == nil
}

// WriteTimezoneRefusal writes an error of Check.
func WriteTimezoneRefusal(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrTimezoneOwnerDevice) {
		apierr.WriteCode(w, http.StatusForbidden, CodeTimezoneOwnerDevice, err)
		return
	}
	apierr.Write(w, http.StatusServiceUnavailable, err)
}

// OnlyTimezone says whether a profile patch names the time zone or its selection mode and nothing else.
func (fields ProfileFields) OnlyTimezone() bool {
	for name := range fields {
		if !strings.EqualFold(name, "timezone") && !strings.EqualFold(name, "timezone_picked") {
			return false
		}
	}
	return len(fields) > 0
}
