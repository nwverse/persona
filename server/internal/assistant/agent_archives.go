package assistant

import (
	"context"
	"encoding/json"
	"time"

	agentarchive "github.com/nwverse/persona/server/internal/assistant/agent/archive"
	agentidle "github.com/nwverse/persona/server/internal/assistant/agent/archive/idle"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) archives() *agentarchive.Owner {
	h := s.agentArchiveHost()
	return s.agentArchives.Connect(h)
}

func (s *Service) idleArchives() *agentidle.Owner {
	return s.agentIdle.Connect(s.agentArchiveHost(), s.archives())
}

// agentArchiveHost is the root's only adapter to the archive packages. Embedding the two shared ports keeps the Base and
// session lookup methods out of the component's own width; every archive-specific method is a one-line forwarding
// statement. It also satisfies the call-time AutoHost, ToolHost, SupersededHost and EndedHost interfaces.
type agentArchiveHost struct {
	platform.Base
	platform.SessionLookup
	s *Service
}

func (s *Service) agentArchiveHost() agentArchiveHost {
	return agentArchiveHost{Base: s, SessionLookup: s, s: s}
}

var (
	_ agentarchive.Host           = agentArchiveHost{}
	_ agentidle.Host              = agentArchiveHost{}
	_ agentarchive.AutoHost       = agentArchiveHost{}
	_ agentarchive.ToolHost       = agentArchiveHost{}
	_ agentarchive.SupersededHost = agentArchiveHost{}
	_ agentarchive.EndedHost      = agentArchiveHost{}
)

func (h agentArchiveHost) Call(ctx context.Context, m, method string, params, out any) error {
	return h.s.call(ctx, m, method, params, out)
}
func (h agentArchiveHost) NodeCall(ctx context.Context, m, method string, params, out any) error {
	return h.s.nodeCall(ctx, m, method, params, out)
}
func (h agentArchiveHost) PhysicalSession(m, id string) (proto.Session, bool) {
	if d := h.s.logicalHistory().PhysicalDevices(); d != nil {
		return d.Session(m, id)
	}
	return proto.Session{}, false
}
func (h agentArchiveHost) MarkSeen(ctx context.Context, m, id string, at time.Time) {
	h.s.fleet.list.MarkRead(ctx, activityHost{h.s}, m, id, at)
}
func (h agentArchiveHost) Late() {
	fleetinventory.EachMachine(h.s.devs, h.s.HiddenAgentDirsChanged)
}

func (h agentArchiveHost) Canonical(m string) string { return h.s.canonical(m) }
func (h agentArchiveHost) Machine(id string) (string, bool) {
	m, ok := h.s.fleetMachineByID(id, false)
	return m.ID, ok
}
func (h agentArchiveHost) Machines() []string {
	var ids []string
	for _, m := range h.s.listFleetMachines(false) {
		ids = append(ids, m.ID)
	}
	return ids
}
func (h agentArchiveHost) Connection() agentidle.MachineStatus { return h.s.devs }
func (h agentArchiveHost) Unarchived(m string) ([]proto.Session, error) {
	rows, known := h.s.decoratedUnarchived(m, false)
	if !known {
		return nil, errUnknownSessionList
	}
	return rows, nil
}
func (h agentArchiveHost) Fold(m string, rows []proto.Session) {
	h.s.foldInventory(m, rows)
	h.s.decorateConversationWork(m, rows)
}
func (h agentArchiveHost) ReadNodeSession(m, id string) (proto.Session, bool, error) {
	return h.s.readNodeSession(m, id)
}
func (h agentArchiveHost) NodeSession(m, id string) (proto.Session, bool) {
	return h.s.logicalHistory().NodeSessionNoDB(m, id)
}
func (h agentArchiveHost) DecoratedSession(m, id string) (proto.Session, bool) {
	return h.s.decoratedSession(m, id)
}
func (h agentArchiveHost) Visible(m string, rows []proto.Session) []proto.Session {
	return fleetinventory.WithoutBlockedBots(m, rows, h.s.agentDirs)
}

func (h agentArchiveHost) PublishList(m string) []proto.Session { return h.s.publishList(m) }
func (h agentArchiveHost) PublishListAtArchiveMark(m string, mark ...uint64) ([]proto.Session, bool) {
	return h.s.publishListAtArchiveMark(m, mark...)
}
func (h agentArchiveHost) RefreshDirectionTree(now bool) { h.s.refreshDirectionTree(now) }
func (h agentArchiveHost) MarkRead(ctx context.Context, row proto.Session) {
	h.s.fleet.list.MarkArchiveRead(ctx, activityHost{h.s}, row)
}
func (h agentArchiveHost) Reclaim(ctx context.Context, m, id, dir string) {
	h.s.managedWorkspace().ReclaimOnArchiveAsync(ctx, m, id, dir)
}
func (h agentArchiveHost) EndDepartedCodexQuestions(m string) { h.s.endDepartedCodexQuestions(m) }
func (h agentArchiveHost) WithdrawScreenCards(row proto.Session, keep func(proto.Interaction) bool) int {
	return h.s.withdrawScreenCards(row, keep)
}

