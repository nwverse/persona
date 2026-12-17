package views

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// pageFieldKeyPrefix starts the keys the hub gives display components drawn without one (keyPageView). Only the hub
// makes them: a page the assistant writes keeps such a key only where the page it replaces has it on a component of the
// same type, so a grant never moves to a component the owner did not choose.
const pageFieldKeyPrefix = "persona.field."

// pageFieldNameMost is how many characters of a component's own words name it in the owner's menu.
const pageFieldNameMost = 40

// pageViewItem is one component of a stored page view, decoded to fields (numbers stay json.Number), in page order.
type pageViewItem struct {
	fields map[string]any
}

// pageViewItems decodes view and lists its components, root sections first, then each detail page by name; the
// components are the view's own maps, so a change to one is in view when it is encoded again.
func pageViewItems(raw json.RawMessage) (map[string]any, []pageViewItem) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var view map[string]any
	if decoder.Decode(&view) != nil || view == nil {
		return nil, nil
	}
	var items []pageViewItem
	add := func(layout map[string]any) {
		sections, _ := layout["sections"].([]any)
		for _, s := range sections {
			section, _ := s.(map[string]any)
			list, _ := section["items"].([]any)
			for _, i := range list {
				if item, ok := i.(map[string]any); ok {
					items = append(items, pageViewItem{fields: item})
				}
			}
		}
	}
	add(view)
	pages, _ := view["pages"].(map[string]any)
	names := make([]string, 0, len(pages))
	for name := range pages {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if layout, ok := pages[name].(map[string]any); ok {
			add(layout)
		}
	}
	return view, items
}

func (item pageViewItem) key() string  { key, _ := item.fields["key"].(string); return key }
func (item pageViewItem) kind() string { kind, _ := item.fields["type"].(string); return kind }

// generatedPageKeys are the hub-made keys of view, by key, with their component's type; a key used twice is "".
func generatedPageKeys(raw json.RawMessage) map[string]string {
	_, items := pageViewItems(raw)
	keys := map[string]string{}
	for _, item := range items {
		key := item.key()
		if !strings.HasPrefix(key, pageFieldKeyPrefix) {
			continue
		}
		if _, twice := keys[key]; twice {
			keys[key] = ""
			continue
		}
		keys[key] = item.kind()
	}
	return keys
}

// keyPageView gives every component of view that has no key, and is in a display field's shape (safeSlotFields), a key
// of its own with pageFieldKeyPrefix, and returns the keyed view and the fields it keyed (key → type); a nil view when
// nothing changed. prior is the view it replaces (nil for a new page): a hub-made key stays only where prior has it,
// once, on a component of the same type; any other is dropped first and the component keyed anew. The keyed view
// still passes the page floor, or view is left as it is.
func keyPageView(view, prior json.RawMessage) (json.RawMessage, map[string]string) {
	root, filled, changed := keyPageItems(view, prior)
	if !changed {
		return nil, nil
	}
	keyed, err := json.Marshal(root)
	if err != nil {
		return nil, nil
	}
	if _, err := wire.ParseStoredAgentPage(keyed); err != nil {
		return nil, nil
	}
	return keyed, filled
}

// keyPageItems keys view's components as keyPageView says, and returns the decoded view, the fields it keyed and
// whether anything changed, without holding the result to the page floor.
func keyPageItems(view, prior json.RawMessage) (map[string]any, map[string]string, bool) {
	root, items := pageViewItems(view)
	if root == nil {
		return nil, nil, false
	}
	kept := generatedPageKeys(prior)
	taken := map[string]bool{}
	for _, item := range items {
		taken[item.key()] = true
	}
	changed := false
	used := map[string]bool{}
	filled := map[string]string{}
	for _, item := range items {
		key := item.key()
		if strings.HasPrefix(key, pageFieldKeyPrefix) {
			if kind := kept[key]; kind != "" && kind == item.kind() && !used[key] {
				used[key] = true
				continue
			}
			delete(item.fields, "key")
			changed, key = true, ""
		}
		if key != "" || item.fields["key"] != nil {
			continue
		}
		key = pageFieldKeyPrefix + randomHex(6)
		for taken[key] {
			key = pageFieldKeyPrefix + randomHex(6)
		}
		item.fields["key"] = key
		if !safeSlotFields(item.fields) {
			delete(item.fields, "key")
			continue
		}
		taken[key], used[key], changed = true, true, true
		filled[key] = item.kind()
	}
	return root, filled, changed
}

