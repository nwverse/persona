package assistant

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/kbsent"
	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// knowledgeHost is the knowledge component's Host (internal/assistant/knowledge): the Service it forwards to, held in a
// field (platform_host.go says why). Only wiring lives here; what the knowledge base does is the component's.
type knowledgeHost struct {
	platform.Base
	s *Service
}

var _ knowledge.Host = knowledgeHost{}

// newKnowledge is the knowledge base o says where to keep (nil: none), on s.
func newKnowledge(s *Service, o *knowledge.Options) *knowledge.Component {
	var opts knowledge.Options
	if o != nil {
		opts = *o
	}
	opts.ResidentSpace = recordingHost{s: s}
	opts.RecordingNowConnections = func(ctx context.Context) (map[string]bool, error) {
		return s.RecordingRuntime().RecordingConnectionIDs(ctx)
	}
	opts.BroadcastEvent = s.broadcastEvent
	return knowledge.New(knowledgeHost{s, s}, opts)
}
func (h knowledgeHost) HandleFallback(pattern string, fn http.HandlerFunc) {
	h.s.handleFallback(pattern, fn)
}
func (h knowledgeHost) Connected() bool {
	c, ok := h.s.hub.(interface{ Connected() bool })
	return !ok || c.Connected()
}

// EventPublisher is the hub when it publishes the typed kb events (BusHub.KBEvent); nil for one that does not.
func (h knowledgeHost) EventPublisher() knowledge.EventPublisher {
	p, _ := h.s.hub.(knowledge.EventPublisher)
	return p
}

// KBEvent publishes one of the knowledge base's typed events to the hub (knowledge.EventPublisher). Production's
// BusHub publishes only these two typed KB events; they never enter the public ws.broadcast path.
func (b *BusHub) KBEvent(event string, params any) error { return b.notifyHub(event, params) }
func (h knowledgeHost) Owner(ctx context.Context) string { return h.s.owner(ctx) }
func (h knowledgeHost) OwnerLanguage() i18n.Lang         { return h.s.kbOwnerLanguage() }
func (h knowledgeHost) SavedZone(ctx context.Context) (*time.Location, bool) {
	v, ok := h.s.savedSettings(ctx)
	if !ok {
		return nil, false
	}
	return v.Zone.Location(), true
}
func (h knowledgeHost) SavedOwnerAliases(ctx context.Context) ([]string, bool) {
	v, ok := h.s.savedSettings(ctx)
	return v.OwnerAliases, ok
}
func (h knowledgeHost) TopicsNow() bool                   { return h.s.kbTopicsNow() }
func (h knowledgeHost) ModuleSwitch() moduleswitch.Set    { return h.s.moduleSwitch }
func (h knowledgeHost) PurposeModel(id string) *ai.Client { return h.s.models().PurposeModel(id) }
func (h knowledgeHost) ExtensionGrant(ctx context.Context, ext string) knowledge.DocGrant {
	return h.s.extensionGrantOf(ctx, ext)
}

func (h knowledgeHost) OpenTodoProjects(ctx context.Context) ([]string, error) {
	return h.s.openTodoProjects(ctx)
}
func (h knowledgeHost) InboxOfKBChat(ctx context.Context, c *kb.Chat) []knowledge.ChatInboxItem {
	return h.s.inboxOfKBChat(ctx, c)
}
func (h knowledgeHost) AttendResume(*kb.Engine) {}