func (h agentArchiveHost) PendingInteractions() []proto.Interaction { return h.s.pendingInteractions() }
func (h agentArchiveHost) Resolve(id string, resolution proto.Resolution) error {
	return h.s.resolve(id, resolution)
}
func (h agentArchiveHost) Directions(ctx context.Context) (map[string]direction.Direction, bool) {
	return h.s.directions().All(ctx)
}
func (h agentArchiveHost) MainConversationID(ctx context.Context) string {
	return h.s.settings(ctx).Main
}
func (h agentArchiveHost) Leader(ctx context.Context, id string) bool {
	return h.s.supervisionRoleOf(ctx, id).IsLeader()
}
func (h agentArchiveHost) SessionActivityReason(ctx context.Context, m, sid string, now time.Time) string {
	return h.s.sessionActivityReason(ctx, m, sid, now)
}

func (h agentArchiveHost) AutoArchivePolicy(ctx context.Context) archiveread.AutoArchivePolicy {
	return h.s.settings(ctx).Archiving.Policy()
}
func (h agentArchiveHost) FiledSessions(ctx context.Context) (map[[2]string]bool, error) {
	return h.s.directionFiledSessions(ctx, h.s.settings(ctx))
}
func (h agentArchiveHost) PinnedSessions(m string) func(string) bool {
	return h.s.agentPrefs().PinnedMatcher(m)
}
func (h agentArchiveHost) SnoozedSession(m string, row proto.Session, now time.Time) bool {
	return h.s.agentPrefs().IsSnoozed(m, row, now)
}
func (h agentArchiveHost) ClosesEnded(ctx context.Context) bool {
	return h.s.settings(ctx).Closing.ClosesEnded()
}

func (h agentArchiveHost) TodoInputs() ([]archiveread.TodoLinkInput, map[[2]string]bool) {
	return h.s.book().ArchiveInputs()
}
func (h agentArchiveHost) TodosLoaded() bool { return h.s.todosLoaded() }
func (h agentArchiveHost) EnsureTodosLoaded(ctx context.Context) error {
	return h.s.ensureTodosLoaded(ctx)
}
func (h agentArchiveHost) ResponsibleSessions() []todobook.SessionRef {
	return h.s.book().ResponsibleSessions()
}
func (h agentArchiveHost) TodoActive(key [2]string) bool {
	_, ok := h.s.book().ActiveTodo(key)
	return ok
}
func (h agentArchiveHost) ReserveIdleClose(mid string, ids []string) (func(), string, bool) {
	return h.s.reserveIdleClose(mid, ids)
}
func (h agentArchiveHost) CheckOpen(mid string, ids []string) string {
	return h.s.checkOpenForArchive(mid, ids)
}

func (h agentArchiveHost) TodosHidden(ctx context.Context, ids []string) map[string]bool {
	return h.s.todosHidden(ctx, ids, nil)
}
func (h agentArchiveHost) Manager() string { return h.s.id }
func (h agentArchiveHost) WithExtensionReader(ctx context.Context, ext string) context.Context {
	return h.s.withExtensionReader(ctx, ext)
}
func (h agentArchiveHost) ExtensionHides(ctx context.Context, space string) bool {
	return h.s.extensionHides(ctx, space)
}
func (h agentArchiveHost) Restricted(ctx context.Context) bool {
	return !readerGrant(ctx).scope.CoversEverything()
}

func (h agentArchiveHost) FindAgentFor(ctx context.Context, machine, self, wantedMachine, session string, action custody.Action) (assistantwire.Device, proto.Session, error) {
	return h.s.findAgentFor(ctx, machine, self, wantedMachine, session, action)
}
func (h agentArchiveHost) Release(ctx context.Context, m, self string, target assistantwire.Device, row proto.Session, mode custody.Release, args json.RawMessage) (agentarchive.CloseResult, string, error) {
	rel, err := h.s.custodyRelease(ctx, custodyReleaseRequest{CallerMachine: m, CallerSession: self, Target: target, Session: row, Mode: mode, Tool: "agent_archive", Args: args})
	return rel.CloseResult, rel.DeclinedText, err
}
func (h agentArchiveHost) DismissAgentSendReplyTarget(self string, ref todobook.SessionRef, at time.Time) {
	h.s.dismissAgentSendReplyTarget(self, ref, at)
}

func (h agentArchiveHost) SupersededAgents() []todobook.AgentLink {
	return h.s.book().SupersededAgents()
}
func (h agentArchiveHost) SupersededCurrent(link todobook.AgentLink) bool {
	return h.s.book().SupersededLinkCurrent(link)
}
func (h agentArchiveHost) DoneTaskAgentRow(ctx context.Context, lists map[string]map[string]proto.Session, link todobook.AgentLink) (proto.Session, bool) {
	return h.s.doneTaskAgentRow(ctx, lists, supersededAgent(link))
}
func (h agentArchiveHost) RetireSuperseded(ctx context.Context, link todobook.AgentLink, row proto.Session) {
	h.s.archiveRetiredTaskAgent(ctx, supersededAgent(link), row)
}
func (h agentArchiveHost) ListedSessions(ctx context.Context, m string) ([]proto.Session, error) {
	return h.s.listedSessions(ctx, m)
}

// archiveSessionLinks builds task links from one consistent read of the task book.
func (s *Service) archiveSessionLinks() archiveread.SessionLinks {
	return agentarchive.SessionLinks(s.agentArchiveHost())
}
