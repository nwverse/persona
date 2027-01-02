package agy

import (
	"strings"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Token and context-window resolution for Antigravity rows (#12540). The node passes the launcher and the models it
// knows of; the order the sources are asked in is decided here.

// SessionContextWindow is the context window of a session whose transcript records none: the managed launcher's
// declaration, then what `agy models` reported, then the known models. The row's own model and the requested one are
// the fallbacks for an opaque transcript model. l is nil without a managed launcher.
func SessionContextWindow(s *proto.Session, transcriptModel string, used int, l *proto.ManagedLauncher, requested string) int {
	return contextWindow(l, transcriptModel, 0, used, LookupModelWindow, fallbackModels(s.Model, transcriptModel, requested)...)
}

// contextWindow resolves an Antigravity session's context window from recorded, launcher, catalog, and fallback sources.
func contextWindow(l *proto.ManagedLauncher, model string, recorded, used int, catalogLookup func(string) int, fallbackModels ...string) int {
	if recorded > 0 {
		return recorded
	}
	allModels := make([]string, 0, 1+len(fallbackModels))
	if strings.TrimSpace(model) != "" {
		allModels = append(allModels, model)
	}
	allModels = append(allModels, fallbackModels...)
	candidates := ModelCandidates(allModels...)
	if l != nil {
		if w := modelswitch.LauncherContextWindow(*l, used, candidates...); w > 0 {
			return w
		}
	}
	if catalogLookup != nil {
		for _, c := range candidates {
			if w := catalogLookup(c); w > 0 {
				return w
			}
		}
	}
	for _, m := range allModels {
		if w := modelswitch.ContextWindowOf(m, 0, used); w > 0 {
			return w
		}
	}
	return 0
}

// fallbackModels collects distinct fallback model names from session row and state.
func fallbackModels(rowModel, transcriptModel, requestedModel string) []string {
	var fallbacks []string
	if rowModel != "" && rowModel != transcriptModel {
		fallbacks = append(fallbacks, rowModel)
	}
	if requestedModel != "" && requestedModel != transcriptModel && requestedModel != rowModel {
		fallbacks = append(fallbacks, requestedModel)
	}
	return fallbacks
}

// SetContextBreakdown attaches a scaled context breakdown to s unless an exact breakdown is already present.
func SetContextBreakdown(s *proto.Session, stats transcript.ContextStats) {
	if bd := s.ContextBreakdown(); bd != nil && bd.Source == proto.ContextBreakdownExact {
		modelswitch.FillBreakdownDerived(s, bd, 0)
		return
	}
	if s.ContextTokens <= 0 || stats.Empty() {
		s.SetContextBreakdown(nil)
		return
	}
	s.SetContextBreakdown(transcript.BuildContextBreakdown(stats, int(s.ContextTokens), int(s.ContextWindow), 0, false))
}

// ContextNeedsUsage reports whether completing s's context reads its transcript usage.
func ContextNeedsUsage(s *proto.Session) bool {
	return s.UpdatedAt.IsZero() || s.ContextTokens > 0 && s.ContextBreakdown() == nil
}

// ResolveContext completes the update time and context breakdown of s from its transcript usage; readable says the
// transcript was read.
func ResolveContext(s *proto.Session, usage agytranscript.AgyTranscriptUsage, readable bool) {
	if s.UpdatedAt.IsZero() && readable && !usage.ModTime().IsZero() {
		s.UpdatedAt = usage.ModTime()
	}
	if bd := s.ContextBreakdown(); bd != nil && (bd.Source == proto.ContextBreakdownExact || s.ContextTokens > 0) {
		modelswitch.FillBreakdownDerived(s, bd, 0)
		return
	}
	s.SetContextBreakdown(nil)
	// The companion may have filtered out a rewound tail that is still on disk, or
	// live streaming / ACP usage_update may lead the last flushed transcript snapshot.
	// Pair local category weights with live counts only when disk usage is non-compacted
	// and never ahead of the live session's context or cumulative output counts.
	if s.ContextTokens > 0 && readable && usageMatchesLive(usage, s) {
		SetContextBreakdown(s, usage.ContextStats())
	}
}

// ContextWindowUnrecorded reports whether applying usage to s has to resolve the context window: neither the transcript
// nor the row has one.
func ContextWindowUnrecorded(s *proto.Session, usage agytranscript.AgyTranscriptUsage) bool {
	return usage.ContextTokens() > 0 && usage.ContextWindow() <= 0 && s.ContextWindow <= 0
}

// ApplyTranscriptContext sets s's context from its transcript's latest reply; l and requested are as
// SessionContextWindow takes them, read only when ContextWindowUnrecorded. A transcript compacted since has no context
// to show. It reports whether the transcript told either.
func ApplyTranscriptContext(s *proto.Session, usage agytranscript.AgyTranscriptUsage, l *proto.ManagedLauncher, requested string) bool {
	switch {
	case usage.ContextTokens() > 0:
		s.ContextTokens = proto.Tokens32(usage.ContextTokens())
		if usage.ContextWindow() > 0 {
			s.ContextWindow = proto.Tokens32(usage.ContextWindow())
		} else if s.ContextWindow <= 0 {
			s.ContextWindow = proto.Tokens32(SessionContextWindow(s, firstNonEmpty(usage.Model(), s.Model), usage.ContextTokens(), l, requested))
		}
	case usage.Compacted():
		s.ContextTokens, s.ContextWindow = 0, 0
	default:
		return false
	}
	SetContextBreakdown(s, usage.ContextStats())
	return true
}

func usageMatchesLive(u agytranscript.AgyTranscriptUsage, s *proto.Session) bool {
	if u.Compacted() || u.ContextTokens() <= 0 {
		return false
	}
	if u.ContextTokens() > int(s.ContextTokens) {
		return false
	}
	if out := int(s.OutputTokensValue()); out > 0 && u.OutputTokens() > out {
		return false
	}
	return true
}
