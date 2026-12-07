package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// The memory assembler (#13532, docs/assistant/health.md "Memory by scene"): scope and usage decide which ledger
// and memory-extension entries reach a standing channel, recall, dispatched task hand-off or Inbox helper. It reads
// no track name or kind; memoryEntryUses and memoryExtensionUses classify the two sources.

// assembleRole is who an assembly is for.
type assembleRole int

const (
	assembleStanding assembleRole = iota + 1
	assembleRecall
	assembleHandOff
	assembleInbox
)

// Byte budgets for entry text (#15312): ledger and memory-extension entries spend apart. See docs/assistant/health.md
// "Budgets" for the standing tiers and the scene rules.
const (
	memoryStandingSpaceMax    = 1536
	memoryStandingPersonalMax = 1536
	memoryHandOffMax          = 1536
	// Default standing budget when the extension states none and the owner kept the default choice.
	memoryExtensionStandingDefault = 4096
	// Most an extension may state while the owner's choice is below it; a larger choice raises the cap to itself.
	memoryExtensionStandingMost = 8192
	// Largest owner tier and stated-budget cap (32768, H5).
	memoryExtensionStandingCeiling = 32768
	memoryExtensionHandOffMax      = 1536
	// Ledger pages read newest first; older entries would not fit before newer ones.
	memoryAssemblePages = 10
)

// assembleFor is where entries go.
type assembleFor struct {
	Role assembleRole
	// Space is the receiving track ("" main); SpaceKnown says it could be told.
	Space      string
	SpaceKnown bool
	// Topic carries the categories that make sensitive entries relevant; TopicKnown says all were told.
	Topic      []string
	TopicKnown bool
	Query      string // text a hand-off or Inbox entry must bear on
	// ExtensionStanding is the extension's stated/owner standing budget, capped by the ceiling.
	ExtensionStanding int
	// H2 facts; MemoryCheck is on only when the owner switch is on, and zero values keep the old path.
	MemoryCheck      bool
	MemoryPlace      [4]string
	MemoryMain       bool
	MemoryRole       string
	MemoryNow        time.Time
	MemoryTodoClosed func(string) bool
}

// assembled is what an assembly carries, in the ledger's order, and the ids of the sensitive ones among them.
type assembled struct {
	Entries   []proto.AssistantEntry
	Sensitive []string
}

// IDs are the ids of the entries carried.
func (a assembled) IDs() []string {
	out := make([]string, 0, len(a.Entries))
	for _, e := range a.Entries {
		out = append(out, string(e.ID))
	}
	return out
}

// assembleEntries filters entries newest first, then keeps those that fit each source's budget; older smaller entries
// may still fit. Pure: info is how usage sees each entry.
func assembleEntries(entries []proto.AssistantEntry, f assembleFor, info func(proto.AssistantEntry) infoUse) assembled {
	var out assembled
	spaceLeft, personalLeft, handOffLeft := memoryStandingSpaceMax, memoryStandingPersonalMax, memoryHandOffMax
	extStandingLeft, extHandOffLeft := cmp.Or(min(f.ExtensionStanding, memoryExtensionStandingCeiling), memoryExtensionStandingDefault), memoryExtensionHandOffMax
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		u := info(e)
		ext := strings.HasPrefix(string(e.ID), memoryExtensionIDPrefix)
		if ext && f.MemoryCheck && (e.Where != nil || e.Who != nil || e.When != nil) {
			// H2: a triple-carrying entry no longer claims "any" executor; the
			// assembly's actual role stands in for the old hardcoded fallback.
			e.Scope.Executor = f.MemoryRole
		}
		if !entryCarried(e, u, f) {
			continue
		}
		size := len(e.Text)
		var left *int
		switch {
		case f.Role == assembleStanding && ext:
			left = &extStandingLeft
		case f.Role == assembleStanding && entryScene(u, f) == sceneSourceTrack:
			left = &spaceLeft
		case f.Role == assembleStanding:
			left = &personalLeft
		case f.Role == assembleHandOff && ext:
			left = &extHandOffLeft
		case f.Role == assembleHandOff:
			left = &handOffLeft
		}
		if left != nil {
			if size > *left {
				continue
			}
			*left -= size
		}
		out.Entries = append(out.Entries, e)
		if u.sensitive() {
			out.Sensitive = append(out.Sensitive, string(e.ID))
		}
	}
	slices.Reverse(out.Entries)
	slices.Reverse(out.Sensitive)
	return out
}

