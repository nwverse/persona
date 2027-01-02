package metadata

import "github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"

// mergeModelFallback uses the existing incremental scan: a session-scoped fallback can be far before the quick
// tail, including on the first read after a node restart. A pending scan leaves the tail's evidence alone.
func (n Reader) MergeFallback(path string, m *Meta) {
	sc := n.BackgroundScan(path)
	if sc == nil {
		return
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	var fallbackModel string
	if r := sc.meta.ModelFallback; r != nil {
		fallbackModel = r.FallbackModel
	}
	view, apply := modelswitch.MergeFallback(modelswitch.QuickMetaView{
		Size:          m.tail.Size,
		ModelFallback: m.tail.ModelFallback,
		Model:         m.tail.Model,
		TurnErrText:   m.tail.TurnErr.Text,
		TurnErrCode:   m.tail.TurnErr.Code,
		TurnErrKind:   m.tail.TurnErr.Kind,
		Rewound:       m.tail.Rewound,
	}, modelswitch.FallbackScanView{
		Pending: sc.pending,
		Off:     sc.off,
		Meta: modelswitch.FallbackScanMeta{
			ModelFallback: sc.meta.ModelFallback,
			FallbackModel: fallbackModel,
			TurnError:     sc.meta.TurnError,
			TurnErrorCode: sc.meta.TurnErrorCode,
		},
	})
	if !apply {
		return
	}
	m.tail.ModelFallback = view.ModelFallback
	m.tail.Model = view.Model
	if m.tail.TurnErr.Text != "" {
		m.tail.TurnErr.Code = view.TurnErrCode
		m.tail.TurnErr.Kind = view.TurnErrKind
	}
}
