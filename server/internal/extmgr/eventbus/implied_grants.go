package eventbus

import (
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

// ImpliedEventGrantsKey is the manager setting holding per-install implied event grants (#19435).
const ImpliedEventGrantsKey = "extension_event_scope_grants"

// ImpliedEventActor is the audit actor recorded when the manager grants an implied event scope on its own.
const ImpliedEventActor = "hub"

// ErrNoImpliedEvent reports that a named topic is not one an implied grant can hold.
var ErrNoImpliedEvent = errors.New("not an event an implied grant holds")

// installRevision names one install of an extension at one version. InstalledAt (Unix seconds: the database keeps less
// than nanoseconds) moves only when it is uninstalled and installed again; Version moves with every update and rollback.
type installRevision struct {
	InstalledAt int64  `json:"installed_at"`
	Version     string `json:"version"`
}

func revisionOf(r extension.Record) installRevision {
	return installRevision{InstalledAt: r.InstalledAt.Unix(), Version: r.Version}
}

type impliedEvent struct {
	Topic string    `json:"topic"`
	At    time.Time `json:"at"`
}

type impliedGrant struct {
	Rev     installRevision `json:"rev"`
	Topics  []impliedEvent  `json:"topics,omitempty"`
	Revoked []string        `json:"revoked,omitempty"`
}

func (g impliedGrant) holds(r extension.Record, topic string) bool {
	return g.Rev == revisionOf(r) && slices.ContainsFunc(g.Topics, func(e impliedEvent) bool { return e.Topic == topic })
}

type impliedGrantSettingsJSON struct {
	Considered map[string]installRevision `json:"considered,omitempty"`
	Grants     map[string]impliedGrant    `json:"grants,omitempty"`
}

// ImpliedGrantAudit is a pending audit row produced by an implied-grant transition and written once persisted.
type ImpliedGrantAudit struct {
	id     string
	action string
	detail map[string]any
}

// ID is the extension ID the audit row belongs to.
func (a ImpliedGrantAudit) ID() string { return a.id }

// Action is the audit action name.
func (a ImpliedGrantAudit) Action() string { return a.action }

// Detail is the audit payload.
func (a ImpliedGrantAudit) Detail() map[string]any { return a.detail }

// ImpliedGrantState holds the persisted per-install implied event grants and considered revisions.
type ImpliedGrantState struct {
	considered map[string]installRevision
	grants     map[string]impliedGrant
}

func (s *ImpliedGrantState) ensure() {
	if s.considered == nil {
		s.considered = map[string]installRevision{}
	}
	if s.grants == nil {
		s.grants = map[string]impliedGrant{}
	}
}

// MarshalJSON keeps the stored setting shape explicit without exported struct fields.
func (s ImpliedGrantState) MarshalJSON() ([]byte, error) {
	return json.Marshal(impliedGrantSettingsJSON{Considered: s.considered, Grants: s.grants})
}

// UnmarshalJSON reads the stored setting shape.
func (s *ImpliedGrantState) UnmarshalJSON(raw []byte) error {
	var in impliedGrantSettingsJSON
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	s.considered = in.Considered
	s.grants = in.Grants
	return nil
}

// Clone returns a deep copy safe to persist while in-memory state keeps evolving.
func (s ImpliedGrantState) Clone() ImpliedGrantState {
	out := ImpliedGrantState{
		considered: make(map[string]installRevision, len(s.considered)),
		grants:     make(map[string]impliedGrant, len(s.grants)),
	}
	for k, v := range s.considered {
		out.considered[k] = v
	}
	for k, v := range s.grants {
		out.grants[k] = impliedGrant{Rev: v.Rev, Topics: slices.Clone(v.Topics), Revoked: slices.Clone(v.Revoked)}
	}
	return out
}

// ReplacePreservingConsidered swaps in loaded settings while keeping revisions already noted in this run.
func (s *ImpliedGrantState) ReplacePreservingConsidered(loaded ImpliedGrantState) {
	noted := s.considered
	*s = loaded
	s.ensure()
	for k, v := range noted {
		s.considered[k] = v
	}
}

// ImpliedGrantable reports whether an extension install is eligible for a legacy implied event grant.
// Built-in extensions are the hub's own and declare their scopes; dev directories are read anew.
func ImpliedGrantable(p *extension.Extension) bool {
	return p != nil && p.Full != nil && p.Record.Source != extension.SourceBuiltin && p.Record.Source != extension.SourceDev
}

// ImpliedTopicsFor lists topics in extension.EventsScopedLater that p subscribes to (including switched-off
// contributions) without holding any of their scopes.
func ImpliedTopicsFor(p *extension.Extension) []string {
	if !ImpliedGrantable(p) {
		return nil
	}
	var out []string
	for _, t := range extension.EventsScopedLater {
		if slices.Contains(p.Full.Topics(), t) && !p.Record.Granted.HasAnyScope(extension.EventScopes[t]) {
			out = append(out, t)
		}
	}
	return out
}

// Consider checks every listed install whose revision is not yet in Considered, grants implied topics for legacy
// installs, and prunes grants and considered markers for keys no longer installed or dormant.
func (s *ImpliedGrantState) Consider(now time.Time, dormantKeys []string, list []*extension.Extension, logf func(string, ...any)) ([]ImpliedGrantAudit, bool) {
	s.ensure()
	installed := make(map[string]bool, len(dormantKeys)+len(list))
	for _, key := range dormantKeys {
		installed[key] = true
	}
	var audits []ImpliedGrantAudit
	changed := false
	for _, p := range list {
		key := p.Record.StorageKey()
		installed[key] = true
		if !ImpliedGrantable(p) {
			continue
		}
		rev := revisionOf(p.Record)
		if seen, ok := s.considered[key]; ok && seen == rev {
			continue
		}
		s.considered[key] = rev
		changed = true
		held := s.grants[key]
		if held.Rev.InstalledAt != rev.InstalledAt {
			held = impliedGrant{}
		}
		var topics []string
		for _, t := range ImpliedTopicsFor(p) {
			if !slices.Contains(held.Revoked, t) {
				topics = append(topics, t)
			}
		}
		if len(topics) == 0 {
			if held.Rev != rev && len(held.Revoked) == 0 {
				delete(s.grants, key)
			}
			continue
		}
		next := impliedGrant{Rev: rev, Revoked: held.Revoked}
		for _, t := range topics {
			at := now
			if i := slices.IndexFunc(held.Topics, func(e impliedEvent) bool { return e.Topic == t }); i >= 0 && held.Rev == rev {
				at = held.Topics[i].At
			}
			next.Topics = append(next.Topics, impliedEvent{Topic: t, At: at})
		}
		s.grants[key] = next
		audits = append(audits, ImpliedGrantAudit{
			id: p.Record.ID, action: "event_scope_implied",
			detail: map[string]any{"topics": topics, "version": rev.Version, "issue": 19435},
		})
		if logf != nil {
			logf("extension %s: installed before %v needed a scope, keeps hearing them (revoke under its permissions)", p.Record.ID, topics)
		}
	}
	for key := range s.grants {
		if !installed[key] {
			delete(s.grants, key)
			changed = true
		}
	}
	for key := range s.considered {
		if !installed[key] {
			delete(s.considered, key)
			changed = true
		}
	}
	return audits, changed
}

// NoteOwnRevision records a revision written by this manager so it is never granted topics by implication,
// and emits an audit row if an update ended an implied grant held by the previous version.
func (s *ImpliedGrantState) NoteOwnRevision(p, old *extension.Extension, logf func(string, ...any)) (*ImpliedGrantAudit, bool) {
	if !ImpliedGrantable(p) {
		return nil, false
	}
	key, rev := p.Record.StorageKey(), revisionOf(p.Record)
	s.ensure()
	if seen, ok := s.considered[key]; ok && seen == rev {
		return nil, false
	}
	s.considered[key] = rev
	var audit *ImpliedGrantAudit
	if held, ok := s.grants[key]; ok && held.Rev.InstalledAt != rev.InstalledAt {
		delete(s.grants, key)
	} else if ok && held.Rev != rev && old != nil && revisionOf(old.Record) == held.Rev {
		var ended []string
		for _, t := range ImpliedTopicsFor(p) {
			if slices.ContainsFunc(held.Topics, func(e impliedEvent) bool { return e.Topic == t }) {
				ended = append(ended, t)
			}
		}
		if len(ended) > 0 {
			audit = &ImpliedGrantAudit{
				id: p.Record.ID, action: "event_scope_implied_ended",
				detail: map[string]any{"topics": ended, "from": held.Rev.Version, "to": rev.Version},
			}
			if logf != nil {
				logf("extension %s: version %s declares no scope for %v: not told them any more", p.Record.ID, rev.Version, ended)
			}
		}
	}
	return audit, true
}

// Hears reports whether p currently holds an implied grant for topic.
func (s ImpliedGrantState) Hears(p *extension.Extension, topic string) bool {
	if !ImpliedGrantable(p) {
		return false
	}
	return s.grants[p.Record.StorageKey()].holds(p.Record, topic)
}

// ImpliedEvents lists the active topics p hears solely through an implied grant (shown in extension details).
func (s ImpliedGrantState) ImpliedEvents(p *extension.Extension) []string {
	if !ImpliedGrantable(p) || p.Manifest == nil {
		return nil
	}
	held := s.grants[p.Record.StorageKey()]
	var out []string
	for _, t := range extension.EventsScopedLater {
		if held.holds(p.Record, t) && slices.Contains(p.Manifest.Topics(), t) && !p.Record.Granted.HasAnyScope(extension.EventScopes[t]) {
			out = append(out, t)
		}
	}
	return out
}

// Revoke removes topic (or all implied topics when topic == "") from p's grant and records them as revoked.
func (s *ImpliedGrantState) Revoke(p *extension.Extension, topic string) ([]string, error) {
	if topic != "" && !slices.Contains(extension.EventsScopedLater, topic) {
		return nil, ErrNoImpliedEvent
	}
	key := p.Record.StorageKey()
	held, ok := s.grants[key]
	if !ok || held.Rev != revisionOf(p.Record) {
		return nil, nil
	}
	var gone []string
	kept := held.Topics[:0:0]
	for _, e := range held.Topics {
		if topic == "" || e.Topic == topic {
			gone = append(gone, e.Topic)
		} else {
			kept = append(kept, e)
		}
	}
	if len(gone) == 0 {
		return nil, nil
	}
	held.Topics = kept
	for _, t := range gone {
		if !slices.Contains(held.Revoked, t) {
			held.Revoked = append(held.Revoked, t)
		}
	}
	s.ensure()
	s.grants[key] = held
	return gone, nil
}

// Forget removes any stored grant and considered marker for key.
func (s *ImpliedGrantState) Forget(key string) bool {
	_, granted := s.grants[key]
	_, seen := s.considered[key]
	delete(s.grants, key)
	delete(s.considered, key)
	return granted || seen
}

// GrantTopics returns the implied topic names currently held for key.
func (s ImpliedGrantState) GrantTopics(key string) []string {
	held := s.grants[key]
	out := make([]string, 0, len(held.Topics))
	for _, e := range held.Topics {
		out = append(out, e.Topic)
	}
	return out
}

// ConsideredCount returns the number of storage keys recorded in Considered.
func (s ImpliedGrantState) ConsideredCount() int { return len(s.considered) }

// HasConsidered reports whether key has a recorded revision in Considered.
func (s ImpliedGrantState) HasConsidered(key string) bool {
	_, ok := s.considered[key]
	return ok
}

// HasGrant reports whether key has a grant entry.
func (s ImpliedGrantState) HasGrant(key string) bool {
	_, ok := s.grants[key]
	return ok
}
