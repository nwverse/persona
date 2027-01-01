package doctor_test

import (
	"encoding/binary"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"

	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
)

func TestUpdateDarwinArgvDoesNotReadEnvironmentOrLoseBoundaries(t *testing.T) {
	const remoteRaw = "11111111-2222-3333-4444-555555555555"
	args := []string{"/usr/bin/codex", "resume", "--remote", "unix:///tmp/a path.sock", remoteRaw}
	data := make([]byte, 4)
	binary.NativeEndian.PutUint32(data, uint32(len(args)))
	data = append(data, []byte("/usr/bin/codex\x00\x00")...)
	data = append(data, []byte(strings.Join(args, "\x00")+"\x00SECRET=synthetic\x00")...)
	got, err := doctor.ParseDarwinArgv(data)
	if err != nil || strings.Join(got, "|") != strings.Join(args, "|") {
		t.Fatalf("kernel argument boundaries lost: %+v %v", got, err)
	}
	for _, bad := range [][]byte{nil, data[:3], data[:8], data[:len(data)-20]} {
		if _, err := doctor.ParseDarwinArgv(bad); err == nil {
			t.Fatal("truncated kernel arguments accepted")
		}
	}
}

func TestParseDarwinExecPath(t *testing.T) {
	exe := "/Applications/Paseo.app/Contents/MacOS/Paseo"
	data := make([]byte, 4)
	binary.NativeEndian.PutUint32(data, 2)
	data = append(data, []byte(exe+"\x00\x00\x00\x00")...)
	data = append(data, []byte("Paseo Supervisor\x00PASEO_HOME=/x\x00")...)
	if got, err := osproc.ParseDarwinExecPath(data); err != nil || got != exe {
		t.Fatalf("got %q %v", got, err)
	}
	for _, bad := range [][]byte{nil, data[:3], data[:4], append(slices.Clone(data[:4]), 0, 'x')} {
		if got, err := osproc.ParseDarwinExecPath(bad); err == nil {
			t.Fatalf("%q read from %q", got, bad)
		}
	}
}