// DaySent is the knowledge base day p names, with the lines the user sent from Persona marked (kbsent): the core's,
// with or without the knowledge history import's module.
func (h knowledgeHost) DaySent(ctx context.Context, e *kb.Engine, p assistantwire.KBDayParams) (assistantwire.KBDayResult, error) {
	return kbsent.Day(ctx, h.s.store(), feedwindow.DayStart, e, p)
}
func (h knowledgeHost) EveningClock() (int, int) {
	ctx, cancel := context.WithTimeout(h.s.runCtx(), 5*time.Second)
	defer cancel()
	return h.s.schedule().EveningClock(ctx)
}
func (h knowledgeHost) FinalPasses(ctx context.Context) { h.s.finalPasses(ctx) }
func (h knowledgeHost) HubSweep(*kb.Engine)             {}
func (h knowledgeHost) MeetingRoomsSweep(ctx context.Context, e *kb.Engine) {
	h.s.RecordingRuntime().SweepRooms(ctx, e)
}
func (h knowledgeHost) MinutesDaysNow() int        { return h.s.minutesDaysNow() }
func (h knowledgeHost) RecordingAudioDaysNow() int { return h.s.recordingAudioDaysNow() }
func (h knowledgeHost) RecordingHook(e *kb.Engine) {
	if h.RecordingModuleOn() && e != nil {
		// Candidate mode owns minutes, titles, recaps and meeting events in its own process. The provider still keeps
		// Core summary/audio capabilities and gives KB a non-nil module-present state for retention semantics.
		runtime := h.s.RecordingRuntime()
		e.HookRecording(func(recordingwire.Core, recordingwire.WritersInCore, recordingwire.OtherDayRecaps) recordingwire.Hooks {
			return recordingwire.Hooks{Provider: meetingbook.NewCandidateEnhancement(e, runtime)}
		})
	}
}
func (h knowledgeHost) RecordingOn() bool           { return h.s.recordingModuleOn() }
func (h knowledgeHost) RecordingModuleOn() bool     { return h.s.RecordingRuntime().ModuleOn() }
func (h knowledgeHost) RecordingTextDaysNow() int   { return h.s.recordingTextDaysNow() }
func (h knowledgeHost) RecordingWait(time.Duration) {}
func (h knowledgeHost) TranscriptionReadyCached() bool {
	return h.s.transcriptionReady.CachedMeeting(h.s.transcriptionSource())
}
func (h knowledgeHost) TaskLessonRoutes(engine func(http.ResponseWriter, *http.Request) *kb.Engine) {
	h.s.taskLessonRoutes(engine)
}

// HistoryNotice pushes the knowledge history import's notice to the owner (knowledgeuihost.Host's Notify), counted
// as the import's card.
func (h knowledgeHost) HistoryNotice(ctx context.Context, title, body string) {
	id, _ := ctx.Value(knowledgeuihost.NoticeKey{}).(string)
	if id != "" && !h.s.notifyLog().ClaimOnce(ctx, id) {
		return
	}
	_ = h.s.ownerNotice(ctx, cardKBHistory, cmp.Or(id, "ntf_"+randomHex(8)), title, body, "", deeplink.Knowledge(""))
}
func (h knowledgeHost) OutageNotice(ctx context.Context, id, title, body string) error {
	return h.s.ownerNotice(ctx, cardKBOutage, id, title, body, "kb-outage:"+id, deeplink.Knowledge(""))
}

// ownerNotice pushes and records a P1 notice. An app that cannot open link opens the main conversation.
func (s *Service) ownerNotice(ctx context.Context, source, id, title, body, related, link string) error {
	cfg := s.settings(ctx)
	res, err := s.pushResult(withCard(ctx, source), Notification{
		ID: id, Subtitle: "Persona", DeviceID: cfg.MachineID, SessionID: cfg.Main,
		Title: title, Body: body, Level: "P1", RelatedKey: related, Link: link,
	})
	if err == nil || source == cardKBHistory {
		var reason string
		if err != nil {
			reason = err.Error()
		}
		s.recordNotification(ctx, notificationEntry{id: id, pushLevel: "P1", kind: assistantwire.NotificationKindNotifyUser,
			source: source, title: title, body: body, machineID: cfg.MachineID, sessionID: cfg.Main,
			held: res.Held, heldReason: res.Reason, needsOwner: source == cardKBHistory, deliveryFailed: err != nil, deliveryReason: reason})
	}
	return err
}

// MemoryBinding is also called immediately before dispatch. Never infer a
// destination from the text of a main conversation or from a worker's task.
func (h knowledgeHost) MemoryBinding(ctx context.Context, session, project string) (string, time.Time, error) {
	b := h.memoryBindings(ctx, map[string]string{session: project}, false)[session]
	return b.Machine, b.Since, b.Err
}

