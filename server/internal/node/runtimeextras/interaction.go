package runtimeextras

import (
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/proto"
)

// DecodeAskInteraction parses a runtime interaction request and its read-only metadata.
func DecodeAskInteraction(params json.RawMessage) (proto.Interaction, string, bool, int, error) {
	var request struct {
		Interaction    json.RawMessage `json:"interaction"`
		TimeoutSeconds int             `json:"timeout_seconds"`
	}
	if err := json.Unmarshal(params, &request); err != nil {
		return proto.Interaction{}, "", false, 0, fmt.Errorf("bad interaction: %w", err)
	}
	var interaction proto.Interaction
	var metadata struct {
		PermissionMode  string `json:"permission_mode"`
		EnforceReadonly bool   `json:"enforce_readonly"`
	}
	if len(request.Interaction) > 0 {
		if err := json.Unmarshal(request.Interaction, &interaction); err != nil {
			return proto.Interaction{}, "", false, 0, fmt.Errorf("bad interaction: %w", err)
		}
		if err := json.Unmarshal(request.Interaction, &metadata); err != nil {
			return proto.Interaction{}, "", false, 0, fmt.Errorf("bad interaction: %w", err)
		}
	}
	switch interaction.Kind {
	case proto.IxQuestion, proto.IxPlan, proto.IxPermission, proto.IxElicitation:
	default:
		return proto.Interaction{}, "", false, 0, fmt.Errorf("unsupported interaction kind %q", interaction.Kind)
	}
	return interaction, metadata.PermissionMode, metadata.EnforceReadonly, request.TimeoutSeconds, nil
}
