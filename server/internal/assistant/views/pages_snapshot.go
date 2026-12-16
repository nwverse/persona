package views

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func pageSnapshotJSON(page *db.AssistantPageRow, out map[string]any) (string, error) {
	items, scoped := out["items"]
	if !scoped {
		items = pageViewItems(page.View)
	}
	itemHash, err := pageDigest(items)
	if err != nil {
		return "", err
	}
	readingHash, err := pageDigest([]any{out["watch"], out["readings"]})
	if err != nil {
		return "", err
	}
	readings, _ := out["readings"].([]pageReadingEntry)
	complete := page.Status == db.AssistantPageActive && !page.Paused && items != nil && validPageReadings(page.Watch, readings)
	snapshot, err := pageDigest([]any{page.ID, page.Version, itemHash, readingHash, complete})
	if err != nil {
		return "", err
	}
	out["items_digest"], out["readings_digest"] = itemHash, readingHash
	out["snapshot_digest"], out["verifiable"] = snapshot, complete
	return assistantwire.ToolJSON(out)
}

func validPageReadings(raw json.RawMessage, readings []pageReadingEntry) bool {
	if !HasNonNullJSON(raw) {
		return len(readings) == 0
	}
	watch, err := wire.ParsePageWatch(raw)
	if err != nil || len(readings) == 0 {
		return false
	}
	for _, entry := range readings {
		if _, err := wire.ParsePageReading(watch, entry.Reading); err != nil {
			return false
		}
	}
	return true
}

func pageViewItems(raw json.RawMessage) any {
	type layout struct {
		Sections []struct {
			Items []json.RawMessage `json:"items"`
		} `json:"sections"`
	}
	var view struct {
		layout
		Pages map[string]layout `json:"pages"`
	}
	if HasNonNullJSON(raw) && json.Unmarshal(raw, &view) != nil {
		return nil
	}
	items := make(map[string][][]json.RawMessage)
	add := func(name string, content layout) {
		for _, section := range content.Sections {
			items[name] = append(items[name], section.Items)
		}
	}
	add("", view.layout)
	for name, detail := range view.Pages {
		add(name, detail)
	}
	return items
}

func pageDigest(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var normalized any
	if err := decoder.Decode(&normalized); err != nil {
		return "", err
	}
	canonical, err := json.Marshal(normalized)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(canonical)), nil
}
