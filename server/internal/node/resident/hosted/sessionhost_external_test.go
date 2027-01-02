package hosted

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

// An external adapter conversation is handed over only with the target it was started on, and restored only by the
// runtime of the same adapter.
type externalRecord struct {
	Conv     string `json:"conv"`
	Launcher string `json:"launcher"`
}

func (r externalRecord) HostedLauncher() string { return r.Launcher }

func TestExternalRunnerRefusesWithoutItsTarget(t *testing.T) {
	if _, err := startflow.HandOffExternal(t.TempDir(), nodeassistant.NewProcess(agentexec.ProcessStart{ID: "external-no-target"}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil), 0, nil); err == nil {
		t.Fatal("handed over without a recorded target")
	}
	record, _ := json.Marshal(externalRecord{Conv: "c1", Launcher: proto.ExternalLauncherName("acme", "fast")})
	blob, err := json.Marshal(struct {
		Schema   string          `json:"schema"`
		Protocol int             `json:"protocol"`
		Adapter  string          `json:"adapter_id"`
		Target   string          `json:"target_id"`
		Record   json.RawMessage `json:"record"`
	}{"persona.external-adapter/v1", proto.ExternalAdapterProtocol, "acme", "fast", record})
	if err != nil {
		t.Fatal(err)
	}
	entry := sessionhost.Hosted{Conv: "c1", Runtime: startflow.ExternalRuntime("other"), AdapterBlob: blob}
	if _, err := startflow.RestoreExternal[externalRecord, *nodeassistant.Process](entry, nil); err == nil {
		t.Fatal("restored under another adapter's runtime")
	}
}

func TestStartExternalHostedRefusesAnUnknownAdapter(t *testing.T) {

	_, err := startflow.HostExternal(t.Context(), (*localext.ExternalAdapters)(nil), nodeassistant.NewRunner("c1", "", nil), "c1", proto.ExternalLauncherName("acme", "fast"))
	var wire *rpc.Error
	if !errors.As(err, &wire) || wire.Code != "adapter_unavailable" {
		t.Fatalf("hostExternal = %v, want adapter_unavailable", err)
	}
}