func (h knowledgeHost) MemoryReadable(ctx context.Context, selected map[string]string) map[string]error {
	return kbtools.BindingErrors(h.memoryBindings(ctx, selected, true))
}

// ConversationMemory is what the knowledge base reads conversations with, for the integration tests.
func (s *Service) ConversationMemory() knowledgeHost { return knowledgeHost{s: s} }

// memoryBindings reads what the store holds once for all of selected, and nothing of it is kept for a later call.
func (h knowledgeHost) memoryBindings(ctx context.Context, selected map[string]string, recall bool) map[string]kbwire.MemoryBinding {
	s, cfg, ids := h.s, h.s.settings(ctx), slices.Collect(maps.Keys(selected))
	ctx = context.WithValue(ctx, &s.prefs.profile, &cfg)
	spaces := s.notedSpaces(ctx, ids)
	if !recall { // a send may look further than the notes
		kbtools.KnownSpaces(spaces, s.conversationSpaces(ctx, ids), func(t spaceTold) (string, bool) { return t.space, t.known })
	}
	granted := map[string]bool{}
	if writer, ok := s.ext.(interface{ ConversationExtension() string }); ok { // judged by the trust the owner gave it
		rules, grant := s.trackRules(ctx, ""), s.extensionGrantOf(ctx, writer.ConversationExtension())
		infoTagOf(s).CategoryStatesIn(ctx, ids, "", true, func(id string, cats []string, _, ok bool) {
			granted[id] = usage(infoUse{Categories: cats, Known: ok && !s.infoTagWaiting.Has(id), Rules: rules}, sceneExtension, grant) != usageDeny
		})
	}
	available, roles := kbtools.ConversationsAvailable(ctx, s.store(), s.physicalAliases(cfg.MachineID), ids, s.conversationAvailable), s.supervisors(ctx)
	return kbtools.BindConversations(selected, func(id, project string) (string, time.Time, error) {
		machine, main := s.directionMachine(ctx, cfg, id), cfg.Main == id
		role := kbtools.ConversationRoleAllowed(main, roles.SupervisionRoleOf(ctx, id).IsLeader(), project)
		if err := kbtools.ConversationEligible(s.canReadPersonalMemory(ctx, machine, id), available(machine, id), kbtools.InMainSpace(spaces, id), role, granted[id]); err != nil || main {
			return machine, time.Time{}, err
		}
		return kbtools.ConversationBinding(ctx, &s.convProjects, s.store(), s.directions().Of(id), machine, id, project)
	})
}

func (h knowledgeHost) MemoryWindow(ctx context.Context, machine, session, project string, since time.Time, start kbwire.ConversationCursor, full func([]kbwire.ConversationLine) bool) (kbwire.ConversationWindow, error) {
	s := h.s
	return kbtools.MemoryWindow(ctx, machine, session, since, start, full, s.store(), s.accept, s.session, s.conversationHistoryOptions, s.call, func(ids map[string]bool) (map[string]string, error) {
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return nil, err
		}
		tasks, err := s.todos.read(ctx, ids, func(t *Todo) bool {
			return kbtools.ConversationTask(t.ID, t.ItemType, t.Project, supervisorOf(*t), t.Origin, session, project)
		})
		if err != nil || len(tasks) == 0 {
			return nil, err
		}
		keys, shown := kbtools.TaskTitles(tasks, func(t Todo) (string, string) { return t.ID, t.Title })
		verdicts, err := s.todoVerdictsReadFor(ctx, keys, nil, nil, workerOutcomeBlocked)
		return shown(func(id string) bool { v, known := verdicts[id]; return known && v == todoShown }), err
	})
}

