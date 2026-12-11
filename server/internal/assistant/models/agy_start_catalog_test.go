package models

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgyStartUsesCurrentAssistantCatalog(t *testing.T) {
	c, h, _ := modelService(t)
	const retired, current = "gemini-test-retired", "gemini-test-current"
	h.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, raw json.RawMessage) (any, error) {
		var req struct {
			Name, Purpose string
			Refresh       bool
		}
		if err := json.Unmarshal(raw, &req); err != nil || req.Name != "agy" || req.Purpose != "assistant" {
			t.Fatalf("unexpected catalog request %s: %v", raw, err)
		}
		id := retired
		if req.Refresh {
			id = current
		}
		return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: id}}}, nil
	})
	ctx := WithLauncherPurpose(context.Background(), "assistant")
	before, err := c.AskLauncherModels(ctx, "server", "agy", false)
	if err != nil || !ListsModel(before, retired) {
		t.Fatalf("initial catalog: %+v, %v", before, err)
	}
	check := func(id string) error {
		return c.CheckPickedStartModel(ctx, "server", "agy", id, map[string]any{"model": id})
	}
	for _, id := range []string{retired, "route/" + current} {
		err := check(id)
		var refusal *rpc.Error
		if !errors.As(err, &refusal) || refusal.Code != proto.CodeModelNotOffered {
			t.Fatalf("start with %q: %v", id, err)
		}
		var data struct {
			Available []string `json:"available_models"`
			Delivered string
		}
		if json.Unmarshal(refusal.Data, &data) != nil || data.Delivered != "none" || !slices.Equal(data.Available, []string{current}) {
			t.Fatalf("refusal: %s", refusal.Data)
		}
	}
	if err := check(current); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		canonical, wire string
		valid           bool
	}{{retired, current, true}, {current, retired, false}} {
		params := map[string]any{"model": tc.canonical, "exec": proto.ExecTurn{Spec: proto.ExecutionSpec{Runtime: "agy"}, WireModel: tc.wire}}
		err := c.CheckPickedStartModel(ctx, "server", "agy", tc.canonical, params)
		if (err == nil) != tc.valid {
			t.Fatalf("canonical %q, wire %q: %v", tc.canonical, tc.wire, err)
		}
	}
}
