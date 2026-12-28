package devices

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	gproto "google.golang.org/protobuf/proto"

	"github.com/nwverse/persona/server/internal/telemetry"
)

func collectDevicesSpans(t *testing.T, fn func()) []*tracepb.Span {
	t.Helper()
	var mu sync.Mutex
	var spans []*tracepb.Span
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req coltrace.ExportTraceServiceRequest
		if gproto.Unmarshal(body, &req) == nil {
			mu.Lock()
			for _, rs := range req.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					spans = append(spans, ss.Spans...)
				}
			}
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer srv.Close()
	run := telemetry.Start("persona-manager", "v2.0.0", map[string]string{
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": srv.URL + "/v1/traces",
		"OTEL_TRACES_SAMPLER":                "always_on",
	}, nil, t.Logf)
	if run == nil {
		t.Fatal("telemetry did not start")
	}
	fn()
	run.Stop()
	mu.Lock()
	defer mu.Unlock()
	return spans
}

func TestDevicesHandlerNamesRelayedRoutesAndPropagatesTrace(t *testing.T) {
	const tp = "00-" + spansTrace + "-" + spansParent + "-01"
	d := newTestDevices(t)
	n := &testNode{}
	connectedMachine(t, d, "secret-mid-123", n)

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		telemetry.RelayedRoute(r.Context(), "GET /api/v1/todos")
		w.WriteHeader(http.StatusOK)
	})
	h := d.Handler(next)

	cases := []struct {
		method string
		path   string
		want   string
	}{
		{http.MethodGet, "/api/v1/machines/secret-mid-123/herdr", "GET /api/v1/machines/{mid}/herdr"},
		{http.MethodGet, "/api/v1/sessions/secret-mid-123/secret-sid-456/mode-changes", "GET /api/v1/sessions/{mid}/{sid}/mode-changes"},
		{http.MethodGet, "/api/v1/usage/windows", "GET /api/v1/usage/windows"},
		{http.MethodGet, "/api/v1/machines/secret-mid-123/agy-profiles", "GET /api/v1/machines/{mid}/agy-profiles"},
		{http.MethodGet, "/api/v1/todos", "GET /api/v1/todos"},
	}

	spans := collectDevicesSpans(t, func() {
		for _, tc := range cases {
			ctx, done := telemetry.Relayed(t.Context(), tp)
			req := httptest.NewRequest(tc.method, tc.path, nil).WithContext(ctx)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			done(rec.Code)
		}
	})

	if len(spans) != len(cases) {
		t.Fatalf("got %d spans, want %d", len(spans), len(cases))
	}
	for i, tc := range cases {
		if spans[i].Name != tc.want {
			t.Errorf("%s %s: span name = %q, want %q", tc.method, tc.path, spans[i].Name, tc.want)
		}
		if strings.Contains(spans[i].Name, "secret-mid-123") || strings.Contains(spans[i].Name, "secret-sid-456") {
			t.Errorf("%s %s: span name leaked real id: %q", tc.method, tc.path, spans[i].Name)
		}
	}

	// GET /api/v1/machines/{mid}/herdr invokes herdr.server.status on the node: verify traceparent propagation
	// and nodeSpans handedTrace authorization for the machine.
	n.mu.Lock()
	traces := append([]string(nil), n.traces...)
	n.mu.Unlock()
	sawHerdrTrace := false
	for _, tr := range traces {
		if strings.HasPrefix(tr, "herdr.server.status 00-"+spansTrace+"-") && strings.HasSuffix(tr, "-01") {
			sawHerdrTrace = true
			break
		}
	}
	if !sawHerdrTrace {
		t.Errorf("node did not receive sampled traceparent on herdr.server.status; saw traces=%v", traces)
	}
	d.nodeSpans.mu.Lock()
	_, handed := d.nodeSpans.traces["secret-mid-123"][spansTrace]
	d.nodeSpans.mu.Unlock()
	if !handed {
		t.Errorf("manager did not record handed trace %s for secret-mid-123", spansTrace)
	}
}