// keyNewPageView is view as a page the assistant writes stores it: keyed (keyPageView) against prior, the stored view
// it replaces (nil for a new page).
func keyNewPageView(view, prior json.RawMessage) json.RawMessage {
	if keyed, _ := keyPageView(view, prior); keyed != nil {
		return keyed
	}
	return view
}

// FillPageKeys is the store's db.PageKeyFill for a stored page: its display components without a key get one
// (keyPageView), and a grant that names nothing (no readings, no field), which Keep wrote on a page that had no keyed
// field, is rewritten to name the fields just keyed: what the owner's Keep meant, said once, so it never widens again.
// A NULL grant, a grant that names fields, and a page whose fields had their keys already stay as they are.
func FillPageKeys(view, grant json.RawMessage) (json.RawMessage, json.RawMessage, error) {
	keyed, filled := keyPageView(view, view)
	if keyed == nil {
		return nil, nil, nil
	}
	var rewritten json.RawMessage
	var granted pageSlots
	if len(filled) > 0 && len(grant) > 0 && json.Unmarshal(grant, &granted) == nil && !granted.Reading && len(granted.Items) == 0 {
		rewritten = PageJSON(pageSlots{Items: filled})
	}
	return keyed, rewritten, nil
}

// fillPageKeys runs FillPageKeys on page id in the store, with the page and its routine's grant locked.
func fillPageKeys(ctx context.Context, st PageStore, id string) error {
	return st.FillAssistantPageKeys(ctx, id, FillPageKeys)
}

// pageHasKeylessFields says whether page p has components in a display field's shape still without a key: FillPageKeys
// keys them the first time the routine or the owner's menu reaches the page.
func pageHasKeylessFields(p *db.AssistantPageRow) bool {
	_, filled, _ := keyPageItems(p.View, p.View)
	return len(filled) > 0
}

// pageFieldName is how the owner's menu names display field key of page: by the component's own words (a text, a
// label, a chart's title, a table's caption, the first stat's label), or else as the nth field of its type.
type pageFieldName struct {
	words string
	kind  string
	nth   int
}

// pageFieldNames names page's display fields (declaredPageSlots), in page order.
func pageFieldNames(page *db.AssistantPageRow) ([]string, map[string]pageFieldName) {
	declared := declaredPageSlots(page)
	_, items := pageViewItems(page.View)
	var order []string
	names := map[string]pageFieldName{}
	counts := map[string]int{}
	for _, item := range items {
		key, kind := item.key(), item.kind()
		if declared.Items[key] != kind || kind == "" {
			continue
		}
		if _, seen := names[key]; seen {
			continue
		}
		counts[kind]++
		order = append(order, key)
		names[key] = pageFieldName{words: pageFieldWords(item.fields), kind: kind, nth: counts[kind]}
	}
	return order, names
}

// pageFieldWords are a component's own words for its name, on one line and at most pageFieldNameMost characters.
func pageFieldWords(item map[string]any) string {
	text := func(field string) string { s, _ := item[field].(string); return s }
	var words string
	switch item["type"] {
	case "text":
		words = text("text")
	case "metric", "progress":
		words = text("label")
	case "chart":
		words = text("title")
	case "table":
		words = text("caption")
	case "stat_grid":
		if stats, _ := item["stats"].([]any); len(stats) > 0 {
			if first, ok := stats[0].(map[string]any); ok {
				words, _ = first["label"].(string)
			}
		}
	}
	words = strings.Join(strings.Fields(words), " ")
	if utf8.RuneCountInString(words) > pageFieldNameMost {
		words = string([]rune(words)[:pageFieldNameMost-1]) + "…"
	}
	return words
}

// title is the menu button that allows only this field, in the owner's language.
func (name pageFieldName) title(l i18n.Lang) string {
	kind := watchWord(l, "slot_kind_"+name.kind)
	if name.words == "" {
		return i18n.T(l, "assistant-page-watch.only_slot_nth", i18n.Args{"type": kind, "n": name.nth})
	}
	return i18n.T(l, "assistant-page-watch.only_slot", i18n.Args{"name": name.words, "type": kind})
}
