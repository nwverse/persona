package permconfirm

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The last check before a child starts refuses what it cannot tell, and asks for a mode only where one is sent.
func TestCheckChildParams(t *testing.T) {
	full := assistantwire.ResolvedLaunchWire{Capability: "full", LegacyMode: proto.ModeBypass}
	named := map[string]any{"permission_mode": proto.ModeBypass}
	for name, tc := range map[string]struct {
		parent    string
		ro        bool
		roErr     error
		namesMode bool
		params    map[string]any
		want      string
	}{
		"named":                      {parent: proto.ModeBypass, namesMode: true, params: named},
		"takes no mode":              {parent: proto.ModeBypass, params: map[string]any{}},
		"mode lost":                  {parent: proto.ModeBypass, namesMode: true, params: map[string]any{}, want: "does not match"},
		"takes no mode, caller less": {parent: proto.ModeDefault, params: map[string]any{}, want: "reduced"},
		"takes no mode, read-only":   {parent: proto.ModeBypass, ro: true, params: map[string]any{}, want: "read-only"},
		"read-only not known":        {parent: proto.ModeBypass, roErr: errors.New("store away"), namesMode: true, params: named, want: "store away"},
	} {
		t.Run(name, func(t *testing.T) {
			err := CheckChildParams(proto.Session{PermissionMode: tc.parent}, assistantwire.ResolvedLaunchWire{}, tc.ro, tc.roErr, tc.namesMode, full, tc.params)
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v, want %q", err, tc.want)
			}
		})
	}
}
