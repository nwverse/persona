package transcripttext

import (
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The features a reading client declares, in client_hello or X-Persona-Features, for what it draws by itself
// (proto.FeatureToolViews is another).
const (
	FeatureCardRing         = "persona_card_ring"
	FeatureMarkdownCloseout = "closeout.markdown.v1"
	// FeatureVisualizations: the client draws a visualization item, the HTML page of a reply. A client without it is
	// told of the page in the reply's words.
	FeatureVisualizations = "visualizations"
)

// Draws is what one reading client draws by itself. ClientItems writes the rest in a form every client shows.
type Draws struct{ ring, markdownCloseout, toolViews, visualizations bool }

// DrawsOf is what a client of platform draws that declared the features has says.
func DrawsOf(platform string, has func(feature string) bool) Draws {
	return Draws{ring: has(FeatureCardRing), markdownCloseout: has(FeatureMarkdownCloseout), toolViews: has(proto.FeatureToolViews),
		// The web and HarmonyOS showed the kind before there was a feature to declare: builds without it show it too.
		visualizations: has(FeatureVisualizations) || platform == "web" || platform == "harmony"}
}

// ClientItems is items as a client that draws draws gets them. The node's slice is shared and never modified.
func ClientItems(l i18n.Lang, draws Draws, items []proto.Item) []proto.Item {
	items = ToolViewItems(draws.toolViews, CardItems(l, draws.ring, draws.markdownCloseout, items))
	if draws.visualizations {
		return items
	}
	return visualizationsInWords(l, items)
}

// visualizationsInWords names each page of a reply in the reply itself, at its end. Not in an item of its own: the apps
// take a turn's last words for its answer and fold the ones before them away.
func visualizationsInWords(l i18n.Lang, items []proto.Item) []proto.Item {
	var out []proto.Item
	for i, it := range items {
		if it.Kind != proto.KindVisualization {
			if out != nil {
				out = append(out, it)
			}
			continue
		}
		if out == nil {
			out = append(make([]proto.Item, 0, len(items)), items[:i]...)
		}
		words := visualizationWords(l, it.Visualization)
		if n := len(out) - 1; n >= 0 && out[n].Seq == it.Seq && out[n].Kind == proto.KindText && out[n].Role == it.Role {
			out[n].Text += "\n\n" + words
			continue
		}
		it.Kind, it.Text, it.Visualization = proto.KindText, words, nil
		out = append(out, it)
	}
	if out == nil {
		return items
	}
	return out
}

// visualizationWords names a page by its title, else its file.
func visualizationWords(l i18n.Lang, v *proto.Visualization) string {
	title := ""
	if v != nil {
		if title = strings.Join(strings.Fields(v.Title), " "); title == "" {
			title = v.Path[strings.LastIndexAny(v.Path, `/\`)+1:]
		}
	}
	return T(l, "visualization_elsewhere", i18n.Args{"title": i18n.Verbatim(title)})
}
