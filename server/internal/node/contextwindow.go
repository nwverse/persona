package node

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Context usage of a session for the apps' agent rows and session header (#2430). The numbers come from the
// transcript tail readQuickMetaSince already parses: the latest reply's input tokens (transcript.Meta.ContextTokens)
// and, for Codex, the window its rollout records. Nothing here reads a file.

// setContext copies cached title provenance and cumulative output alongside the context fields.
// The context fields stay zero (and so off the wire) while the transcript has no reply yet.
func setContext(s *proto.Session, m metadata.Meta) {
	if m.Tail().Codex && m.Tail().ServiceTier != "" {
		s.ServiceTier = m.Tail().ServiceTier
	}
	s.SetOutputTokens(m.Tail().OutputTokens)
	s.ContextRestartRecommended = m.ContextRestartRecommended()
	s.TitleManual = s.TitleManual || m.Tail().TitleManual
	if m.Tail().Title != "" && s.Title == m.Tail().Title || m.Tail().Title == "" && m.Tail().TitleSource == "prompt" {
		// A terminal's tool-only fallback still has known transcript provenance
		// once the complete scan proves that no custom/AI title exists.
		s.TitleSource = proto.ParseTitleSource(m.Tail().TitleSource)
	}
	s.SetContextSampleTime(m.Tail().ContextAt)
	if m.Tail().ContextTokens <= 0 {
		s.SetContextSampleTime(time.Time{})
		s.SetContextBreakdown(nil)
		s.SetPromptCache(nil)
		return
	}
	if m.Tail().Codex {
		s.SetPromptCache(nil) // Claude Code's cache lifetimes only (#18249); a Codex rollout reports none
	} else {
		s.SetPromptCache(proto.NewPromptCache(m.Tail().ContextAt, m.Tail().CacheTTL, m.Tail().ContextTokens))
	}
	s.ContextTokens = proto.Tokens32(m.Tail().ContextTokens)
	s.ContextWindow = proto.Tokens32(transcriptindex.ContextWindowOf(m.Tail().Model, m.Tail().ContextWindow, m.Tail().ContextTokens))
	if m.Tail().ContextStats.Native == nil {
		if existing := s.ContextBreakdown(); existing != nil && existing.Source == proto.ContextBreakdownExact {
			fillBreakdownDerived(s, existing, 0)
			return
		}
	}
	s.SetContextBreakdown(transcript.BuildContextBreakdown(m.Tail().ContextStats, int(s.ContextTokens), int(s.ContextWindow), 0, m.Tail().ContextFullWindow))
}

// setRuntimeContext is setContext for a runtime's session whose conversation is a transcript here (Paseo). The model
// the runtime runs it as decides the window when it names the 1M variant: the transcript records the id without the
// suffix, and behind a gateway another id altogether, so such a session read as 200k, or as no window at all, until
// a reply passed 200k (#4496). A window the transcript records itself stays, and so does the transcript's word while
// the session answers as another model: a refusal's fallback, or a reply from a Claude model that is not the one the
// runtime names (an overload fallback). The title is the runtime's too: it is the first prompt only when it is what
// Paseo makes of that prompt (runtimetitle.go, #8133).
func setRuntimeContext(s *proto.Session, m metadata.Meta) {
	setContext(s, m)
	runtimereg.TitleSource(s, m.Tail().First)
	if s.ContextTokens == 0 || m.Tail().ContextWindow > 0 || m.Tail().ModelFallback != nil {
		return
	}
	run := strings.ToLower(strings.TrimSpace(s.Model))
	if !strings.HasSuffix(run, modelswitch.OneMillionSuffix) {
		return
	}
	run = strings.TrimSuffix(run, modelswitch.OneMillionSuffix)
	said := strings.ToLower(strings.TrimSpace(m.Tail().Model))
	// Two Claude ids that are not one model (neither begins the other: a transcript may add the model's date).
	if strings.HasPrefix(run, "claude-") && strings.HasPrefix(said, "claude-") && !strings.HasPrefix(said, run) && !strings.HasPrefix(run, said) {
		return
	}
	s.ContextWindow = transcriptindex.ClaudeWindow1M
	if existing := s.ContextBreakdown(); existing != nil && existing.Source == proto.ContextBreakdownExact {
		fillBreakdownDerived(s, existing, 0)
		return
	}
	s.SetContextBreakdown(transcript.BuildContextBreakdown(m.Tail().ContextStats, int(s.ContextTokens), int(s.ContextWindow), 0, m.Tail().ContextFullWindow))
}

