package main

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
)

func conversationStrategy(p retainRequest, raw string) bool {
	if !strings.HasPrefix(p.Source.ID, "conversation:") || p.SpaceID != "main" || canonicalVisibility(p.Visibility) != "private" || len(p.Categories) != 0 {
		return false
	}
	for session, project := range ext.ExperimentalConversationSources(raw) {
		if project == p.Project && ext.ExperimentalConversationSource(project, session) == p.Source.ID {
			return true
		}
	}
	return false
}

// Project summary, timeline and decision records historically shared an ID.
// Match the exact current bytes, including for each parent of an observation.
// The summary also has a segment of its own, which holds its latest delivered
// version, so an edit does not hide it before the new text is delivered.
func (a access) trialAllows(d documentRecord) bool {
	id := portableSource(d.Source.ID)
	if strings.HasPrefix(id, "conversation:") {
		stable := strings.HasPrefix(d.Source.Segment, "raw-v1:")
		if stable != a.rawOnly {
			return false
		}
		if a.SpaceID != "main" || canonicalVisibility(d.Visibility) != "private" || a.sharedOnly() {
			return false
		}
		if a.rawOnly {
			return len(a.evidence["raw:coverage"]) > 0 || len(a.evidence["raw:loading"]) > 0
		}
		for session, project := range a.trial {
			if d.projectID() == project && id == ext.ExperimentalConversationSource(project, session) && slices.Contains(a.evidence[id], project) {
				return true
			}
		}
		return false
	}
	if strings.HasPrefix(d.Source.Segment, "raw-v1:") {
		if p, ok := strings.CutPrefix(id, "project:"); ok {
			return a.rawOnly && slices.Contains(a.evidence["raw:decision:"+p], d.ContentHash)
		}
		return a.rawOnly && strings.HasPrefix(id, "doc:")
	}
	if a.rawOnly {
		if p := projectSource(d.Source); p != "" {
			if a.evidence == nil || len(a.evidence["raw:ready:"+p]) != 0 {
				return false
			}
			return len(a.evidence["raw:coverage"]) == 0 || slices.Contains(a.evidence["raw:summary:"+p], d.Source.Segment)
		}
		if strings.HasPrefix(id, "remember-") || strings.HasPrefix(id, "shared:") {
			return true
		}
		if !strings.Contains(id, ":") {
			return len(id) == 64 && d.Epoch != ""
		}
		for _, prefix := range []string{"chat:", "topic:", "person:", "entity:chats:", "entity:topics:", "entity:people:"} {
			if strings.HasPrefix(id, prefix) {
				return a.evidence != nil && (len(a.evidence["raw:coverage"]) == 0 || len(a.evidence["raw:fallback:"+id]) != 0)
			}
		}
		return false
	}
	for _, project := range a.trial {
		if project != "" && projectSource(d.Source) == project {
			current := a.evidence["project:"+project]
			return slices.Contains(current, d.ContentHash) || slices.Contains(current, ext.ExperimentalSummarySegment+d.Source.Segment) || slices.Contains(current, ext.ExperimentalConversationInactive)
		}
	}
	return true
}

// Hindsight may silently use bank defaults for unknown strategies. Check the
// operator's settings before creating an intent. Never mutate a shared bank.
func (e *engine) checkConversationStrategy(ctx context.Context, part partition) error {
	if !e.currentConfig().AllowWrites {
		return errDenied
	}
	b, err := e.bankFor(part)
	if err != nil {
		return err
	}
	var reply struct {
		Config struct {
			Strategies map[string]struct {
				Mode  string `json:"retain_extraction_mode"`
				Chunk int    `json:"retain_chunk_size"`
			} `json:"retain_strategies"`
		} `json:"config"`
	}
	if err := b.client.request(ctx, http.MethodGet, b.path+"/config", nil, &reply); err != nil {
		return err
	}
	strategy := reply.Config.Strategies["conversation"]
	if strategy.Mode != "concise" || strategy.Chunk != 12000 {
		return errNotReady
	}
	return nil
}

func (c config) rawProjectAllowed(project string) bool {
	return c.RawOnly && (project == "" || !slices.ContainsFunc(strings.Split(c.RawExcluded, ","), func(value string) bool { return strings.TrimSpace(value) == project }))
}
