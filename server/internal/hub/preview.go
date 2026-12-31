package hub

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
)

// init registers the live screen-share node module feature so a runtime switch pushes node.configure.
func init() { RegisterLiveNodeModuleFeature(previeworigin.PreviewScreenShareModuleFeature) }

func (h *Hub) previewDeps() previeworigin.Deps {
	return previeworigin.Deps{
		WithMachine: func(next func(http.ResponseWriter, *http.Request, previeworigin.Machine)) http.HandlerFunc {
			return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
				next(w, r, previewMachine(h, m))
			})
		},
		Grant:           h.withMachine(h.previewGrant),
		Full:            func(r *http.Request) bool { return principalOf(r.Context()).Role == roleFull },
		UserDeviceWrite: func(r *http.Request) bool { return principalOf(r.Context()).facts().UserDeviceWrite() },
		TrackRelayed:    h.trackRelayed,
		CallErr:         callErr,
		StreamID:        func() string { return hubStreamIDs.next("v") },
		MaxStreams:      maxPortStreams,
		Audit:           h.auditRequest,
	}
}

func previewMachine(h *Hub, m *Machine) previeworigin.Machine {
	return previeworigin.Machine{
		ConfigName: m.cfg.Name,
		Name:       m.name,
		Info: func() previeworigin.NodeInfo {
			m.mu.Lock()
			info := previeworigin.NodeInfo{Protocol: m.info.Protocol, Version: m.info.Version, Capabilities: append([]string(nil), m.info.Capabilities...)}
			m.mu.Unlock()
			return previeworigin.LiveNodeInfo(info, h.defaultModuleState())
		},
		PortAllowed: func(port int) bool { return h.portAllowed(m, port) },
		PortStreams: m.portStreams,
		Call:        m.call,
	}
}