// sessionManagedLauncher returns the managed launcher associated with session id (explicit row Launcher first, else
// ownLauncher: state record, runtime row, or inferred shell/managed launcher).
func (n *Node) sessionManagedLauncher(id, explicit string) (proto.ManagedLauncher, bool) {
	if n == nil {
		return proto.ManagedLauncher{}, false
	}
	name := explicit
	if name == "" && id != "" {
		if n.state != nil {
			if st, ok := n.state.Get(id); ok && st.Launcher() != "" {
				name = st.Launcher()
			}
		}
		if name == "" {
			if s, _, listed := n.runtimes.RowOf(id); listed && s.Launcher != "" {
				name = s.Launcher
			}
		}
		if name == "" {
			name = n.inferLauncher(id)
		}
	}
	if name == "" {
		return proto.ManagedLauncher{}, false
	}
	return n.managed.Launcher(name)
}

// sessionFallbackModels returns the session's configured/displayed model IDs to try after m.model when no refusal or
// cross-Claude overload fallback occurred on the latest reply.
func (n *Node) sessionFallbackModels(s *proto.Session, m metadata.Meta) []string {
	if s == nil || m.Tail().ModelFallback != nil || transcriptindex.DifferentClaudeModels(s.Model, m.Tail().Model) {
		return nil
	}
	var requested string
	if s.RequestedModel != nil && *s.RequestedModel != "" {
		requested = *s.RequestedModel
	} else if n != nil && n.state != nil && s.SessionID != "" {
		if st, ok := n.state.Get(s.SessionID); ok && st.Model() != "" {
			requested = st.Model()
		}
	}
	hasShown := s.Model != "" && s.Model != m.Tail().Model
	hasReq := requested != "" && requested != m.Tail().Model && requested != s.Model
	switch {
	case hasShown && hasReq:
		return []string{s.Model, requested}
	case hasShown:
		return []string{s.Model}
	case hasReq:
		return []string{requested}
	default:
		return nil
	}
}

// sessionContextWindow computes the context window for session id from quickMeta m, falling back to its managed
// launcher's MaxContext / Models when the transcript itself records no window.
func (n *Node) sessionContextWindow(id, explicitLauncher string, s *proto.Session, m metadata.Meta) int {
	if m.Tail().ContextWindow > 0 {
		return m.Tail().ContextWindow
	}
	l, ok := n.sessionManagedLauncher(id, explicitLauncher)
	if !ok {
		return transcriptindex.ContextWindowOf(m.Tail().Model, m.Tail().ContextWindow, m.Tail().ContextTokens)
	}
	// When the reply came from a refusal or overload fallback onto a known Claude model, keep that fallback model's own
	// window rather than attributing the configured launcher's capacity to it.
	if s != nil && (m.Tail().ModelFallback != nil || transcriptindex.DifferentClaudeModels(s.Model, m.Tail().Model)) {
		if w := transcriptindex.ContextWindowOf(m.Tail().Model, m.Tail().ContextWindow, m.Tail().ContextTokens); w > 0 {
			return w
		}
		return transcriptindex.ContextWindowWithLauncher(&l, m.Tail().Model, m.Tail().ContextWindow, m.Tail().ContextTokens)
	}
	return transcriptindex.ContextWindowWithLauncher(&l, m.Tail().Model, m.Tail().ContextWindow, m.Tail().ContextTokens, n.sessionFallbackModels(s, m)...)
}

// sessionAutoCompactThreshold returns the session's explicitly known auto-compact token threshold
// from in-memory node state, managed launcher configuration, or active assistant process policy.
// Returns 0 when not explicitly known (never fabricated).
func (n *Node) sessionAutoCompactThreshold(id, explicitLauncher string, window int) int {
	if n == nil {
		return 0
	}
	managed, _ := n.sessionManagedLauncher(id, explicitLauncher)
	return n.Assistants().CompactThreshold(n.state, id, managed.CompactWindow, window)
}

