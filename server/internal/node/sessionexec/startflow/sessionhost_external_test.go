package startflow

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type runnerFixture struct {
	Conv     string `json:"conv"`
	Launcher string `json:"launcher"`
}

func (r runnerFixture) HostedLauncher() string { return r.Launcher }
func TestExternalAdapterStateRoundTripsAndRefusesOthers(t *testing.T) {
	record, err := json.Marshal(runnerFixture{Conv: "c1", Launcher: proto.ExternalLauncherName("acme", "fast")})
	if err != nil {
		t.Fatal(err)
	}
	target := externalAdapterTarget{protocol: proto.ExternalAdapterProtocol, adapter: "acme", target: "fast", revision: "r7"}
	blob, err := encodeExternalAdapterState(target, record)
	if err != nil {
		t.Fatal(err)
	}
	got, inner, err := decodeExternalAdapterState[runnerFixture](blob)
	if err != nil {
		t.Fatal(err)
	}
	if got != target || string(inner) != string(record) {
		t.Fatalf("decoded %+v %s", got, inner)
	}
	var wire map[string]any
	if err := json.Unmarshal(blob, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["schema"] != externalAdapterStateSchema || wire["adapter_id"] != "acme" || wire["target_id"] != "fast" ||
		wire["revision"] != "r7" || wire["protocol"] != float64(proto.ExternalAdapterProtocol) {
		t.Fatalf("wire %v", wire)
	}

	other, _ := json.Marshal(runnerFixture{Conv: "c1", Launcher: proto.ExternalLauncherName("acme", "slow")})
	edit := func(f func(*externalAdapterState)) []byte {
		s := externalAdapterState{Schema: externalAdapterStateSchema, Protocol: proto.ExternalAdapterProtocol,
			Adapter: "acme", Target: "fast", Revision: "r7", Record: record}
		f(&s)
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for name, blob := range map[string][]byte{
		"not json":         []byte("{"),
		"another schema":   edit(func(s *externalAdapterState) { s.Schema = "persona.external-adapter/v0" }),
		"another protocol": edit(func(s *externalAdapterState) { s.Protocol = proto.ExternalAdapterProtocol + 1 }),
		"no adapter":       edit(func(s *externalAdapterState) { s.Adapter = "" }),
		"no target":        edit(func(s *externalAdapterState) { s.Target = "" }),
		"another launcher": edit(func(s *externalAdapterState) { s.Record = other }),
		"no record":        edit(func(s *externalAdapterState) { s.Record = json.RawMessage(`"x"`) }),
	} {
		if _, _, err := decodeExternalAdapterState[runnerFixture](blob); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
}
