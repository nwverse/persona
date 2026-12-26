package hostproc

import (
	"encoding/binary"
	"testing"
)

func TestWinProcParseHelpers(t *testing.T) {
	if got := ImageName(`CLAUDE.EXE`); got != "claude" {
		t.Fatalf("ImageName = %q, want claude", got)
	}
	env := PickEnv("=C:=C:\\work\x00Path=C:\\bin\x00orca_pane_key=t:l\x00HERDR_PANE_ID=w1:p1\x00TOKEN=x\x00",
		[]string{"ORCA_PANE_KEY", "HERDR_PANE_ID"})
	if len(env) != 2 || env["ORCA_PANE_KEY"] != "t:l" || env["HERDR_PANE_ID"] != "w1:p1" {
		t.Fatalf("PickEnv = %q", env)
	}
	for in, want := range map[string]string{`C:\work\`: `C:\work`, `C:\`: `C:\`, `C:\work`: `C:\work`} {
		if got := TrimDirSep(in); got != want {
			t.Errorf("TrimDirSep(%q) = %q, want %q", in, got, want)
		}
	}
	var raw []byte
	for _, r := range []uint16{'A', 'B', 0x4E2D} {
		raw = binary.LittleEndian.AppendUint16(raw, r)
	}
	if got := utf16Bytes(raw); got != "AB中" {
		t.Fatalf("utf16Bytes = %q, want AB中", got)
	}
}
