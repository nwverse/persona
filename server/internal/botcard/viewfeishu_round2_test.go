package botcard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestViewFeishuTableCountCap(t *testing.T) {
	// Six native tables in one view must collapse to the platform's MaxCardTables (5).
	var items []wire.Component
	for i := 0; i < 6; i++ {
		items = append(items, wire.Component{
			Type:    wire.ComponentTable,
			Columns: []wire.TableColumn{{Title: "a"}},
			Rows:    [][]string{{"1"}},
		})
	}
	v := &wire.View{Fallback: "f", Sections: []wire.Section{{Items: items}}}
	els := ViewFeishuElements(v)
	n := 0
	for _, el := range els {
		if m, ok := el.(map[string]any); ok && m["tag"] == "table" {
			n++
		}
	}
	if n != MaxCardTables {
		t.Fatalf("tables = %d, want %d", n, MaxCardTables)
	}
}

func TestViewFeishuMarkdownTableCountCap(t *testing.T) {
	// A single markdown element carrying six GFM pipe tables must not pass the per-card table
	// budget (Feishu renders and counts them as tables).
	var md strings.Builder
	for i := 0; i < 6; i++ {
		md.WriteString("| a | b |\n| --- | --- |\n| 1 | 2 |\n\n")
	}
	v := &wire.View{Fallback: "f", Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentMarkdown, Text: md.String()},
	}}}}
	els := ViewFeishuElements(v)
	for _, el := range els {
		if m, ok := el.(map[string]any); ok && m["tag"] == "markdown" {
			if n := CountMarkdownTables(m["content"].(string)); n > MaxCardTables {
				t.Fatalf("markdown element with %d tables escaped the budget", n)
			}
		}
	}
	// The over-budget element is rejected entirely, so the card has no elements.
	if len(els) != 0 {
		t.Fatalf("expected over-table markdown to be skipped, got %d elements", len(els))
	}

	// Five markdown tables still fit.
	md.Reset()
	for i := 0; i < 5; i++ {
		md.WriteString("| a | b |\n| --- | --- |\n| 1 | 2 |\n\n")
	}
	v = &wire.View{Fallback: "f", Sections: []wire.Section{{Items: []wire.Component{
		{Type: wire.ComponentMarkdown, Text: md.String()},
	}}}}
	if els := ViewFeishuElements(v); len(els) != 1 {
		t.Fatalf("five markdown tables should fit, got %d elements", len(els))
	}
}

func TestViewFeishuUnsupportedChartFidelityFeatures(t *testing.T) {
	cases := map[string]string{
		"stacked": `{"fallback":"f","sections":[{"items":[{"type":"chart","kind":"bar","stacked":true,"series":[{"name":"a","points":[{"label":"x","value":1}]}]}]}]}`,
		"center":  `{"fallback":"f","sections":[{"items":[{"type":"chart","kind":"donut","center":"50%","series":[{"name":"a","points":[{"label":"x","value":1},{"label":"y","value":2}]}]}]}]}`,
		"display": `{"fallback":"f","sections":[{"items":[{"type":"chart","kind":"line","series":[{"name":"a","points":[{"label":"x","value":1,"display":"1元"}]}]}]}]}`,
	}
	for name, raw := range cases {
		if c := ViewFeishuCard(parseTestView(t, raw)); c != nil {
			t.Fatalf("%s chart must be skipped when fidelity cannot be expressed: %s", name, c.JSON())
		}
	}
}

func TestPersonaViewPartsLocalizesUnit(t *testing.T) {
	md := "```persona-view\n" + `{"fallback":"f","sections":[{"items":[{"type":"chart","kind":"bar","unit":"%","series":[{"points":[{"label":"a","value":1}]}]}]}]}` + "\n```"
	zh := PersonaViewParts(md, i18n.ZhHans)
	if len(zh) != 1 || !strings.Contains(zh[0].Text, "f") {
		t.Fatalf("zh parts: %+v", zh)
	}
	// The unit caption lives in the card elements; check the rendered card JSON via the parts' els.
	var sb strings.Builder
	for _, el := range zh[0].els {
		sb.WriteString(elementJSON(t, el))
	}
	if !strings.Contains(sb.String(), "单位：%") {
		t.Fatalf("zh unit label missing: %s", sb.String())
	}
	en := PersonaViewParts(md, i18n.En)
	var enSB strings.Builder
	for _, el := range en[0].els {
		enSB.WriteString(elementJSON(t, el))
	}
	if !strings.Contains(enSB.String(), "Unit: %") {
		t.Fatalf("en unit label missing: %s", enSB.String())
	}
}

func TestViewFeishuNoOrphanTitleOnBudgetExhaustion(t *testing.T) {
	// Many large text items fill the byte budget; a following titled section whose children
	// cannot fit must not leave its bold title as the only element.
	var items []wire.Component
	for i := 0; i < 40; i++ {
		items = append(items, wire.Component{Type: wire.ComponentText, Text: strings.Repeat("字", 500)})
	}
	items = append(items, wire.Component{Type: wire.ComponentMetric, Label: "later", Value: "1"})
	v := &wire.View{
		Fallback: "f",
		Sections: []wire.Section{
			{Items: items},
			{Title: "孤儿子标题", Items: []wire.Component{{Type: wire.ComponentMetric, Label: "x", Value: "2"}}},
		},
	}
	els := ViewFeishuElements(v)
	for i, el := range els {
		m, ok := el.(map[string]any)
		if !ok || m["tag"] != "markdown" {
			continue
		}
		content, _ := m["content"].(string)
		if strings.Contains(content, "孤儿子标题") {
			// The title is only acceptable if a child element follows it.
			if i+1 >= len(els) {
				t.Fatalf("orphan section title at end of elements: %v", els)
			}
		}
	}
}

func elementJSON(t *testing.T, el any) string {
	t.Helper()
	b, err := json.Marshal(el)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
