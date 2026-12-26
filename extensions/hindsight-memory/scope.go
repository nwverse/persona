package main

import (
	"context"
	"encoding/json"
	"strings"
)

// A missing grant preserves the old host contract. An explicit null or
// empty grant must never fall back to include_assistant_only.
type audience string

func (a *audience) UnmarshalJSON(raw []byte) error {
	var grant string
	if json.Unmarshal(raw, &grant) != nil || grant == "" {
		return errDenied
	}
	*a = audience(grant)
	return nil
}

// The host reserves guest- spaces for guests. Keep the existing bank IDs.
func scopeSpace(grant, space string) (string, error) {
	switch grant {
	case "owner", "worker":
		if space == "" || space == "main" {
			return "main", nil
		}
	default:
		kind, id, ok := strings.Cut(grant, ":")
		if !ok || !validCoordinate(id) {
			return "", errDenied
		}
		switch kind {
		case "space":
			if spacePattern.MatchString(id) && id != "main" && !strings.HasPrefix(id, "guest-") && (space == "" || space == id) {
				return id, nil
			}
		case "guest":
			guest := "guest-" + id
			if spacePattern.MatchString(guest) && (space == "" || space == "main" || space == guest) {
				return guest, nil
			}
		}
	}
	return "", errDenied
}

// Decode the wire grant separately so legacy object scopes keep their exact
// retry fingerprints and the persisted ledger never accepts a string scope.
func (e *engine) retainRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	var in struct {
		retainRequest
		Scope json.RawMessage `json:"scope"`
	}
	if json.Unmarshal(raw, &in) != nil || len(in.Scope) == 0 {
		return nil, errDenied
	}
	p := in.retainRequest
	if in.Scope[0] == '{' {
		if json.Unmarshal(in.Scope, &p.Scope) != nil || !spacePattern.MatchString(p.SpaceID) {
			return nil, errDenied
		}
	} else {
		var grant string
		if json.Unmarshal(in.Scope, &grant) != nil || p.DatasetID != e.cfg.DatasetID || (grant == "worker" && p.Visibility != "shared_with_workers") || p.Visibility == "owner_only" {
			return nil, errDenied
		}
		space, err := scopeSpace(grant, p.SpaceID)
		if err != nil {
			return nil, err
		}
		p.SpaceID = space
		p.Scope = scope{Kind: "global", ID: "main"}
	}
	// The host now repeats a topic already encoded in some source IDs.
	// Do not change the fingerprint of an in-flight pre-upgrade write.
	if p.Topic != "" && p.Topic == (documentRecord{Source: p.Source, Scope: p.Scope}).knowledgeTopic() {
		p.Topic = ""
	}
	return e.retain(ctx, p)
}

func topicTag(topic string) string { return "persona-topic:" + digest(topic) }

// sharedOnly reports the worker/shared read grant, which can see
// shared_with_workers records but never assistant_only or owner_only ones.
func (a access) sharedOnly() bool {
	return len(a.Visibility) == 1 && a.Visibility[0] == "shared_with_workers"
}

// topicAllows narrows a topic-bearing read after the strict scope, partition
// and visibility grant has already been checked by permits. A record matches
// when its own topic coordinate equals the requested one. On a worker/shared
// read, a topic-less record in the global/main pool that was explicitly shared
// with workers also matches: global shares are not owned by a project. Owner
// reads keep strict topic matching so a direction conversation does not pull
// unrelated global records, and the filter can never widen scope or visibility.
func (a access) topicAllows(d documentRecord) bool {
	if a.topic == "" || d.knowledgeTopic() == a.topic {
		return true
	}
	return a.sharedOnly() && d.globalSharedWithoutTopic()
}

// globalSharedWithoutTopic reports the authoritative global/main records that
// carry no project or direction coordinate and are explicitly shared with
// workers. Private global records and records derived from a project, topic,
// task or personal source do not qualify.
func (d documentRecord) globalSharedWithoutTopic() bool {
	return d.knowledgeTopic() == "" &&
		d.Scope.Kind == "global" && d.Scope.ID == "main" &&
		d.Visibility == "shared_with_workers"
}

func (d documentRecord) knowledgeTopic() string {
	if d.Topic != "" {
		return d.Topic
	}
	if d.Scope.Kind == "project" || d.Scope.Kind == "direction" {
		return d.Scope.ID
	}
	ref := portableSource(d.Source.ID)
	for _, prefix := range []string{"project:", "topic:", "entity:projects:", "entity:topics:", "entity:project:", "entity:topic:"} {
		if slug, ok := strings.CutPrefix(ref, prefix); ok {
			return slug
		}
	}
	return ""
}
