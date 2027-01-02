package entrysources

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestCardDecisionScopeAndMetaUnit(t *testing.T) {
	ctx := context.Background()
	createdAt := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	host := &fakeHost{
		todos: map[string]todoRow{
			"todo_weather": {project: "天气-app", supervisor: "conv_lead"},
			"todo_noproj":  {},
		},
		leaders: map[string]bool{"conv_lead": true},
		bound:   map[string]string{"conv_lead": "天气-app"},
	}
	c := New(host, host.collaborators())

	for _, tc := range []struct {
		ix             proto.Interaction
		projects, tags []string
	}{
		// A main-chat card bound to a leader's todo inherits that leader's project, todo tag, direction tag, and 14d TTL.
		{proto.Interaction{ID: "ix-1", MachineID: "server", SessionID: "conv1", TodoID: wireids.TodoID("todo_weather")},
			[]string{"天气-app"}, []string{"todo:todo_weather", "direction:conv_lead"}},
		// A main-chat card for a project-less main task still carries todo tag and deterministic TTL so it cannot leak to other directions.
		{proto.Interaction{ID: "ix-2", MachineID: "server", SessionID: "conv1", ToolInput: json.RawMessage(`{"todo_id":"todo_noproj"}`)},
			nil, []string{"todo:todo_noproj"}},
		// A direction-leader card without todo_id inherits leader direction tag and bound project.
		{proto.Interaction{ID: "ix-3", MachineID: "server", SessionID: "conv_lead"}, []string{"天气-app"}, []string{"direction:conv_lead"}},
	} {
		tc.ix.CreatedAt = createdAt
		projects, tags, expiresAt, err := c.cardDecisionScopeAndMeta(ctx, tc.ix)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(projects, tc.projects) || !expiresAt.Equal(createdAt.Add(cardDecisionDefaultTTL)) ||
			slices.ContainsFunc(tc.tags, func(tag string) bool { return !slices.Contains(tags, tag) }) {
			t.Errorf("%s: meta = (%v, %v, %v), want projects %v, tags including %v, expiry %v", tc.ix.ID, projects, tags, expiresAt, tc.projects, tc.tags, createdAt.Add(cardDecisionDefaultTTL))
		}
	}
}
