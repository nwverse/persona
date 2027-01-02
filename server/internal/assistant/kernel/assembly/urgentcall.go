package assembly

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// UrgentCallPorts are the root questions and side effects urgent calls ask for. The exported alias names an
// unexported constructor record, keeping the composition API explicit without adding an exported-field record to the
// domain ratchet.
type UrgentCallPorts = urgentCallPorts

type urgentCallPorts struct {
	MainConversation func(ctx context.Context) (machine, conversation string)
	PendingIx        func(id string) (proto.Interaction, bool)
	Presence         func(ctx context.Context, now time.Time, itemKey string) assistantwire.UrgentCallPresence
	PushResult       func(ctx context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error)
	RedactNotice     func(ctx context.Context, conv, title, body string) (string, string, urgentcall.NoticeRedaction)
	SyncChannels     func(kind urgentcall.ChannelSyncKind, machine, session, title, body string)
	WorkEvent        func(machine, session, kind string, detail map[string]any)
}

// NewUrgentCall constructs urgent calls on the root's narrow ports and construction-time collaborators.
func NewUrgentCall(base platform.Base, routes platform.Routes, p UrgentCallPorts, opts ...urgentcall.Option) *urgentcall.Component {
	requirePorts("NewUrgentCall",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"MainConversation", p.MainConversation != nil},
		portCheck{"PendingIx", p.PendingIx != nil},
		portCheck{"Presence", p.Presence != nil},
		portCheck{"PushResult", p.PushResult != nil},
		portCheck{"RedactNotice", p.RedactNotice != nil},
		portCheck{"SyncChannels", p.SyncChannels != nil},
		portCheck{"WorkEvent", p.WorkEvent != nil},
	)
	return urgentcall.New(urgentCallHost{Base: base, Routes: routes, urgentCallPorts: p}, opts...)
}

type urgentCallHost struct {
	platform.Base
	platform.Routes
	urgentCallPorts
}

var _ urgentcall.Host = urgentCallHost{}

func (h urgentCallHost) Presence(ctx context.Context, now time.Time, itemKey string) assistantwire.UrgentCallPresence {
	return h.urgentCallPorts.Presence(ctx, now, itemKey)
}
func (h urgentCallHost) MainConversation(ctx context.Context) (string, string) {
	return h.urgentCallPorts.MainConversation(ctx)
}
func (h urgentCallHost) PendingIx(id string) (proto.Interaction, bool) {
	return h.urgentCallPorts.PendingIx(id)
}
func (h urgentCallHost) PushResult(ctx context.Context, n assistantwire.Notification) (assistantwire.NotifyResult, error) {
	return h.urgentCallPorts.PushResult(ctx, n)
}
func (h urgentCallHost) RedactNotice(ctx context.Context, conv, title, body string) (string, string, urgentcall.NoticeRedaction) {
	return h.urgentCallPorts.RedactNotice(ctx, conv, title, body)
}
func (h urgentCallHost) SyncChannels(kind urgentcall.ChannelSyncKind, machine, session, title, body string) {
	h.urgentCallPorts.SyncChannels(kind, machine, session, title, body)
}
func (h urgentCallHost) WorkEvent(machine, session, kind string, detail map[string]any) {
	h.urgentCallPorts.WorkEvent(machine, session, kind, detail)
}

// RegisterUrgentCall registers settings and call routes, the urgent_call tool and the call loop through the kernel.
func RegisterUrgentCall(reg *seam.Registry, component *urgentcall.Component) {
	reg.Register(urgentCallModule{component: component})
}

type urgentCallModule struct{ component *urgentcall.Component }

func (m urgentCallModule) Name() seam.ModuleName { return seam.NewModuleName("urgent-call") }
func (m urgentCallModule) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
	k.Tool(seam.NewTool("urgent_call", func(ctx context.Context, raw json.RawMessage) (string, error) {
		machine, session := platform.ToolCallerFromContext(ctx)
		return m.component.Tool(ctx, machine, session, raw)
	}))
	k.Loop(seam.NewLoopName("urgent-call"), m.component.Loop)
}