func fillBreakdownDerived(s *proto.Session, existing *proto.ContextBreakdown, autoCompact int) {
	if s == nil || existing == nil {
		return
	}
	cp := existing.Clone()
	if cp.Free == nil && s.ContextWindow > 0 && s.ContextTokens > 0 {
		cp.Free = proto.Int(max(int(s.ContextWindow)-int(s.ContextTokens), 0))
	}
	if cp.AutoCompactThreshold == nil && autoCompact > 0 {
		if s.ContextWindow > 0 && autoCompact > int(s.ContextWindow) {
			autoCompact = int(s.ContextWindow)
		}
		cp.AutoCompactThreshold = proto.Int(autoCompact)
	}
	s.SetContextBreakdown(cp)
}

// setSessionContext is setContext with a managed-launcher fallback when the transcript records no context window.
func (n *Node) setSessionContext(s *proto.Session, m metadata.Meta) {
	var native *proto.ContextBreakdown
	if s != nil {
		if existing := s.ContextBreakdown(); existing != nil && existing.Source == proto.ContextBreakdownExact {
			native = existing.Clone()
		}
	}
	setContext(s, m)
	if s == nil || s.ContextTokens == 0 {
		return
	}
	if m.Tail().ContextWindow <= 0 {
		s.ContextWindow = proto.Tokens32(n.sessionContextWindow(s.SessionID, s.Launcher, s, m))
	}
	autoCompact := n.sessionAutoCompactThreshold(s.SessionID, s.Launcher, int(s.ContextWindow))
	if native != nil && m.Tail().ContextStats.Native == nil {
		fillBreakdownDerived(s, native, autoCompact)
		return
	}
	if existing := s.ContextBreakdown(); existing != nil && existing.Source == proto.ContextBreakdownExact {
		fillBreakdownDerived(s, existing, autoCompact)
		return
	}
	s.SetContextBreakdown(transcript.BuildContextBreakdown(m.Tail().ContextStats, int(s.ContextTokens), int(s.ContextWindow), autoCompact, m.Tail().ContextFullWindow))
}

// setRuntimeSessionContext is setRuntimeContext with a managed-launcher fallback when the transcript records no window.
func (n *Node) setRuntimeSessionContext(s *proto.Session, m metadata.Meta) {
	var native *proto.ContextBreakdown
	if s != nil {
		if existing := s.ContextBreakdown(); existing != nil && existing.Source == proto.ContextBreakdownExact {
			native = existing.Clone()
		}
	}
	setRuntimeContext(s, m)
	if s == nil || s.ContextTokens == 0 {
		return
	}
	if m.Tail().ContextWindow <= 0 {
		if l, ok := n.sessionManagedLauncher(s.SessionID, s.Launcher); ok {
			if m.Tail().ModelFallback != nil || transcriptindex.DifferentClaudeModels(s.Model, m.Tail().Model) {
				if s.ContextWindow == 0 {
					s.ContextWindow = proto.Tokens32(transcriptindex.ContextWindowWithLauncher(&l, m.Tail().Model, m.Tail().ContextWindow, m.Tail().ContextTokens))
				}
			} else if w := transcriptindex.ContextWindowWithLauncher(&l, m.Tail().Model, m.Tail().ContextWindow, m.Tail().ContextTokens, n.sessionFallbackModels(s, m)...); w > 0 {
				// Keep a runtime's explicit [1m] variant at 1M when MaxContext is unset and the catalog entry says 200k.
				if !(l.MaxContext <= 0 && w == transcriptindex.ClaudeWindow && s.ContextWindow == transcriptindex.ClaudeWindow1M) {
					s.ContextWindow = proto.Tokens32(w)
				}
			}
		}
	}
	autoCompact := n.sessionAutoCompactThreshold(s.SessionID, s.Launcher, int(s.ContextWindow))
	if native != nil && m.Tail().ContextStats.Native == nil {
		fillBreakdownDerived(s, native, autoCompact)
		return
	}
	if existing := s.ContextBreakdown(); existing != nil && existing.Source == proto.ContextBreakdownExact {
		fillBreakdownDerived(s, existing, autoCompact)
		return
	}
	s.SetContextBreakdown(transcript.BuildContextBreakdown(m.Tail().ContextStats, int(s.ContextTokens), int(s.ContextWindow), autoCompact, m.Tail().ContextFullWindow))
}
