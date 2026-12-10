package assistant

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/privacy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The memory dreaming's side of the root package (memory_dream.go, memory_dream_style.go): the switch the settings
// read, the narrow reads of the settings and the conversations the passes make, and the two privacy gates, which read
// the guests, the origins, the to-dos, the info tags and the categories, and so stay with them.

// memoryDreamingOn says whether memory dreaming is on in settings v: a saved choice wins over the manager's default,
// which is false unless configured.
func (s *Service) memoryDreamingOn(ctx context.Context, v Settings) bool {
	if v.MemoryDreaming != nil {
		return *v.MemoryDreaming
	}
	return s.hello(ctx).Assistant.MemoryDreaming
}

// memoryDreaming says whether memory dreaming is on now.
func (s *Service) memoryDreaming(ctx context.Context) bool {
	return s.memoryDreamingOn(ctx, s.settings(ctx))
}

// memoryDreamBinding is the settings as a memory dreaming pass reads them: the computer, the main conversation,
// whether dreaming is on, and the computer confirmed to hold the main conversation by the same settings, worked out
// only when the pass asks.
func (s *Service) memoryDreamBinding(ctx context.Context) dreamBinding {
	cfg := s.settings(ctx)
	return newDreamBinding(cfg.MachineID, cfg.Main, s.memoryDreamingOn(ctx, cfg), func(ctx context.Context) string {
		return s.confirmedMainMachine(ctx, cfg)
	})
}

// memoryDreamShadowed says whether conversation id on machine is an assistant conversation another row shadows, by
// the settings now.
func (s *Service) memoryDreamShadowed(ctx context.Context, machine, id string) bool {
	return s.isShadowedAssistant(s.settings(ctx), machine, id)
}

// memoryDreamHoldDeletes holds conversation deletions off (conversationWrites' read lock) until the func it returns
// runs.
func (s *Service) memoryDreamHoldDeletes() func() {
	s.conversationWrites.RLock()
	return s.conversationWrites.RUnlock
}

// memoryDreamSessionBusy says whether the schedule has a turn running in session on machine.
func (s *Service) memoryDreamSessionBusy(ctx context.Context, machine, session string) bool {
	return s.schedule().SessionBusy(ctx, machine, session)
}

// memoryDreamLogicalIndex is the logical conversations by machine and session, as last read.
func (s *Service) memoryDreamLogicalIndex() (map[[2]string]*db.LogicalConversation, error) {
	_, rows, err := s.readLogicalIndex(false)
	return rows, err
}

// memoryDreamUserText is the text the owner typed in item it, as a conversation's extension reads it; false for
// anything else.
func memoryDreamUserText(it proto.Item) (string, bool) {
	msg, ok := extensionMessage(it)
	return msg.Text, ok
}

