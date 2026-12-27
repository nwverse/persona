package recordingext

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/recording/docwriter"
)

// eventWire drives Program through the real ext.Serve process protocol: the host writes an "event" frame exactly as
// it does on the wire, so the SDK's namespace cut and dispatch are exercised rather than a direct handler call.
type eventWire struct {
	write func(any)
}

func serveEventWire(t *testing.T, app *runtimeApp) *eventWire {
	t.Helper()
	p := Program()
	p.Init = nil // the rig already wires the app; the wire test only exercises event routing
	p.HTTP.(*recordingGateway).app.Store(app)

	progR, hubW := io.Pipe()
	hubR, progW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = ext.Serve(ctx, progR, progW, p) }()
	t.Cleanup(func() { cancel(); _ = hubW.Close(); _ = progW.Close() })

	sc := bufio.NewScanner(hubR)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	write := func(v any) {
		t.Helper()
		b, _ := json.Marshal(v)
		if _, err := hubW.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	readLine := func() map[string]any {
		t.Helper()
		if !sc.Scan() {
			t.Fatalf("no frame from program: %v", sc.Err())
		}
		var f map[string]any
		if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
			t.Fatal(err)
		}
		return f
	}

	// initialize so the SDK delivers events
	write(map[string]any{"id": "h1", "method": "initialize", "params": map[string]any{
		"protocol": ext.Protocol, "hub": map[string]any{"build": 1}, "granted": map[string]any{},
	}})
	resp := readLine()
	if resp["id"] != "h1" || resp["error"] != nil {
		t.Fatalf("initialize failed: %v", resp)
	}
	return &eventWire{write: write}
}

func (w *eventWire) changed(t *testing.T, id, what string) {
	t.Helper()
	raw, _ := json.Marshal(wire.KBChangedEvent{Kind: "recordings", ID: id, What: what})
	w.write(map[string]any{"event": "event.kb.changed", "params": json.RawMessage(raw)})
}

// TestDeletedEventRoutesThroughTheSDKEventNamespace is the regression for the deletion-stop latency: the host sends
// the wire event "event.kb.changed", which the SDK routes to Namespaces["event"] with method "kb.changed". The
// recording program used to register the handler under Namespaces["kb"] with method "changed", so the event was
// dropped by the SDK's namespace cut and stopIfGone only ran on the coordinator's minute tick. Driving the real
// ext.Serve wire (not a direct handler call) must cancel a hanging final pass promptly.
func TestDeletedEventRoutesThroughTheSDKEventNamespace(t *testing.T) {
	rig := newFinalRig(t, 3*finalWindowSeconds, time.Hour, [2]float64{0, 3 * finalWindowSeconds})
	docs := &goneDocs{finalDocs: rig.docs}
	rig.app.docs, rig.app.background = docs, newBackgroundRunner(nil, nil)
	started := make(chan struct{}, 8)
	rig.replay.script = func(int) replayEnd { started <- struct{}{}; return replayEnd{hang: true} }
	rig.app.final.run(t.Context())
	<-started
	// The recording is gone only once the pass is running, as in the real delete race.
	docs.how.Store(ptr("deleted"))

	w := serveEventWire(t, rig.app)
	w.changed(t, audioTestID, "metadata")

	// The event must reach stopIfGone and cancel the hanging pass, not wait for the minute tick.
	done := make(chan error, 1)
	go func() { done <- rig.app.final.drain(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the deleted pass did not end: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the event.kb.changed wire event did not cancel the running final pass within 5s")
	}
}

// stateSignalDocs records every ReadRecordingState call so a test can wait for the event handler's re-read
// deterministically instead of sleeping.
type stateSignalDocs struct {
	*goneDocs
	calls chan struct{}
}

func (d *stateSignalDocs) ReadRecordingState(ctx context.Context, id string) (*docwriter.RecordingState, error) {
	st, err := d.goneDocs.ReadRecordingState(ctx, id)
	select {
	case d.calls <- struct{}{}:
	default:
	}
	return st, err
}

// A plain metadata change (title, speakers, …) while a final pass is running must neither stop it nor start another
// transcription job: the event is a wake-up and a re-read, not a deletion. The same wire route that delivers the
// delete must therefore be safe for every other kb.changed what.
func TestMetadataChangeDoesNotStopOrRestartRunningPass(t *testing.T) {
	rig := newFinalRig(t, 3*finalWindowSeconds, time.Hour, [2]float64{0, 3 * finalWindowSeconds})
	docs := &stateSignalDocs{goneDocs: &goneDocs{finalDocs: rig.docs}, calls: make(chan struct{}, 16)}
	rig.app.docs, rig.app.background = docs, newBackgroundRunner(nil, nil)
	started := make(chan struct{}, 8)
	rig.replay.script = func(int) replayEnd { started <- struct{}{}; return replayEnd{hang: true} }
	rig.app.final.run(t.Context())
	<-started
	if jobs := len(rig.replay.paid()); jobs != 1 {
		t.Fatalf("before the event: %d jobs, want 1", jobs)
	}
	// Drain the state reads the pass start itself made.
drainCalls:
	for {
		select {
		case <-docs.calls:
		default:
			break drainCalls
		}
	}

	w := serveEventWire(t, rig.app)
	for _, what := range []string{"metadata", "summary", "messages", "log"} {
		w.changed(t, audioTestID, what)
	}
	// Wait for the handler's stopIfGone re-read (the point where a deletion would cancel).
	select {
	case <-docs.calls:
	case <-time.After(5 * time.Second):
		t.Fatal("the metadata event did not reach stopIfGone's state read")
	}

	if jobs := len(rig.replay.paid()); jobs != 1 {
		t.Fatalf("metadata events started %d transcription jobs, want exactly 1", jobs)
	}
	if _, active := rig.app.final.status(); active != 1 {
		t.Fatalf("the running pass was stopped by a metadata change: active=%d", active)
	}

	// Cleanup: a real deletion through the same wire route ends the hanging pass.
	docs.how.Store(ptr("deleted"))
	w.changed(t, audioTestID, "metadata")
	done := make(chan error, 1)
	go func() { done <- rig.app.final.drain(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cleanup delete did not end the pass: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup delete did not cancel the running pass")
	}
}

func ptr[T any](v T) *T { return &v }
