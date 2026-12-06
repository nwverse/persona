// Package askroundwire contains the data shapes shared between the assistant and its ask-round component.
//
//persona:layer contract
package askroundwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Deadline is a question's deadline and each question's recommended option in question order.
type Deadline struct {
	At         time.Time
	Reversible bool
	Recommends []string
}

// DeadlineArgs are ask_user's deadline arguments.
type DeadlineArgs struct {
	Deadline   string `json:"deadline"`
	Reversible *bool  `json:"reversible"`
	Questions  []struct {
		Question  string                 `json:"question"`
		Recommend string                 `json:"recommend"`
		Options   []proto.QuestionOption `json:"options"`
	} `json:"questions"`
}
