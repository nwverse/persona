// Go test overlay for the live transcript classifier and the manager's cold-star overlay.
// No storage or model backfill: only one in-memory star setting and an empty history.
package views_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/hub/transcripttext"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type coldStore struct {
	platform.Store
	setting []byte
}

func (s coldStore) Setting(_ context.Context, key string, out any) (bool, error) {
	if key != saved.StarredKey {
		return false, nil
	}
	return true, json.Unmarshal(s.setting, out)
}

type coldHost struct {
	views.Host
	store coldStore
}

func (h coldHost) Store() platform.Store                                          { return h.store }
func (coldHost) TimelineHistory(context.Context) views.TimelineHistoryStore       { return nil }
func (coldHost) PendingInteractionsForSession(string, string) []proto.Interaction { return nil }
func (coldHost) OpenTaskPlansForSession(context.Context, string) []time.Time      { return nil }

type nativeTimeline struct {
	Inputs []proto.UserInputPosition `json:"inputs"`
}

func TestNativeTimelineReplay(t *testing.T) {
	dir := os.Getenv("PERSONA_PROJECTION_DIR")
	raw, err := os.ReadFile(filepath.Join(dir, "timeline.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Annotate bool                      `json:"annotate"`
		Items    []proto.Item              `json:"items"`
		Pending  []string                  `json:"pending_tool_use_ids"`
		Starred  []string                  `json:"starred_item_ids"`
		Inputs   []proto.UserInputPosition `json:"inputs"`
		Stars    []saved.Star              `json:"stars"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	results := make([]nativeTimeline, len(rows))
	for i, row := range rows {
		if row.Items != nil {
			if row.Annotate {
				row.Items = transcripttext.Project(row.Items, i18n.ZhHans, func(string) string { return "" })
			}
			results[i].Inputs = transcript.UserInputPositionsWithHighlights(row.Items, true, row.Pending, row.Starred)
			continue
		}
		setting, err := json.Marshal(struct {
			Stars []saved.Star `json:"stars"`
		}{row.Stars})
		if err != nil {
			t.Fatal(err)
		}
		index, err := json.Marshal(proto.UserInputIndex{Inputs: row.Inputs, Total: len(row.Inputs)})
		if err != nil {
			t.Fatal(err)
		}
		var machine, session string
		if len(row.Stars) > 0 {
			machine, session = row.Stars[0].Machine, row.Stars[0].Session
		}
		manager := views.New(coldHost{store: coldStore{setting: setting}})
		projected := manager.OverlayTimelineHighlights(t.Context(), machine, session, index)
		if err := json.Unmarshal(projected, &results[i]); err != nil {
			t.Fatal(err)
		}
	}
	out, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "timeline-results.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
