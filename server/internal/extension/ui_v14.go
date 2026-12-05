package extension

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

// UI version 14: reactive DataModel, $expr bindings, Action.set, display_mode, and five declarative primitives
// (cell_strip, matrix_grid, diagram, formula, control_bar). downgrade14 strips UI v14 state and bindings for apps
// below version 14 and for native stream protocol 1, replacing v14 primitives with quiet plain-text summaries.
func downgrade14(v *View, native bool) {
	if v == nil {
		return
	}
	v.Model = nil
	v.DisplayMode = ""
	for i := range v.Sections {
		s := &v.Sections[i]
		items := make([]UIElem, 0, len(s.Items))
		for _, e := range s.Items {
			// Clear $expr bindings on legacy components, supplying placeholder text if a required field was bound.
			if len(e.Bindings) > 0 {
				if e.Type == wire.ComponentText && e.Text == "" {
					e.Text = "—"
				}
				if e.Type == wire.ComponentMetric {
					if e.Label == "" {
						e.Label = "—"
					}
					if e.Value == "" {
						e.Value = "—"
					}
				}
				if e.Type == wire.ComponentProgress {
					if e.Label == "" {
						e.Label = "—"
					}
					if e.Ratio == nil {
						zero := 0.0
						e.Ratio = &zero
					}
				}
				if e.Type == wire.ComponentRow && e.Title == "" {
					e.Title = "—"
				}
				e.Bindings = nil
			}
			for k := range e.Stats {
				if len(e.Stats[k].Bindings) > 0 {
					if e.Stats[k].Label == "" {
						e.Stats[k].Label = "—"
					}
					if e.Stats[k].Value == "" {
						e.Stats[k].Value = "—"
					}
					e.Stats[k].Bindings = nil
				}
			}
			if e.Badge != nil && len(e.Badge.Bindings) > 0 {
				if e.Badge.Text == "" {
					e.Badge.Text = "—"
				}
				e.Badge.Bindings = nil
			}
			if e.Action != nil {
				a := *e.Action
				a.ValueBindings = nil
				if a.Set != nil {
					a.Set = nil
					if a.Reply == "" && a.Open == "" && a.Push == nil && !a.Pop && a.ID != "" {
						if e.Type == wire.ComponentButton {
							// A button whose sole action was local set has no legacy equivalent.
							continue
						}
						e.Action = nil
					} else {
						e.Action = &a
					}
				} else {
					e.Action = &a
				}
			}
			switch e.Type {
			case wire.ComponentCellStrip:
				summary := cmp.Or(e.Title, e.Caption, cellSummary(e.Cells))
				if summary != "" {
					items = append(items, v14FallbackText(e.Key, summary, native))
				}
			case wire.ComponentMatrixGrid:
				summary := cmp.Or(e.Title, cellSummary(e.Cells))
				if summary != "" {
					items = append(items, v14FallbackText(e.Key, summary, native))
				}
			case wire.ComponentDiagram:
				if e.Alt != "" {
					items = append(items, v14FallbackText(e.Key, e.Alt, native))
				}
			case wire.ComponentFormula:
				summary := cmp.Or(e.Title, e.Caption, "Formula")
				items = append(items, v14FallbackText(e.Key, summary, native))
			case wire.ComponentControlBar:
				// Local reactive control bar is omitted on legacy clients.
				continue
			default:
				items = append(items, e)
			}
		}
		s.Items = items
	}
}

func v14FallbackText(key, text string, native bool) UIElem {
	el := UIElem{Type: wire.ComponentText, Text: clip(text, StringMost), Style: wire.TextStyleSecondary}
	if native && key != "" {
		el.Key = key
	}
	return el
}

func cellSummary(cells []wire.CellItem) string {
	parts := make([]string, 0, min(len(cells), 6))
	for _, c := range cells {
		var s string
		if json.Unmarshal(c.Label, &s) == nil && s != "" {
			parts = append(parts, s)
			if len(parts) >= 6 {
				break
			}
		}
	}
	return strings.Join(parts, " · ")
}
