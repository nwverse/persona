package previeworigin_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
)

const rtcFixtureDir = "../../../../spec/fixtures/preview-rtc"

type rtcSignalingFixture struct {
	Version int `json:"version"`
	Cases   []struct {
		Name    string          `json:"name"`
		Valid   bool            `json:"valid"`
		Error   string          `json:"error"`
		Payload json.RawMessage `json:"payload"`
	} `json:"cases"`
}

func TestRTCSignalingFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(rtcFixtureDir, "signaling.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture rtcSignalingFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != previeworigin.RTCSignalVersion {
		t.Fatalf("fixture version = %d, want %d", fixture.Version, previeworigin.RTCSignalVersion)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("signaling fixture has no cases")
	}
	valid := 0
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			sig, err := previeworigin.ParseRTCSignal(tc.Payload)
			if tc.Valid {
				valid++
				if err != nil {
					t.Fatalf("valid fixture rejected: %v", err)
				}
				if sig.Version != previeworigin.RTCSignalVersion || sig.Session == "" || sig.Tab == "" || sig.Epoch == 0 || sig.Generation == 0 {
					t.Fatalf("parsed signal = %+v", sig)
				}
				return
			}
			if err == nil {
				t.Fatalf("invalid fixture accepted: %+v", sig)
			}
			if tc.Error == "" || !strings.Contains(err.Error(), tc.Error) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.Error)
			}
		})
	}
	if valid == 0 {
		t.Fatal("signaling fixture has no valid cases")
	}
}

type rtcFSMFixture struct {
	Version int `json:"version"`
	Cases   []struct {
		Name      string `json:"name"`
		Capable   bool   `json:"capable"`
		TimeoutMS int    `json:"timeout_ms"`
		Initial   struct {
			State  string `json:"state"`
			Reason string `json:"reason"`
		} `json:"initial"`
		Steps []struct {
			Op            string  `json:"op"`
			AtMS          int64   `json:"at_ms"`
			Epoch         uint64  `json:"epoch"`
			Generation    uint64  `json:"generation"`
			DegradeReason string  `json:"degrade_reason"`
			State         string  `json:"state"`
			Reason        *string `json:"reason"`
			Accepted      *bool   `json:"accepted"`
			Changed       *bool   `json:"changed"`
		} `json:"steps"`
	} `json:"cases"`
}

func TestRTCFSMFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(rtcFixtureDir, "fsm-cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture rtcFSMFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("fsm fixture version %d with %d cases", fixture.Version, len(fixture.Cases))
	}
	base := time.Unix(0, 0).UTC()
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			m := previeworigin.NewRTCMachine(previeworigin.RTCOptions{
				Capable: tc.Capable,
				Timeout: time.Duration(tc.TimeoutMS) * time.Millisecond,
			})
			initial := m.Snapshot()
			if string(initial.State) != tc.Initial.State || initial.Reason != tc.Initial.Reason {
				t.Fatalf("initial state = %s/%q, want %s/%q", initial.State, initial.Reason, tc.Initial.State, tc.Initial.Reason)
			}
			for i, step := range tc.Steps {
				at := base.Add(time.Duration(step.AtMS) * time.Millisecond)
				var res previeworigin.RTCStep
				switch step.Op {
				case "offer":
					res = m.Offer(at, step.Epoch, step.Generation)
				case "answer":
					res = m.Answer(at, step.Epoch, step.Generation)
				case "candidate":
					res = m.Candidate(at, step.Epoch, step.Generation)
				case "connected":
					res = m.Connected(at, step.Epoch, step.Generation)
				case "degrade":
					res = m.Degrade(at, step.Epoch, step.Generation, step.DegradeReason)
				case "tick":
					res = m.Tick(at)
				case "close":
					res = m.Close()
				default:
					t.Fatalf("step %d: unknown op %q", i, step.Op)
				}
				got := m.Snapshot()
				if string(got.State) != step.State {
					t.Fatalf("step %d (%s): state = %s, want %s", i, step.Op, got.State, step.State)
				}
				if step.Reason != nil && got.Reason != *step.Reason {
					t.Fatalf("step %d (%s): reason = %q, want %q", i, step.Op, got.Reason, *step.Reason)
				}
				if step.Accepted != nil && res.Accepted != *step.Accepted {
					t.Fatalf("step %d (%s): accepted = %v, want %v", i, step.Op, res.Accepted, *step.Accepted)
				}
				if step.Changed != nil && res.Changed != *step.Changed {
					t.Fatalf("step %d (%s): changed = %v, want %v", i, step.Op, res.Changed, *step.Changed)
				}
			}
		})
	}
}

