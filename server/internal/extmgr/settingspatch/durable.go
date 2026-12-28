package settingspatch

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/proto"
)

// durableArgs are the persona_settings call a durable settings approval keeps, replayed after a manager restart.
type durableArgs struct {
	Action string          `json:"action"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value,omitempty"`
	ID     string          `json:"id,omitempty"`
}

// durableMeta is what the card proposed.
type durableMeta struct {
	Proposal       string `json:"proposal"`
	ExpectedDigest string `json:"expected_digest"`
}

// DurableChange is the change a stored settings approval holds, as ReadDurable read it.
type DurableChange struct {
	args durableArgs
	meta durableMeta
}

// ReadDurable reads the change back from the descriptor BuildDurable made.
func ReadDurable(d approval.Durable) (DurableChange, error) {
	var c DurableChange
	if err := json.Unmarshal(d.CanonicalArgs(), &c.args); err != nil {
		return DurableChange{}, fmt.Errorf("invalid durable setting arguments: %w", err)
	}
	if err := json.Unmarshal(d.Meta(), &c.meta); err != nil || c.meta.Proposal == "" {
		return DurableChange{}, errors.New("invalid durable setting metadata")
	}
	return c, nil
}

// Action, Key, Value and ID are the call's own arguments.
func (c DurableChange) Action() string         { return c.args.Action }
func (c DurableChange) Key() string            { return c.args.Key }
func (c DurableChange) Value() json.RawMessage { return c.args.Value }
func (c DurableChange) ID() string             { return c.args.ID }

// Proposes reports whether a change prepared again is the one the card proposed.
func (c DurableChange) Proposes(summary, digest string) bool {
	return summary == c.meta.Proposal && digest == c.meta.ExpectedDigest
}

// BuildDurable makes the durable descriptor of a settings card, or nil when the card must not outlive the process.
func BuildDurable(
	machineID, sessionID string,
	action, key, id string,
	value json.RawMessage,
	proposal, expectedDigest string,
	sensitive bool,
	ix proto.Interaction,
	replacement, denied, unanswered string,
) *approval.Durable {
	// Never persist secret setting values. mail.accounts add collects its password
	// interactively on confirmation (r.Values), never in value, and still passes
	// the credential scanner below as defense in depth.
	if sensitive && key != "mail.accounts" {
		return nil
	}
	rawArgs, err := json.Marshal(durableArgs{Action: action, Key: key, Value: value, ID: id})
	if err != nil {
		return nil
	}
	d, err := approval.NewDurable(approval.FamilyExtSetting, "persona_settings", rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(durableMeta{
		Proposal:       proposal,
		ExpectedDigest: expectedDigest,
	})
	if err != nil {
		return nil
	}
	d = d.WithOrigin(machineID, sessionID).
		WithPolicy(ix.DecisionClass, ix.Private, sensitive).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}
