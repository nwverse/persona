// Package manualreview attaches read-only reviewers without transferring task ownership.
//
//persona:layer application
package manualreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/directionid"
	"github.com/nwverse/persona/server/internal/directionid/directionidadapt"
)

const Key = "assistant.review_slot_gate"

const (
	Off     = "off"
	Shadow  = "shadow"
	Enforce = "enforce"
)

type config struct {
	Mode       string            `json:"mode"`
	Directions map[string]string `json:"directions,omitempty"`
}

type Store interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

func Parse(raw json.RawMessage) (config, error) {
	var c config
	if err := json.Unmarshal(raw, &c.Mode); err != nil {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if !json.Valid(raw) || dec.Decode(&c) != nil {
			return config{}, errors.New("invalid review gate configuration")
		}
	}
	valid := func(m string) bool { return m == Off || m == Shadow || m == Enforce }
	if !valid(c.Mode) {
		return config{}, errors.New("review_slot_gate expects off, shadow or enforce")
	}
	normalized := make(map[string]string, len(c.Directions))
	for d, m := range c.Directions {
		d = strings.TrimSpace(d)
		if _, duplicate := normalized[d]; duplicate || d == "" || !valid(m) {
			return config{}, errors.New("invalid review gate direction")
		}
		normalized[d] = m
	}
	c.Directions = normalized
	return c, nil
}

func Document(ctx context.Context, store Store) (string, error) {
	var raw json.RawMessage
	if store != nil {
		found, err := store.Setting(ctx, Key, &raw)
		if err != nil {
			return "", err
		}
		if found && len(raw) > 0 {
			return string(raw), nil
		}
	}
	return `"off"`, nil
}

// DirectionResolver turns an entry id (a leading conversation or the direction's fixed id) into the direction it names.
// A failed mapping read fails the dispatch; the zero id means no direction and is not an error.
type DirectionResolver func(context.Context, string) (directionid.ID, error)

// DirectionKey is the fixed id a direction is stored under.
func DirectionKey(d directionid.ID) string { return directionidadapt.Store(d).ID }

var (
	errDirectionUnknown    = errors.New("review slot gate names a direction that cannot be resolved")
	errDirectionCollision  = errors.New("review slot gate maps two direction keys to the same direction")
	errDirectionUnresolved = errors.New("review slot gate needs the direction identities to resolve its keys")
)

// Resolve reads at dispatch time. A task label cannot lower the caller's policy. The table is keyed by the direction a
// caller leads: with no per-direction entry the identities are not read, so a mapping failure cannot block a dispatch
// whose global mode alone decides.
func Resolve(ctx context.Context, store Store, caller string, resolve DirectionResolver) (config, error) {
	caller = strings.TrimSpace(caller)
	doc, err := Document(ctx, store)
	if err != nil {
		return config{}, err
	}
	c, err := Parse([]byte(doc))
	if err != nil {
		return config{}, err
	}
	if len(c.Directions) > 0 {
		if resolve == nil {
			return config{}, errDirectionUnresolved
		}
		d, err := resolve(ctx, caller)
		if err != nil {
			return config{}, err
		}
		if key := DirectionKey(d); key != "" {
			if m, ok := c.Directions[key]; ok {
				c.Mode = m
			}
		}
	}
	return c, nil
}

func (c config) For(direction directionid.ID) string {
	m := c.Directions[DirectionKey(direction)]
	if m == Enforce || m == Shadow && c.Mode == Off {
		return m
	}
	return c.Mode
}

// RewriteKeys turns the direction keys of a saved document into the fixed ids the directions keep. Two wire keys that
// name one direction are refused, as duplicate keys were. When every key already is its direction's fixed id the
// document bytes are returned unchanged.
func RewriteKeys(ctx context.Context, raw json.RawMessage, resolve DirectionResolver) (json.RawMessage, error) {
	c, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	if len(c.Directions) == 0 {
		return raw, nil
	}
	if resolve == nil {
		return nil, errDirectionUnresolved
	}
	mapped := make(map[string]string, len(c.Directions))
	changed := false
	for key, mode := range c.Directions {
		d, err := resolve(ctx, key)
		if err != nil {
			return nil, err
		}
		fixed := DirectionKey(d)
		if fixed == "" {
			return nil, errDirectionUnknown
		}
		if _, dup := mapped[fixed]; dup {
			return nil, errDirectionCollision
		}
		mapped[fixed] = mode
		if fixed != key {
			changed = true
		}
	}
	if !changed {
		return raw, nil
	}
	out, err := json.Marshal(config{Mode: c.Mode, Directions: mapped})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func Save(ctx context.Context, st Store, raw json.RawMessage) (string, error) {
	if st == nil {
		return "", errors.New("review settings store unavailable")
	}
	if _, err := Parse(raw); err != nil {
		return "", err
	}
	if err := st.PutSetting(ctx, Key, raw); err != nil {
		return "", err
	}
	return "Review dispatch policy saved", nil
}
