package sessioncache

// WireSpan is the transcript bounds a node reports with a page or push and that the hub forwards to clients. It
// is the JSON wire shape behind the cache's internal Span. Keeping it here lets the hub root stay thin and gives
// the cache and the subscriber frames one shared span definition.
type WireSpan struct {
	History       string `json:"history,omitempty"`
	FromSeq       *int   `json:"from_seq,omitempty"`
	ToSeq         *int   `json:"to_seq,omitempty"`
	ClearFloorSeq *int   `json:"clear_floor_seq,omitempty"`
}

// Into copies the non-empty bounds into a wire map for subscriber frames.
func (sp WireSpan) Into(m map[string]any) map[string]any {
	if sp.History != "" {
		m["history"] = sp.History
	}
	if sp.FromSeq != nil {
		m["from_seq"] = *sp.FromSeq
	}
	if sp.ToSeq != nil {
		m["to_seq"] = *sp.ToSeq
	}
	if sp.ClearFloorSeq != nil {
		m["clear_floor_seq"] = *sp.ClearFloorSeq
	}
	return m
}