// entryScene is the scene an entry of info is used in for f: its own track's when it goes to a conversation of that
// track, else elsewhere; a hand-off is always one, and the Inbox's helper always works for other people.
func entryScene(info infoUse, f assembleFor) scene {
	switch f.Role {
	case assembleHandOff:
		return sceneHandOff
	case assembleInbox:
		return sceneOthers
	}
	if f.SpaceKnown && info.SourceTrack == f.Space {
		return sceneSourceTrack
	}
	return sceneElsewhere
}

// entryApplicable checks an extension entry's H2 triple. Ledger entries and
// every entry while the switch is off are unchanged.
func entryApplicable(e proto.AssistantEntry, f assembleFor) bool {
	return !f.MemoryCheck || !strings.HasPrefix(string(e.ID), memoryExtensionIDPrefix) ||
		memoryapp.Allows(e.Where, e.Who, e.When, f.MemoryPlace, f.MemoryMain, f.MemoryRole, f.MemoryNow, f.MemoryTodoClosed)
}

// entryCarried: entry e, of info, goes where f says, by usage's rule for its scene.
func entryCarried(e proto.AssistantEntry, info infoUse, f assembleFor) bool {
	if !entryApplicable(e, f) {
		return false
	}
	switch usage(info, entryScene(info, f), extensionGrant{}) {
	case usageAllow:
		// Its own track's, or a general entry the Inbox's helper may use: there only when the message bears on it.
		return f.Role != assembleInbox || memoryapp.EntryRelevant(e, f.Query)
	case usageRelevant:
		switch f.Role {
		case assembleStanding:
			return e.Scope.Personal // elsewhere's general entries are recalled, not standing, unless personal
		case assembleRecall:
			return true
		case assembleHandOff:
			return memoryapp.EntryRelevant(e, f.Query)
		}
	case usageMinimal: // sensitive, elsewhere: recalled when on topic, never standing
		return f.Role == assembleRecall && onTopic(info, f)
	case usageConfirm: // sensitive, handed out (after the owner confirmed a plan on its topic) or sent to others (never)
		return f.Role == assembleHandOff && onTopic(info, f)
	}
	return false
}

// onTopic: f's topic carries every category of info, all known. An entry whose categories are not known is never on
// topic.
func onTopic(info infoUse, f assembleFor) bool {
	if !info.Known || !f.TopicKnown || len(info.Categories) == 0 {
		return false
	}
	for _, c := range info.Categories {
		if !slices.Contains(f.Topic, c) {
			return false
		}
	}
	return true
}

// memoryEntriesFor reads the active entries p selects (personal: the receiver may see personal ones), oldest first:
// the newest memoryAssemblePages pages of them; none without a ledger.
func (s *Service) memoryEntriesFor(ctx context.Context, p proto.AssistantEntriesParams, personal bool) ([]proto.AssistantEntry, error) {
	src := s.memoryEntrySrc()
	if src == nil {
		return nil, nil
	}
	p.Status, p.Limit, p.After = "active", 200, ""
	var out []proto.AssistantEntry
	var err error
	for range memoryAssemblePages {
		var res proto.AssistantEntriesResult
		if res, err = src.NewestAssistantEntries(ctx, p, personal); err != nil {
			break
		}
		out = append(out, res.Entries...)
		if !res.HasMore || res.After == "" {
			break
		}
		p.After = res.After
	}
	slices.Reverse(out)
	return out, err
}

// assembleMemory is the entries p selects, and the memory extension's (memoryExtensionEntries; for a standing channel
// only its standing ones), as f takes them.
func (s *Service) assembleMemory(ctx context.Context, f assembleFor, p proto.AssistantEntriesParams, personal bool) (assembled, error) {
	entries, err := s.memoryEntriesFor(ctx, p, personal)
	ext := s.memoryExtensionEntries(ctx, personal)
	if f.Role == assembleStanding {
		ext = ext.standingOnly()
	}
	f.ExtensionStanding = ext.standingBudget(s.memoryExtensionStandingBytes(ctx))
	all, info := s.memorySources(ctx, entries, ext)
	if len(all) == 0 {
		return assembled{}, err
	}
	return assembleEntries(all, f, info), err
}

// assembleForConversation is where entries go for conversation sid in role r: its track, and its categories as the
// topic (conversationUse).
func (s *Service) assembleForConversation(ctx context.Context, sid string, r assembleRole) assembleFor {
	space, known := s.conversationSpace(ctx, sid)
	u := s.conversationUse(ctx, sid)
	f := assembleFor{Role: r, Space: space, SpaceKnown: known, Topic: u.Categories, TopicKnown: u.Known}
	s.checkMemoryApplicability(ctx, &f, sid, "", "", space)
	return f
}

