package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Antigravity (agy) transcript token accounting and model context window resolution (#12540).
// Native agy transcripts emit model, input_tokens (exclusive of cache_read_tokens), output_tokens,
// and cache_read_tokens on PLANNER_RESPONSE steps, and compact context on CHECKPOINT steps.

type agyMetaResult struct {
	meta     agy.SessionMeta
	readable bool
}

// agyWindowSources are the managed launcher and the requested model a context window is resolved with.
func (n *Node) agyWindowSources(s *proto.Session) (*proto.ManagedLauncher, string) {
	var launcher *proto.ManagedLauncher
	if l, ok := n.sessionManagedLauncher(s.SessionID, s.Launcher); ok {
		launcher = &l
	}
	if s.RequestedModel != nil && *s.RequestedModel != "" {
		return launcher, *s.RequestedModel
	}
	if n.state != nil && s.SessionID != "" {
		if st, ok := n.state.Get(s.SessionID); ok {
			return launcher, st.Model()
		}
	}
	return launcher, ""
}

func (n *Node) agyContextWindowFor(s *proto.Session) int {
	launcher, requested := n.agyWindowSources(s)
	return agy.SessionContextWindow(s, s.Model, int(s.ContextTokens), launcher, requested)
}

func (n *Node) resolveAgyContextWindowIn(s *proto.Session, pass *agyRound) {
	if s == nil {
		return
	}
	var conversation string
	if s.SourceInstanceID != runtimeowner.AgyRemoteRuntimeID {
		if h := n.runtimes.OwnerOf(s.SessionID); h != nil {
			if dir := h.AgyDataDir(); dir != "" {
				n.rememberAgyRoot(dir)
			}
			if conv, _, ok := n.agyRuntimeConversation(h, s.SessionID); ok {
				conversation = conv
			} else if !h.IsDaemon() && !h.RemoteAgent() {
				conversation, _, _ = agyswarm.ExtractConversationID(s.SessionID, s.SourceInstanceID)
			}
		} else {
			conversation, _, _ = agyswarm.ExtractConversationID(s.SessionID, s.SourceInstanceID)
		}
	}
	n.resolveAgyContextIn(s, conversation, pass)
}

func (n *Node) resolveAgyContextIn(s *proto.Session, conversation string, pass *agyRound) {
	if s.ContextTokens > 0 && s.ContextWindow <= 0 {
		s.ContextWindow = proto.Tokens32(n.agyContextWindowFor(s))
	}
	var meta agy.SessionMeta
	readable := false
	if conversation != "" && agy.ContextNeedsUsage(s) {
		meta, readable = n.agyTranscriptMetaForList(conversation, pass)
	}
	agy.ResolveContext(s, meta.Usage(), readable)
}

// agyTranscriptMeta reads the cached token usage, background work and latest turn of an agy conversation on disk.
func (n *Node) agyTranscriptMeta(conversation string) (agy.SessionMeta, bool) {
	return n.agyTranscriptMetaAt(conversation, time.Now().UTC())
}

// agyTranscriptMetaForList shares the CLI root selection and compact-first lookup among the readers of a list row.
func (n *Node) agyTranscriptMetaForList(conversation string, pass *agyRound) (agy.SessionMeta, bool) {
	return pass.agyMetaOf(conversation, n.agyTranscriptMeta)
}

// agyRound is what one list rebuild knows of Antigravity conversations.
type agyRound struct {
	// agyMetas holds compact-first CLI metadata by conversation, including misses.
	agyMetas map[string]agyMetaResult
	// agyTitleBooks are the parsed conversation_metadata.json books by path, read once however many panes are untitled.
	agyTitleBooks map[string]*agyTitleBook
}

func (p *agyRound) agyMetaOf(conversation string, read func(string) (agy.SessionMeta, bool)) (agy.SessionMeta, bool) {
	if p == nil || conversation == "" {
		return read(conversation)
	}
	if result, ok := p.agyMetas[conversation]; ok {
		return result.meta, result.readable
	}
	meta, readable := read(conversation)
	p.rememberAgyMeta(conversation, meta, readable)
	return meta, readable
}

func (p *agyRound) rememberAgyMeta(conversation string, meta agy.SessionMeta, readable bool) {
	if p == nil {
		return
	}
	if p.agyMetas == nil {
		p.agyMetas = make(map[string]agyMetaResult)
	}
	p.agyMetas[conversation] = agyMetaResult{meta: meta, readable: readable}
}

func (n *Node) agyTranscriptMetaAt(conversation string, now time.Time) (agy.SessionMeta, bool) {
	if n == nil || conversation == "" || !sessionassistant.UUIDPattern.MatchString(conversation) {
		return agy.SessionMeta{}, false
	}
	return n.agyTranscriptMetaIn(n.agyRootKnownFor(conversation), conversation, now, agyTranscriptPath)
}

func (n *Node) agyDesktopTranscriptMeta(conversation string) (agy.SessionMeta, bool) {
	if n == nil || conversation == "" || !sessionassistant.UUIDPattern.MatchString(conversation) {
		return agy.SessionMeta{}, false
	}
	now := time.Now().UTC()
	for _, root := range n.agyDesktopDataRoots() {
		if meta, ok := n.agyTranscriptMetaIn(root, conversation, now, agyTranscriptPath); ok {
			return meta, true
		}
	}
	return agy.SessionMeta{}, false
}

func (n *Node) agyTranscriptMetaIn(dir, conversation string, now time.Time, rel string) (agy.SessionMeta, bool) {
	return n.agyLocal.ReadMeta(dir, conversation, now, rel)
}

func (n *Node) mergeAgyTranscriptIn(s *proto.Session, conversation string, pass *agyRound) {
	if s == nil {
		return
	}
	if u, ok := n.agyTranscriptMetaForList(conversation, pass); ok {
		u.Background().Apply(s)
		agytranscript.ApplyActivity(s, u.Turn(), n.liveBook.AgyOff()) // the newest landed step, as a transcript row's activity (#26900)
		if s.Model == "" && u.Model() != "" {
			s.Model = u.Model()
		}
		if u.OutputTokens() > 0 {
			s.SetOutputTokens(int(u.OutputTokens()))
		}
		if s.UpdatedAt.IsZero() && !u.ModTime().IsZero() {
			s.UpdatedAt = u.ModTime()
		}
		if s.Rev == 0 && u.Size() > 0 {
			s.Rev = u.Size()
		}
		if s.Plan == nil && u.Plan() != nil {
			s.Plan = u.Plan().Clone()
		}
		n.setAgyTranscriptContext(s, u.Usage())
		return
	}
	n.resolveAgyContextIn(s, "", nil)
}

func (n *Node) setAgyTranscriptContext(s *proto.Session, u agyTranscriptUsage) {
	var launcher *proto.ManagedLauncher
	var requested string
	if agy.ContextWindowUnrecorded(s, u) {
		launcher, requested = n.agyWindowSources(s)
	}
	if !agy.ApplyTranscriptContext(s, u, launcher, requested) {
		n.resolveAgyContextIn(s, "", nil)
	}
}
