package views

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/jsonsubset"
)

type pageSlots struct {
	Reading bool              `json:"reading"`
	Items   map[string]string `json:"items"`
}

type pendingPageReading struct{}

// pageDisplayItems are the components of a stored page view (root and detail pages) a bound routine could be given,
// by key (pageItemKey): the key used once, and in one of the closed shapes of safeSlotFields. A component without a
// key is given its implicit one, so get shows it and patch sends it back. Numbers stay json.Number.
func pageDisplayItems(raw json.RawMessage) map[string]map[string]any {
	type section struct {
		Items []map[string]any `json:"items"`
	}
	type layout struct {
		Sections []section `json:"sections"`
	}
	var view struct {
		layout
		Pages map[string]layout `json:"pages"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&view) != nil {
		return nil
	}
	items := make(map[string]map[string]any)
	seen := map[string]bool{}
	add := func(page string, sections []section) {
		for si, section := range sections {
			for ii, item := range section.Items {
				own, _ := item["key"].(string)
				key := pageItemKey(own, page, si, ii)
				if seen[key] {
					delete(items, key)
					continue
				}
				seen[key] = true
				if own == "" {
					item["key"] = key
				}
				if strings.TrimSpace(key) != "" && safeSlotFields(item) {
					items[key] = item
				}
			}
		}
	}
	add("", view.Sections)
	for name, detail := range view.Pages {
		add(name, detail.Sections)
	}
	return items
}

// pageItemKey is the key a stored component answers to as a routine's slot and in a patch: its own key, or, when it
// has none, an implicit one from its place (detail page, "" for the root view; section and item, from 0). Assistants
// draw dashboards without keys, and a kept page's layout is fixed, so the place names the same component on every
// run; a patch stores the key on the component in place, which keeps it. An own key equal to an implicit one makes
// both ambiguous, and neither is a slot (pageDisplayItems).
func pageItemKey(own, page string, sec, item int) string {
	if own != "" {
		return own
	}
	if page == "" {
		return fmt.Sprintf("auto.%d.%d", sec+1, item+1)
	}
	return fmt.Sprintf("auto.%s.%d.%d", page, sec+1, item+1)
}

func declaredPageSlots(page *db.AssistantPageRow) pageSlots {
	slots := pageSlots{Reading: HasNonNullJSON(page.Watch), Items: map[string]string{}}
	for key, item := range pageDisplayItems(page.View) {
		slots.Items[key] = item["type"].(string)
	}
	return slots
}

// pageHasRoutineData says whether page p has anything a routine may ever update: a watch or a keyed component in one of
// the slot shapes (safeSlotFields). Without one, every grant leaves the routine nothing (EffectivePageSlots).
func pageHasRoutineData(p *db.AssistantPageRow) bool {
	slots := declaredPageSlots(p)
	return slots.Reading || len(slots.Items) > 0
}

// EffectivePageSlots is what page's routine may update under its grant raw: the declared display fields the grant
// names. A NULL grant (from before slots) is the watch reading alone. A grant naming nothing is Keep's default on a
// page that declared nothing when it was kept (the menu never offers an empty choice), so it stands for what Keep
// grants today, every declared display field; without that, a page kept before its components had keys could never
// be refreshed without the owner granting again.
func EffectivePageSlots(page *db.AssistantPageRow, raw json.RawMessage) (pageSlots, error) {
	declared := declaredPageSlots(page)
	if len(raw) == 0 {
		if !declared.Reading {
			return pageSlots{}, db.ErrPageSlotDenied
		}
		return pageSlots{Reading: declared.Reading}, nil
	}
	var granted pageSlots
	if json.Unmarshal(raw, &granted) != nil {
		return pageSlots{}, db.ErrPageSlotDenied
	}
	if !granted.Reading && len(granted.Items) == 0 {
		granted = declared
	}
	declared.Reading = declared.Reading && granted.Reading
	for key, kind := range declared.Items {
		if granted.Items[key] != kind {
			delete(declared.Items, key)
		}
	}
	if !declared.Reading && len(declared.Items) == 0 {
		return pageSlots{}, db.ErrPageSlotDenied
	}
	return declared, nil
}

func (slots pageSlots) read(ctx context.Context, store PageStore, page *db.AssistantPageRow) (string, error) {
	items := pageDisplayItems(page.View)
	for key := range items {
		if slots.Items[key] == "" {
			delete(items, key)
		}
	}
	out := map[string]any{"id": page.ID, "routine_id": page.RoutineID, "version": page.Version, "items": items, "read_only": true}
	if slots.Reading {
		rows, err := store.AssistantPageReadings(ctx, page.ID, 0)
		if err != nil {
			return "", err
		}
		readings := make([]pageReadingEntry, 0, len(rows))
		for _, row := range rows {
			readings = append(readings, pageReadingEntry{Reading: row.Reading, At: row.At})
		}
		out["watch"], out["readings"] = page.Watch, readings
	}
	return assistantwire.ToolJSON(out)
}

func (slots pageSlots) allows(in pageToolInput) bool {
	if (!slots.Reading && len(in.Reading) > 0) || (len(in.Reading) == 0 && in.AlertText != "") {
		return false
	}
	if len(in.Items) == 0 {
		return true
	}
	decoded, err := jsonsubset.Decode(in.Items)
	list, isList := decoded.([]any)
	if err != nil || !isList {
		return false
	}
	for _, entry := range list {
		item, ok := entry.(map[string]any)
		if !ok {
			return false
		}
		key, _ := item["key"].(string)
		kind, _ := item["type"].(string)
		if !safeSlotFields(item) || kind == "" || slots.Items[key] != kind {
			return false
		}
	}
	return true
}

func (c *Component) usePageSlots(ctx context.Context, routine string, writer db.AssistantPageWriter, in pageToolInput, args json.RawMessage) (string, error) {
	store, ok := c.PageStore()
	if !ok {
		return "", db.ErrPageSlotDenied
	}
	expected, err := validatePageSlotArgs(in.ID, args)
	if err != nil {
		return "", err
	}
	var result string
	var reading *db.AssistantPageRow
	var displayAt time.Time
	var clearedMark *db.AssistantPageRow
	var superseded int64
	err = store.WithAssistantPageSlots(ctx, in.ID, routine, func(locked context.Context, page *db.AssistantPageRow, raw json.RawMessage) error {
		slots, err := EffectivePageSlots(page, raw)
		if err != nil {
			return err
		}
		if in.Action == "get" {
			result, err = slots.read(locked, store, page)
			return err
		}
		if in.Action != "patch" || !slots.allows(in) {
			return db.ErrPageSlotDenied
		}
		if expected != 0 && expected != page.Version {
			return PageWriteError(db.ErrAssistantPageVersion)
		}
		result, err = c.pagePatch(context.WithValue(locked, pendingPageReading{}, &reading), store, page, writer, in)
		if err != nil {
			return err
		}
		if reading != nil {
			superseded = c.pages.events.refresh.runBeforeWrite(reading)
			return nil
		}
		current, err := store.AssistantPage(locked, page.ID)
		if err != nil || current.Version <= page.Version {
			return err
		}
		displayAt = current.ContentAt
		if current.RefreshAskedAt != nil {
			_, cleared, err := store.ClearAssistantPageRefresh(locked, page.ID, displayAt)
			if err != nil || !cleared {
				return err
			}
			clearedMark = current.RefreshMark()
		} else {
			superseded = c.pages.events.refresh.runBeforeWrite(current)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	c.pages.events.refresh.supersedeTerminal(in.ID, superseded)
	if reading != nil {
		c.pageReadingCommitted(ctx, reading)
	} else if !displayAt.IsZero() {
		if runID := c.pages.events.refresh.runForWrite(clearedMark); runID != 0 {
			c.completePageRefresh(ctx, in.ID, displayAt, runID)
		}
		c.PageChanged(in.ID, PageStatus)
	}
	return result, nil
}