// memoryApplicabilityOn reports assistant.memory_applicability; unset or unreadable is off.
func (s *Service) memoryApplicabilityOn(ctx context.Context) bool {
	v, ok := s.settingsLastGood(ctx)
	return ok && v.MemoryApplicability != nil && *v.MemoryApplicability
}

// checkMemoryApplicability fills f's place/role/time facts and returns at once off. space may be a value the caller
// already read; project overrides the leader-bound project for a task.
func (s *Service) checkMemoryApplicability(ctx context.Context, f *assembleFor, session, role, project string, space ...string) {
	if !s.memoryApplicabilityOn(ctx) {
		return
	}
	if role == "" {
		switch {
		case s.isMain(ctx, session):
			role = "main"
		case s.isLeader(ctx, session):
			role = "leader"
		case s.isBackgroundSession(ctx, session):
			role = "background"
		}
	}
	sp := ""
	if len(space) > 0 {
		sp = space[0]
	} else if session != "" {
		sp, _ = s.conversationSpace(ctx, session)
	}
	if project == "" && role == "leader" && session != "" {
		project, _ = s.leaderBoundProject(ctx, session)
	}
	f.MemoryCheck, f.MemoryMain, f.MemoryRole = true, role == "main", role
	f.MemoryPlace = memoryapp.CurrentPlace(memoryapp.SystemPersona, sp, project, session)
	f.MemoryNow = time.Now().In(s.location(ctx))
	f.MemoryTodoClosed = func(ref string) bool {
		if ref == "" {
			return false
		}
		st, ok := s.store().(todoStore)
		if !ok {
			return false
		}
		row, err := st.GetTodo(ctx, ref)
		return err == nil && row != nil && row.DoneAt != nil
	}
}

// journalMemory records the extension entries one rendered section carried. It is a no-op off, without a DB or
// without extension entries; a journal error never changes the memory shown.
func (s *Service) journalMemory(ctx context.Context, session, role, scene string, entries []proto.AssistantEntry, project ...string) {
	if !s.memoryApplicabilityOn(ctx) || len(entries) == 0 {
		return
	}
	var f assembleFor
	p := ""
	if len(project) > 0 {
		p = project[0]
	}
	s.checkMemoryApplicability(ctx, &f, session, role, p)
	st, ok := s.store().(memoryapp.DeliveryStore)
	if !ok {
		return
	}
	err := memoryapp.RecordDeliveries(ctx, st, proto.AssistantMemoryDelivery{
		DeliveredAt: time.Now().UTC(), ConversationID: proto.AssistantMemoryConversationID(session), Actor: proto.AssistantMemoryRole(f.MemoryRole), Scene: scene,
		Space: f.MemoryPlace[memoryapp.PlaceSpace], Project: f.MemoryPlace[memoryapp.PlaceProject],
	}, entries)
	if err != nil {
		s.logf("memory: delivery journal: %v", err)
	}
}

// standingMemory is what conversation sid's standing channel carries of the ledger: its own track's entries and
// personal general ones, the assistant's (executor assistant or any).
func (s *Service) standingMemory(ctx context.Context, sid string) (assembled, error) {
	f := s.assembleForConversation(ctx, sid, assembleStanding)
	return s.assembleMemory(ctx, f, proto.AssistantEntriesParams{Scope: &proto.AssistantEntryScopeFilter{Executor: "assistant"}}, true)
}

// recallMemory is entries, read on request in conversation sid (decisions_query), as a recall takes them.
func (s *Service) recallMemory(ctx context.Context, sid string, entries []proto.AssistantEntry) assembled {
	if len(entries) == 0 {
		return assembled{Entries: entries}
	}
	return assembleEntries(entries, s.assembleForConversation(ctx, sid, assembleRecall), s.memoryEntryUses(ctx, entries))
}

// inboxMemory is what the Inbox's helper may use of the ledger for message text: general entries the message bears
// on, never a sensitive one.
func (s *Service) inboxMemory(ctx context.Context, text string) (assembled, error) {
	f := assembleFor{Role: assembleInbox, Query: text}
	s.checkMemoryApplicability(ctx, &f, "", "background", "")
	return s.assembleMemory(ctx, f, proto.AssistantEntriesParams{Scope: &proto.AssistantEntryScopeFilter{Executor: "assistant"}}, true)
}