type rtcRollingFixture struct {
	Version int `json:"version"`
	Cases   []struct {
		Name               string          `json:"name"`
		HubSupportsRTC     bool            `json:"hub_supports_rtc"`
		NodeCapabilities   []string        `json:"node_capabilities"`
		SignalRoute        string          `json:"signal_route"`
		LegacyPreviewRoute bool            `json:"legacy_preview_route"`
		Signal             json.RawMessage `json:"signal"`
		Negotiated         string          `json:"negotiated_transport"`
		Fallback           string          `json:"fallback"`
		Routed             bool            `json:"routed"`
		HTTPStatus         int             `json:"http_status"`
		NodeCalls          int             `json:"node_calls"`
	} `json:"cases"`
}

func TestRTCRollingUpgradeFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(rtcFixtureDir, "rolling-upgrade.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture rtcRollingFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("rolling fixture version %d with %d cases", fixture.Version, len(fixture.Cases))
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			decision := previeworigin.NegotiateRTCTransport(tc.HubSupportsRTC, tc.NodeCapabilities)
			if string(decision.Transport) != tc.Negotiated || string(decision.Fallback) != tc.Fallback || decision.Routed != tc.Routed {
				t.Fatalf("negotiation = %+v, want transport %q fallback %q routed %v", decision, tc.Negotiated, tc.Fallback, tc.Routed)
			}
			if tc.SignalRoute == "absent" {
				// An old hub mounts no signaling route: the request is not routed to the node at all, and the new
				// node announcing PreviewWebRTCV1 stays on the legacy CDP preview path.
				node := &rtcNode{}
				oldMux := http.NewServeMux()
				rec := rtcPost(t, oldMux, string(tc.Signal))
				if rec.Code != tc.HTTPStatus {
					t.Fatalf("old hub signaling status = %d, want %d", rec.Code, tc.HTTPStatus)
				}
				if len(node.calls) != tc.NodeCalls {
					t.Fatalf("old hub node calls = %d, want %d", len(node.calls), tc.NodeCalls)
				}
				if tc.LegacyPreviewRoute {
					assertLegacyPreviewRoute(t, tc.NodeCapabilities)
				}
				return
			}
			if tc.SignalRoute != "present" {
				t.Fatalf("unknown signal_route %q", tc.SignalRoute)
			}
			node := &rtcNode{}
			mux := rtcTestMux(tc.NodeCapabilities, func(*http.Request) bool { return true }, node)
			rec := rtcPost(t, mux, string(tc.Signal))
			if rec.Code != tc.HTTPStatus {
				t.Fatalf("status = %d (%s), want %d", rec.Code, rec.Body.String(), tc.HTTPStatus)
			}
			var got previeworigin.RTCSignalResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("response %s: %v", rec.Body.String(), err)
			}
			if !got.OK || string(got.Transport) != tc.Negotiated || string(got.Fallback) != tc.Fallback || got.Routed != tc.Routed {
				t.Fatalf("response = %+v, want transport %q fallback %q routed %v", got, tc.Negotiated, tc.Fallback, tc.Routed)
			}
			if len(node.calls) != tc.NodeCalls {
				t.Fatalf("node calls = %d, want %d", len(node.calls), tc.NodeCalls)
			}
			if tc.Routed {
				if len(node.calls) != 1 || node.calls[0].method != previeworigin.RTCMethodSignal {
					t.Fatalf("routed calls = %+v", node.calls)
				}
			}
			if tc.LegacyPreviewRoute {
				assertLegacyPreviewRoute(t, tc.NodeCapabilities)
			}
		})
	}
}

// assertLegacyPreviewRoute proves the existing Phase 1 CDP preview route still serves a node whose capability list
// carries the additive PreviewWebRTCV1 flag (or an old node without it), without any signaling call.
func assertLegacyPreviewRoute(t *testing.T, caps []string) {
	t.Helper()
	node := &rtcNode{reply: json.RawMessage(`{"servers":[]}`)}
	mux := rtcTestMux(caps, func(*http.Request) bool { return true }, node)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/machines/m1/preview/servers?cwd=/p", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != `{"servers":[]}` {
		t.Fatalf("legacy preview/servers = %d %s", rec.Code, rec.Body.String())
	}
	if len(node.calls) != 1 || node.calls[0].method != "preview.servers" {
		t.Fatalf("legacy preview node calls = %+v, want one preview.servers", node.calls)
	}
}
