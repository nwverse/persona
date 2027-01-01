package screenport

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type previewRTCStubMedia struct{ ended int }

func (previewRTCStubMedia) Dial(context.Context, json.RawMessage) (any, error)  { return nil, nil }
func (previewRTCStubMedia) Phone(context.Context, json.RawMessage) (any, error) { return nil, nil }
func (previewRTCStubMedia) Observe(_ string, c net.Conn) net.Conn               { return c }
func (previewRTCStubMedia) SignedIn(string) bool                                { return false }
func (previewRTCStubMedia) AskPermission(string, func())                        {}
func (m *previewRTCStubMedia) EndAll()                                          { m.ended++ }

type previewRTCStubSignaler struct {
	previewRTCStubMedia
	signals  []nodeproto.PreviewRTCSignal
	result   nodeproto.PreviewRTCSignalResult
	err      error
	closed   []string
	endCalls int
}

func (s *previewRTCStubSignaler) Signal(ctx context.Context, sig nodeproto.PreviewRTCSignal) (nodeproto.PreviewRTCSignalResult, error) {
	if err := ctx.Err(); err != nil {
		return nodeproto.PreviewRTCSignalResult{}, err
	}
	s.signals = append(s.signals, sig)
	return s.result, s.err
}

func (s *previewRTCStubSignaler) ClosePreviewRTC(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID) {
	s.closed = append(s.closed, string(session)+"/"+string(tab))
}

func (s *previewRTCStubSignaler) EndPreviewRTC() { s.endCalls++ }

func TestPreviewRTCSeamForwardsAndFailsClosed(t *testing.T) {
	sig := nodeproto.PreviewRTCSignal{
		Version: nodeproto.PreviewRTCSignalVersion, Kind: nodeproto.PreviewRTCSignalOffer,
		Session: "v1", Tab: "tab-1", Epoch: 1, Generation: 1, SDP: "v=0\r\n",
	}
	if _, err := PreviewRTCSignal(nil, context.Background(), sig); rpcCode(err) != "unavailable" {
		t.Fatalf("nil media error = %v, want unavailable", err)
	}
	var nilMedia *previewRTCStubSignaler
	if _, err := PreviewRTCSignal(nilMedia, context.Background(), sig); rpcCode(err) != "unavailable" {
		t.Fatalf("typed-nil media error = %v, want unavailable", err)
	}
	plain := &previewRTCStubMedia{}
	if _, err := PreviewRTCSignal(plain, context.Background(), sig); rpcCode(err) != "unavailable" {
		t.Fatalf("media without signaller error = %v, want unavailable", err)
	}
	if PreviewWebRTCSupported(plain) {
		t.Fatal("media without PreviewRTCSignaler reported WebRTC support")
	}
	if PreviewWebRTCSupported(nil) || PreviewWebRTCSupported(nilMedia) {
		t.Fatal("absent media reported WebRTC support")
	}

	s := &previewRTCStubSignaler{result: nodeproto.PreviewRTCSignalResult{OK: true, Accepted: true, State: nodeproto.PreviewRTCStateConnecting}}
	if !PreviewWebRTCSupported(s) {
		t.Fatal("signalling media did not report WebRTC support")
	}
	res, err := PreviewRTCSignal(s, context.Background(), sig)
	if err != nil || !res.OK || !res.Accepted || res.State != nodeproto.PreviewRTCStateConnecting {
		t.Fatalf("PreviewRTCSignal = %+v, %v", res, err)
	}
	if len(s.signals) != 1 || s.signals[0].Session != "v1" || s.signals[0].Tab != "tab-1" {
		t.Fatalf("signaller received %+v", s.signals)
	}
	s.ClosePreviewRTC("v1", "tab-1")
	s.EndPreviewRTC()
	if len(s.closed) != 1 || s.closed[0] != "v1/tab-1" || s.endCalls != 1 {
		t.Fatalf("cleanup = %v/%d", s.closed, s.endCalls)
	}
}

type previewRTCGateMedia struct {
	events []string
}

