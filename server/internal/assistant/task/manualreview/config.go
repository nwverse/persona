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

// Resolve reads at dispatch time. A task label cannot lower the caller's policy.
func Resolve(ctx context.Context, store Store, caller string) (config, error) {
	doc, err := Document(ctx, store)
	if err != nil {
		return config{}, err
	}
	c, err := Parse([]byte(doc))
	if m, ok := c.Directions[strings.TrimSpace(caller)]; ok {
		c.Mode = m
	}
	return c, err
}

func (c config) For(direction string) string {
	m := c.Directions[strings.TrimSpace(direction)]
	if m == Enforce || m == Shadow && c.Mode == Off {
		return m
	}
	return c.Mode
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
