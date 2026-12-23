package settings

import (
	"testing"

	"github.com/nwverse/persona/server/internal/codemode"
)

func TestMCPToolSettingsCodeModeRotatesCursor(t *testing.T) {
	base := NewMCPToolSettings(nil, nil, nil, nil, nil, false, false,
		"m", "main", "m", "bg", "m", nil)
	if base.codeMode {
		t.Fatal("code mode must default off")
	}
	on := base.WithCodeMode(true)
	if !on.codeMode || base.Changed(on) == false {
		t.Fatal("enabling code_mode must be recorded and change the discovery cursor")
	}
	if base.Changed(base.WithCodeMode(false)) {
		t.Fatal("same effective value must not change the cursor")
	}
	write := on.WithCodeModeLevel(codemode.LevelWrite)
	primary := write.WithCodeModeLevel(codemode.LevelPrimary)
	if !on.Changed(write) || !write.Changed(primary) || !primary.Changed(base) || on.Changed(on.WithCodeModeLevel(codemode.LevelRead)) {
		t.Fatal("discovery cursor must track the effective level")
	}
}
