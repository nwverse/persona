package memoryapp

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Entry is a validated source record, before applying receiver-specific policy.
type Entry struct {
	ID, Text, OriginSpace, Facet, Source       string
	Categories, Tags                           []string
	Standing                                   bool
	Rank                                       int
	Where                                      *proto.AssistantEntryWhere
	Who                                        *proto.AssistantEntryWho
	When                                       *proto.AssistantEntryWhen
	Layer, Domain, SourceRef, UpdatedAt, Topic string
	SpeakerVerified                            *bool
}

// ValidDomain admits the legacy absence or a known domain.
func ValidDomain(s string) bool {
	switch s {
	case "", "general", "work", "life", "health":
		return true
	}
	return false
}

// ValidLayer checks an explicitly requested layer.
func ValidLayer(s string) bool {
	switch s {
	case "interaction_rule", "domain_principle", "stance", "portrait", "fact":
		return true
	}
	return false
}

// FromWire preserves attribution and normalizes a missing topic to the first subject.
func FromWire(w wire.MemoryEntry) (Entry, bool, map[string]int) {
	where, who, when, ok, drops := ValidateReported(w)
	if !ok || !ValidDomain(w.Domain) || w.Layer != "" && !ValidLayer(w.Layer) {
		return Entry{}, false, drops
	}
	if w.UpdatedAt != "" {
		if _, err := time.Parse(time.RFC3339, w.UpdatedAt); err != nil {
			return Entry{}, false, drops
		}
	}
	tags := NormalizeSubjects(w.Subjects)
	topic := strings.TrimSpace(w.Topic)
	if topic == "" && len(tags) > 0 {
		topic = tags[0]
	}
	return Entry{ID: w.ID, Text: strings.TrimSpace(w.Text), OriginSpace: w.OriginSpace, Categories: slices.Clone(w.Categories), Tags: tags, Facet: w.Facet,
		Standing: w.Standing, Rank: w.Rank, Where: where, Who: who, When: when, Layer: w.Layer, Domain: w.Domain, SourceRef: w.SourceRef, UpdatedAt: w.UpdatedAt, SpeakerVerified: w.SpeakerVerified, Topic: topic}, true, drops
}

// Domain declarations take precedence over legacy subjects. Absence of both
// keeps general records from older providers available.
func (e Entry) domain() string {
	if e.Domain != "" {
		return e.Domain
	}
	switch {
	case e.OriginSpace == "health" || slices.Contains(e.Categories, "health") || slices.Contains(e.Tags, "track:health"):
		return "health"
	case e.OriginSpace == "life" || slices.Contains(e.Tags, "track:life") || slices.Contains(e.Tags, "track:portrait"):
		return "life"
	case slices.Contains(e.Tags, "track:work"):
		return "work"
	}
	return ""
}

func (e Entry) Guarded(lang string) string {
	if e.SpeakerVerified == nil || *e.SpeakerVerified {
		return e.Text
	}
	l := i18n.Lang(lang)
	switch lang {
	case "English":
		l = "en"
	case "日本語":
		l = "ja"
	}
	return i18n.T(l, "assistant-memory.verify_speaker") + " " + e.Text
}

func (e Entry) Assistant(lang string) proto.AssistantEntry {
	d := e.domain()
	personal := (d == "" || d == "general") && (e.Where == nil || e.Where.Mode != proto.AssistantEntryApplicabilityLimited)
	return proto.AssistantEntry{ID: proto.AssistantEntryID(ExtensionEntryIDPrefix + e.ID), Text: e.Guarded(lang), OriginSpace: e.OriginSpace, Category: e.Categories, Tag: e.Tags,
		Scope: proto.AssistantEntryScope{Executor: "any", Personal: personal}, Status: "active", Where: e.Where, Who: e.Who, When: e.When, MemoryExtension: e.Source}
}

// Scene is computed by the hub. A tool or provider may narrow it, never widen it.
type Scene struct {
	wire.MemoryEntriesParams
	Assembly string
}

func (s Scene) Includes(e Entry) bool {
	d := e.domain()
	if s.Domain != "" && d != "" && d != "general" && d != s.Domain {
		return false
	}
	if len(s.Layers) > 0 && !slices.Contains(s.Layers, e.Layer) {
		return false
	}
	if s.Assembly == "track" && d != "" && d != "general" && e.OriginSpace != "" && e.OriginSpace != s.Space && (e.Where == nil || e.Where.Mode != proto.AssistantEntryApplicabilityLimited) {
		return false
	}
	if len(s.Projects) == 0 {
		return true
	}
	scoped := false
	for _, tag := range e.Tags {
		if strings.HasPrefix(strings.TrimPrefix(strings.ToLower(tag), "scope:"), "project:") {
			slug := memrecall.NormalizeProject(tag)
			if slug == "" {
				continue
			}
			scoped = true
			if slices.ContainsFunc(s.Projects, func(p string) bool { return memrecall.NormalizeProject(p) == slug }) {
				return true
			}
		}
	}
	if scoped && e.Where != nil {
		for _, p := range e.Where.Places {
			if p.Kind == proto.AssistantEntryPlaceProject && slices.Contains(s.Projects, string(p.ID)) {
				return true
			}
		}
	}
	return !scoped
}

func (s Scene) Entries(entries []Entry, lang string) []proto.AssistantEntry {
	out := make([]proto.AssistantEntry, 0, len(entries))
	for _, e := range entries {
		if s.Includes(e) {
			out = append(out, e.Assistant(lang))
		}
	}
	return out
}

// Narrow intersects tool filters with the receiving space before any RPC.
func (s *Scene) Narrow(domain string, layers []string, project string) bool {
	if domain != "" {
		if s.Domain != "" && s.Domain != domain && domain != "general" {
			return false
		}
		s.Domain = domain
	}
	if project = memrecall.NormalizeProject(project); project != "" {
		if s.Space != "" && len(s.Projects) > 0 && !slices.ContainsFunc(s.Projects, func(p string) bool { return memrecall.NormalizeProject(p) == project }) {
			return false
		}
		s.Projects = []string{project}
	}
	s.Layers = layers
	return true
}

type turnKey struct{}

// WithTurn retains the resolved space on a first turn before the conversation
// index knows the new session. An empty index result must never widen the scope.
func WithTurn(ctx context.Context, space, query string) context.Context {
	return context.WithValue(ctx, turnKey{}, [2]string{space, query})
}
func Turn(ctx context.Context) (string, string) {
	facts, _ := ctx.Value(turnKey{}).([2]string)
	return facts[0], facts[1]
}