// checkDreamStyleOriginBlocked is the memory dreaming's origin isolation (memorydream's style pass and its sources'
// filter ask it through memoryDreamOriginBlocked), failing closed: the session must be on the owner's own assistant
// computer and positively verified as personal, not a guest's, an extension's or a Lark agent's, not in a space, not
// Health, not Just me, with no info tag pending, no excluded Inbox item as its origin, no to-do tied to it in a space
// or isolated, and no sensitive conversation category. It reads the settings when it runs.
func (s *Service) checkDreamStyleOriginBlocked(
	ctx context.Context,
	machine, session string,
	visCfg *assistantwire.InboxVisibilityConfig,
	devices []Device,
) bool {
	cfg := s.settings(ctx)
	if !s.sameMachine(machine, cfg.MachineID) {
		return true
	}
	if s.dreamStyleOriginSessionIsGuest(ctx, session) {
		return true
	}
	originKind, originRef, untrusted := s.dreamStyleOriginSessionInfo(ctx, session)
	if untrusted {
		return true
	}
	if originKind == OriginInbox && originRef != "" && s.ownerStyleInboxItemIDExcluded(ctx, originRef, visCfg) {
		return true
	}
	if s.infoTagWaiting.Has(session) {
		return true
	}

	verifiedPersonal := false
	if sp, _ := s.selfSpace(ctx, session); sp != "" {
		return true
	}
	dirMach := s.directionMachine(ctx, cfg, session)
	if cwd := s.callerCwd(ctx, dirMach, session); cwd != "" {
		if runSpace(proto.Session{Cwd: cwd}) != "" {
			return true
		}
		verifiedPersonal = true
	}
	noted, err := s.readNotedSpaces(ctx, []string{session})
	if err != nil {
		return true
	}
	if sp, ok := noted[session]; ok {
		if sp != "" {
			return true
		}
		verifiedPersonal = true
	}

	seenMachines := map[string]bool{}
	checkMachine := func(mid string) bool {
		mid = s.canonical(strings.TrimSpace(mid))
		if mid == "" || seenMachines[mid] {
			return false
		}
		seenMachines[mid] = true
		if s.justMeNow(mid, session) {
			return true
		}
		if c, ok := s.session(ctx, mid, session); ok {
			if spaceOf(c) != "" || runSpace(c) != "" {
				return true
			}
			if !(s.isLogicalOfflineRow(c) && c.Space == "" && c.Cwd == "") &&
				!(c.Status == proto.StatusOffline && c.Space == "" && c.Cwd == "") {
				verifiedPersonal = true
			}
		}
		if del, ok, delErr := s.deletedConversation(ctx, mid, session); delErr != nil || (ok && del.Space != "") {
			return true
		} else if ok {
			verifiedPersonal = true
		}
		return false
	}
	if checkMachine(machine) || checkMachine(cfg.MachineID) || checkMachine(cfg.mainRouteMachine()) || checkMachine(dirMach) {
		return true
	}
	for _, d := range devices {
		if checkMachine(d.ID) {
			return true
		}
	}
	if !verifiedPersonal {
		// Fail closed whenever no authoritative source confirms personal space "".
		return true
	}

	// If durable conversation categories exist, reject any conversation carrying sensitive categories
	// (or fail closed if the category store cannot be read).
	if st, durable := s.store().(infoCategoryStore); durable {
		rctx, cancel := context.WithTimeout(ctx, infoCategoryStoreTimeout)
		rows, catErr := st.InfoCategories(rctx, db.InfoCategoryConversation, []string{session})
		cancel()
		if catErr != nil {
			return true
		}
		var cats []string
		for _, r := range rows[session] {
			if !r.RemovedByUser {
				cats = append(cats, r.Category)
			}
		}
		if len(cats) > 0 {
			norm, _ := normalCategories(cats)
			if pol := policyOf(infoUse{Categories: norm, Known: true}); pol.NoKBWrite || pol.Redact || pol.ConfirmOutbound {
				return true
			}
		}
	}

	// Check every Todo (open or completed) tied to this session so a completed health/isolated
	// task cannot bypass isolation during the daily dream pass.
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return true
	}
	var related []Todo
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil {
			continue
		}
		matched := t.Origin == session || (t.Supervision != nil && t.Supervision.Supervisor == session)
		if !matched {
			for _, ag := range t.Agents {
				if ag.SessionID == session {
					matched = true
					break
				}
			}
		}
		if matched {
			related = append(related, *t)
		}
	}
	s.todos.mu.RUnlock()
	for _, t := range related {
		for _, sp := range t.Spaces {
			if strings.TrimSpace(sp.Space) != "" {
				return true
			}
		}
		if s.ownerStyleTodoBlocked(ctx, t) {
			return true
		}
	}
	return false
}

func (s *Service) dreamStyleOriginSessionIsGuest(ctx context.Context, session string) bool {
	if session == "" {
		return true
	}
	b := &s.guests
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.guestsLocked(ctx); err != nil {
		return true
	}
	return b.m[session] != nil
}

func (s *Service) dreamStyleOriginSessionInfo(ctx context.Context, session string) (origin, ref string, untrusted bool) {
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(ctx) {
		b.mu.Unlock()
		return "", "", true
	}
	o := b.m[session]
	b.mu.Unlock()
	if o == nil {
		return "", "", false
	}
	if o.Origin == OriginLarkAgent || o.Origin == OriginExtension || o.Ext != "" {
		return o.Origin, o.Ref, true
	}
	return o.Origin, strings.TrimSpace(o.Ref), false
}

// memoryDreamStyleKBWriteAllowed is the memory dreaming's check before text may become part of the knowledge base:
// the write check in ctx, the session's pending info tag and space, and the text's own info tag, failing closed.
func (s *Service) memoryDreamStyleKBWriteAllowed(ctx context.Context, text, session string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	if check := kbWriteCheckOf(ctx); check != nil {
		if err := check(text); err != nil {
			return false
		}
	}
	if session != "" {
		if s.infoTagWaiting.Has(session) {
			return false
		}
		if space, _ := s.selfSpace(ctx, session); space != "" {
			return false
		}
	}
	// Background dreaming fails closed when info.tag fails or times out, rather than writing untagged
	// content into the knowledge base.
	info, tagState := s.exitUseTagged(ctx, text, "", "")
	if tagState == privacy.TagTimedOut() {
		return false
	}
	pol := policyOf(info)
	return !pol.NoKBWrite && !pol.Redact
}
