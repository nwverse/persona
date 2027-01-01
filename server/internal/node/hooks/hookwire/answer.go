package hookwire

import (
	"github.com/nwverse/persona/server/internal/proto"
)

// These replies need the hook adapter to encode CLI-specific fields.
type Refusal struct{ Message string }
type PlanApproval struct {
	Input Payload
	Mode  string
}
type PlanRejection struct{ Resolution proto.Resolution }
type Answers struct {
	Input      Payload
	Resolution proto.Resolution
}
type Elicited struct {
	Card       proto.Interaction
	Resolution proto.Resolution
}
type Continue struct{}