func (m *previewRTCGateMedia) Dial(context.Context, json.RawMessage) (any, error)  { return nil, nil }
func (m *previewRTCGateMedia) Phone(context.Context, json.RawMessage) (any, error) { return nil, nil }
func (m *previewRTCGateMedia) Observe(_ string, c net.Conn) net.Conn               { return c }
func (m *previewRTCGateMedia) SignedIn(string) bool                                { return false }
func (m *previewRTCGateMedia) AskPermission(string, func())                        {}
func (m *previewRTCGateMedia) SetPreviewRTCActive(active bool) {
	if active {
		m.events = append(m.events, "active:true")
		return
	}
	m.events = append(m.events, "active:false")
}
func (m *previewRTCGateMedia) EndAll() { m.events = append(m.events, "endall") }

func TestPreviewRTCAdmissionGateFencesEndAllAndReactivates(t *testing.T) {
	media := &previewRTCGateMedia{}
	endLinks := func() { media.events = append(media.events, "links:end") }
	ApplyModuleSwitch(true, endLinks, media)
	if !slices.Equal(media.events, []string{"active:true"}) {
		t.Fatalf("enable events = %v", media.events)
	}
	ApplyModuleSwitch(false, endLinks, media)
	want := []string{"active:true", "active:false", "links:end", "endall"}
	if !slices.Equal(media.events, want) {
		t.Fatalf("switch-off events = %v, want %v", media.events, want)
	}
	// Nil media, nil links and non-gate media stay safe no-ops.
	ApplyModuleSwitch(false, nil, nil)
	ApplyModuleSwitch(true, nil, nil)
	plain := &previewRTCStubMedia{}
	ApplyModuleSwitch(false, nil, plain)
	if plain.ended != 1 {
		t.Fatalf("non-gate EndAll calls = %d, want 1", plain.ended)
	}
	ApplyModuleSwitch(true, nil, plain)
	if plain.ended != 1 {
		t.Fatalf("non-gate enable changed EndAll calls to %d", plain.ended)
	}
}

func TestPreviewRTCConnectTimeoutIsFourSeconds(t *testing.T) {
	if PreviewRTCConnectTimeout != 4*time.Second {
		t.Fatalf("PreviewRTCConnectTimeout = %s, want 4s", PreviewRTCConnectTimeout)
	}
}

func TestRollingUpgradeFixtureMatchesNodeCapabilityRule(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "spec", "fixtures", "preview-rtc", "rolling-upgrade.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version int `json:"version"`
		Cases   []struct {
			Name             string   `json:"name"`
			HubSupportsRTC   bool     `json:"hub_supports_rtc"`
			NodeCapabilities []string `json:"node_capabilities"`
			Negotiated       string   `json:"negotiated_transport"`
			Fallback         string   `json:"fallback"`
			Routed           bool     `json:"routed"`
			NodeCalls        int      `json:"node_calls"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("rolling-upgrade fixture version %d with %d cases", fixture.Version, len(fixture.Cases))
	}
	if slices.Contains(nodeproto.Announced, nodeproto.PreviewWebRTCV1) {
		t.Fatal("PreviewWebRTCV1 must stay out of the static Announced list")
	}
	signalling := &previewRTCStubSignaler{}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			nodeCanSignal := slices.Contains(tc.NodeCapabilities, nodeproto.PreviewWebRTCV1) && PreviewWebRTCSupported(signalling)
			if tc.NodeCalls > 0 && !nodeCanSignal {
				t.Fatalf("fixture expects a node call but the node capability set cannot serve signaling: %v", tc.NodeCapabilities)
			}
			if tc.Routed && (!tc.HubSupportsRTC || !nodeCanSignal || nodeproto.PreviewRTCTransport(tc.Negotiated) != nodeproto.PreviewRTCTransportWebRTC) {
				t.Fatalf("routed case inconsistent: %+v", tc)
			}
			if !tc.HubSupportsRTC && (tc.Routed || nodeproto.PreviewRTCFallbackReason(tc.Fallback) != nodeproto.PreviewRTCFallbackHubLegacy || nodeproto.PreviewRTCTransport(tc.Negotiated) != nodeproto.PreviewRTCTransportCDP) {
				t.Fatalf("old hub case inconsistent: %+v", tc)
			}
		})
	}
}

func rpcCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}
