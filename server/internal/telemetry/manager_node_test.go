package telemetry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"
)

// The manager and a node on the hub's machine read hub.json's "telemetry" object; nothing when there is none.
func TestHubBlock(t *testing.T) {
	dir := t.TempDir()
	if HubBlock(dir) != nil {
		t.Error("a block without hub.json")
	}
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), []byte(`{"token":"x","telemetry":{"`+envEndpoint+`":"`+collector+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := HubBlock(dir)[envEndpoint]; got != collector {
		t.Errorf("endpoint %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), []byte(`{"telemetry": 7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if HubBlock(dir) != nil {
		t.Error("a block from a telemetry value that is no object")
	}
}

// Names registered after Start (a manager's computers) are hidden from the next egress on, and taken back with nil.
func TestNamesAddToTheEgress(t *testing.T) {
	Names(func() []string { return []string{"studio-west"} })
	defer Names(nil)
	r := &Run{}
	if got := r.egressNow().Text("node studio-west went away"); strings.Contains(got, "studio-west") {
		t.Errorf("a registered name left: %q", got)
	}
	Names(nil)
	r.built.Store(0) // read the names again
	if got := r.egressNow().Text("node studio-west went away"); !strings.Contains(got, "studio-west") {
		t.Errorf("a name taken back is still hidden: %q", got)
	}
}

// An extension's calls are counted and timed by extension, method and outcome; an id or a method naming a machine
// does not leave.
func TestExtensionCalls(t *testing.T) {
	quietEnv(t)
	rc, url := newReceiver(t)
	r := Start("persona-manager", "v1", map[string]string{envEndpoint: url}, func() []string { return []string{machine} }, t.Logf)
	ExtensionCall("sentry", "error_reports.deliver", 12*time.Millisecond, false)
	ExtensionCall("sentry", "POST /api/v1/ext/{id}", 30*time.Millisecond, true)
	ExtensionCall(machine, "GET /api/v1/machines/"+machine, -1, false)
	r.Stop()
	rc.mu.Lock()
	defer rc.mu.Unlock()
	calls, timed := int64(0), uint64(0)
	for _, body := range rc.bodies["/v1/metrics"] {
		if strings.Contains(string(body), machine) {
			t.Errorf("a machine's name left in an extension metric")
		}
		var req colmetrics.ExportMetricsServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, rm := range req.ResourceMetrics {
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					switch m.Name {
					case metricExtensionCalls.name:
						for _, p := range m.GetSum().GetDataPoints() {
							calls += p.GetAsInt()
						}
					case metricExtensionTime.name:
						for _, p := range m.GetHistogram().GetDataPoints() {
							timed += p.Count
						}
					}
				}
			}
		}
	}
	if calls != 3 || timed != 2 {
		t.Errorf("%d calls, %d timed; want 3, 2", calls, timed)
	}
}
