package toolcli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestToolCLIQueuesReportWhenNodeIsDown(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	t.Setenv("CODEX_THREAD_ID", "worker-thread")
	old := dial
	dial = func(context.Context, any) ([]byte, error) { return nil, nodeclient.ErrNoNode }
	t.Cleanup(func() { dial = old })
	var stdout, stderr bytes.Buffer
	code := Main(t.Context(), []string{"report_to_supervisor", `{"kind":"done","text":"Investigation ready"}`}, strings.NewReader(""), &stdout, &stderr)
	if code != exitOK || !strings.Contains(stdout.String(), "not reached the supervisor yet") {
		t.Fatalf("exit %d: %s %s", code, &stdout, &stderr)
	}
	files, err := os.ReadDir(nodeclient.ReportQueuePath())
	if err != nil || len(files) != 1 {
		t.Fatalf("missing durable report: %v %v", files, err)
	}
}

func TestToolCLIReadOnlyOutboxHandsOffReportSubmit(t *testing.T) {
	if os.Geteuid() == 0 || (runtime.GOOS != "linux" && runtime.GOOS != "darwin") {
		t.Skip("requires non-root Unix directory permissions")
	}
	t.Setenv("PERSONA_HOME", t.TempDir())
	t.Setenv("CODEX_THREAD_ID", "10000000-0000-0000-0000-000000000001")
	if err := os.MkdirAll(nodeclient.ReportQueuePath(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(nodeclient.ReportQueuePath(), 0o700) })

	old := dial
	t.Cleanup(func() { dial = old })

	var got nodeclient.Request
	dial = func(_ context.Context, raw any) ([]byte, error) {
		got = raw.(nodeclient.Request)
		return json.Marshal(proto.TextResult("Report saved in the local delivery queue. Delivery is unconfirmed. The node will retry with the same report ID.", false))
	}
	var stdout, stderr bytes.Buffer
	code := Main(t.Context(), []string{"report_to_supervisor", `{"kind":"done","text":"Read-only audit complete"}`}, strings.NewReader(""), &stdout, &stderr)
	if code != exitOK || !strings.Contains(stdout.String(), "local delivery queue") {
		t.Fatalf("exit %d: stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if got.Kind != nodeclient.ReportSubmit || got.Name != "report_to_supervisor" || got.CodexThreadID != "10000000-0000-0000-0000-000000000001" || len(got.OpID) != 36 {
		t.Fatalf("unexpected report.submit request: %+v", got)
	}
	// Directory permissions must remain strictly read-only.
	info, err := os.Stat(nodeclient.ReportQueuePath())
	if err != nil || info.Mode().Perm() != 0o500 {
		t.Fatalf("report-outbox permissions changed: %v err=%v", info, err)
	}

	// When the local node is unreachable, exit unavailable and never claim queued.
	dial = func(context.Context, any) ([]byte, error) { return nil, nodeclient.ErrNoNode }
	stdout.Reset()
	stderr.Reset()
	code = Main(t.Context(), []string{"report_to_supervisor", `{"kind":"done","text":"Read-only audit complete"}`}, strings.NewReader(""), &stdout, &stderr)
	if code != exitUnavailable || !strings.Contains(stderr.String(), "not queued or sent") {
		t.Fatalf("expected exitUnavailable on ErrNoNode, got code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}