// OriginalConversations enumerates the owner's own Assistant rows only.
// A dispatch repeats the same checks for its one row. No enumeration runs
// in the caller's recall budget.
func (h knowledgeHost) OriginalConversations(ctx context.Context, only string) map[string]kbwire.OriginalConversation {
	s := h.s
	cfg := s.settings(ctx)
	ctx = context.WithValue(ctx, &s.prefs.profile, &cfg)
	if s.devs == nil {
		return nil
	}
	// Read the node's flags before presentation decoration and check the
	// hub's archive marks independently. Never restore a row by scanning.
	var rows []proto.Session
	if only != "" {
		row, ok := s.devs.Session(cfg.MachineID, only)
		if !ok {
			return nil
		}
		rows = []proto.Session{row}
	} else {
		rows, _, _ = nodeSessionsSnapshot(s, cfg.MachineID, nil, false)
	}
	if _, _, err := s.archivedRow(ctx, cfg.MachineID, cfg.Main); err != nil {
		return nil
	}
	candidates := map[string]kbwire.OriginalConversation{}
	roles := s.supervisors(ctx)
	for _, row := range rows {
		id := row.SessionID
		if id == "" || !row.Assistant || row.Archived || s.agentArchives.snapshot.Archived(cfg.MachineID, row) || row.IsSubagent || row.ParentSessionID != "" || row.SourceKind != "" || row.OpenedBy != "" || roles.SupervisionRoleOf(ctx, id).IsBackground() {
			continue
		}
		origin, known := s.origins().Of(ctx, id)
		if !known || origin.Noted() && !origin.Is(conversationhistory.OriginUser) || row.Origin != "" && row.Origin != conversationhistory.OriginUser {
			continue
		}
		d, has, loaded := s.directions().Snapshot(ctx, id)
		if !loaded || has && (d.EndedAt != nil || d.Outside != nil) {
			continue
		}
		project, since, err := s.convProjects.Binding(ctx, s.store(), id)
		if err != nil {
			continue
		}
		b := kbwire.OriginalConversation{Machine: cfg.MachineID, Updated: row.UpdatedAt, Binding: project, BoundAt: since, Direction: has, DirectionProject: d.Project, DirectionAt: d.At, DirectionSince: d.ProjectSince}
		if has {
			if d.Project != "" && project != "" && project != d.Project {
				continue
			}
			project = cmp.Or(d.Project, project)
			if d.ProjectSince.After(since) {
				since = d.ProjectSince
			}
			if d.At.After(since) {
				since = d.At
			}
		}
		if cfg.Main == id {
			project = ""
		}
		b.Project, b.Since = project, since
		candidates[id] = b
	}
	ids := slices.Collect(maps.Keys(candidates))
	spaces := s.notedSpaces(ctx, ids)
	available := kbtools.ConversationsAvailable(ctx, s.store(), s.physicalAliases(cfg.MachineID), ids, s.conversationAvailable)
	writer, ok := s.ext.(interface{ ConversationExtension() string })
	if !ok {
		return nil
	}
	rules, grant := s.trackRules(ctx, ""), s.extensionGrantOf(ctx, writer.ConversationExtension())
	out := map[string]kbwire.OriginalConversation{}
	infoTagOf(s).CategoryStatesIn(ctx, ids, "", true, func(id string, cats []string, _, ok bool) {
		b := candidates[id]
		granted := usage(infoUse{Categories: cats, Known: ok && !s.infoTagWaiting.Has(id), Rules: rules}, sceneExtension, grant) != usageDeny
		if kbtools.ConversationEligible(s.canReadPersonalMemory(ctx, b.Machine, id), available(b.Machine, id), kbtools.InMainSpace(spaces, id), true, granted) == nil {
			out[id] = b
		}
	})
	return out
}

// Only returned candidates need this last, in-memory check.
func (h knowledgeHost) OriginalCurrent(id string, b kbwire.OriginalConversation) bool {
	_, archived := h.s.agentArchives.snapshot.ArchivedAt(b.Machine, id)
	return !archived && h.s.convProjects.Matches(id, b.Binding, b.BoundAt) && h.s.directions().Matches(id, b.DirectionProject, b.DirectionAt, b.DirectionSince, b.Direction)
}
