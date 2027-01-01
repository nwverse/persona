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

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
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

// Seats tell which direction a conversation leads (supervisionstore.Directory).
type Seats interface {
	Identities(ctx context.Context, known []string) (supervisionstore.Identities, error)
}

// policy is the configuration one request answers by, and the identities its directions are kept under, read with it.
type policy struct {
	config
	ids supervisionstore.Identities
}

// read reads the stored configuration. The identities are read only when it names a direction, so that failing to read
// them never stands in the way of a configuration that does not need them; with one, it is an error.
func read(ctx context.Context, store Store, seats Seats) (policy, error) {
	doc, err := Document(ctx, store)
	if err != nil {
		return policy{}, err
	}
	c, err := Parse([]byte(doc))
	if err != nil {
		return policy{}, err
	}
	p := policy{config: c}
	if len(c.Directions) > 0 {
		p.ids, err = seats.Identities(ctx, nil)
	}
	return p, err
}

// Resolve reads at dispatch time. A task label cannot lower the caller's policy: what replaces the mode is the entry of
// the direction the calling conversation itself leads.
func Resolve(ctx context.Context, store Store, caller string, seats Seats) (policy, error) {
	p, err := read(ctx, store, seats)
	if err != nil {
		return policy{}, err
	}
	if m, ok := p.Directions[p.ids.Led(strings.TrimSpace(caller))]; ok {
		p.Mode = m
	}
	return p, nil
}

// For is the mode for a task of direction, which its entry can only make stricter.
func (p policy) For(direction string) string {
	m := p.Directions[p.ids.Fixed(strings.TrimSpace(direction))]
	if m == Enforce || m == Shadow && p.Mode == Off {
		return m
	}
	return p.Mode
}

// Shown is the configuration as its owner reads it: each direction by the conversation that leads it now.
func Shown(ctx context.Context, store Store, seats Seats) (string, error) {
	doc, err := Document(ctx, store)
	if err != nil {
		return "", err
	}
	c, err := Parse([]byte(doc))
	if err != nil || len(c.Directions) == 0 {
		return doc, nil // one that does not parse names nobody: shown as stored, for the owner to replace
	}
	ids, err := seats.Identities(ctx, nil)
	if err != nil {
		return "", err
	}
	return shown(doc, c, ids), nil
}

// shown leaves out the directions no conversation leads any more; doc comes back as it is when it reads the same.
func shown(doc string, c config, ids supervisionstore.Identities) string {
	out, same := map[string]string{}, true
	for key, mode := range c.Directions {
		conversation, ok := ids.Shown(key)
		if ok {
			out[conversation] = mode
		}
		same = same && ok && conversation == key
	}
	if same {
		return doc
	}
	raw, _ := json.Marshal(config{Mode: c.Mode, Directions: out}) // strings only
	return string(raw)
}

// Change is a checked configuration on its way to the store.
type Change struct{ before, after, stored string }

// Prepare checks raw, as the owner wrote it, against the stored configuration. What is stored is settled here, by the
// identities the preview was read with, so a direction that changes hands before the owner approves keeps its entry.
func Prepare(ctx context.Context, store Store, seats Seats, raw json.RawMessage) (Change, error) {
	c, err := Parse(raw)
	if err != nil {
		return Change{}, err
	}
	before, err := Document(ctx, store)
	if err != nil {
		return Change{}, err
	}
	was, err := Parse([]byte(before))
	if err != nil {
		was = config{}
	}
	change := Change{before: before, after: string(raw), stored: string(raw)}
	if len(c.Directions)+len(was.Directions) == 0 {
		return change, nil
	}
	ids, err := seats.Identities(ctx, nil)
	if err != nil {
		return Change{}, err
	}
	stored, same := map[string]string{}, true
	for id, mode := range c.Directions {
		key := ids.Fixed(id)
		if _, twice := stored[key]; twice {
			return Change{}, errors.New("review_slot_gate names one direction twice")
		}
		stored[key], same = mode, same && key == id
	}
	if c.Directions = stored; !same {
		out, _ := json.Marshal(c) // strings only
		change.stored = string(out)
	}
	change.before, change.after = shown(before, was, ids), shown(change.stored, c, ids)
	return change, nil
}

// Preview is what the owner approves: the configuration before and after, by who leads each direction now.
func (c Change) Preview() (before, after string) { return c.before, c.after }

// Stored is what Save writes.
func (c Change) Stored() string { return c.stored }

func (c Change) Save(ctx context.Context, store Store) (string, error) {
	return Save(ctx, store, json.RawMessage(c.stored))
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
