package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

// RouteFrontLane asks who should take words that reach Persona another way than as the owner's typed message, such as a
// call's (#52083).
const RouteFrontLane = "POST /api/v1/assistant/conversations/{id}/front-lane"

func init() { Routes = append(Routes, RouteFrontLane) }

// FrontLaneQuestion is RouteFrontLane's body.
type FrontLaneQuestion struct {
	Text string `json:"text"`
}

// FrontLaneDecision is its answer. Lead and MachineID say where the lead is, for the outcome "route" alone.
type FrontLaneDecision struct {
	Outcome   string                 `json:"outcome"`
	Lead      wireids.ConversationID `json:"lead,omitempty"`
	MachineID wireids.MachineID      `json:"machine_id,omitempty"`
}
