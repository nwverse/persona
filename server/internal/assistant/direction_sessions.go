package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// Owner-filed sessions of a direction (#11391): the book is convpins.Filings. Filing changes no task, conversation,
// Agent, model call or prompt; the Hub only relays the route and advertises the manager's capability.

const directionSessionsPerDirection = 50

// filings is the owner's book as this request reads and writes it: by the conversations that lead the directions now.
func (s *Service) filings(ctx context.Context) convpins.Filings {
	return s.directionFilings.Open(s.store(), s.canonical, s.supervisors(ctx), s.logf)
}

var (
	errDirectionRole            = i18n.Err("assistant-direction_sessions.full_access_required")
	errDirectionMachineNotFound = i18n.Err("assistant-direction_sessions.machine_not_found")
	errDirectionSessionNotFound = i18n.Err("assistant-direction_sessions.session_not_found")
	errDirectionNotFound        = i18n.Err("assistant-direction_sessions.direction_not_found")
	errDirectionEnded           = i18n.Err("assistant-direction_sessions.direction_ended")
	errDirectionFull            = i18n.Err("assistant-direction_sessions.direction_full", i18n.Args{"max": directionSessionsPerDirection})
	errDirectionSupervised      = i18n.Err("assistant-direction_sessions.supervised_task")
	errDirectionMain            = i18n.Err("assistant-direction_sessions.main_conversation")
	errDirectionBackground      = i18n.Err("assistant-direction_sessions.background_supervisor")
	errDirectionLeader          = i18n.Err("assistant-direction_sessions.leader_conversation")
	errDirectionSpace           = i18n.Err("assistant-direction_sessions.space_mismatch")
	errDirectionUnavailable     = i18n.Err("assistant-direction_sessions.unavailable")
	errDirectionEndedTaskCursor = i18n.Err("assistant-direction_sessions.ended_task_not_found")
)

func directionFilingRefusal(w http.ResponseWriter, r *http.Request, status int, code string, err error) {
	convpins.DirectionFilingRefusal(w, r, status, code, err)
}

func (s *Service) directionSessionRoutes() {
	s.handle("PUT /api/v1/assistant/sessions/{mid}/{sid}/direction", s.serveDirectionFiling)
	s.handle("GET /api/v1/assistant/directions/{id}", s.serveDirectionRead)
}

type directionAsk struct {
	key     [2]string
	target  *string // the conversation that leads the direction asked for now
	row     proto.Session
	listed  bool
	listErr error
	taskID  string
	parents map[string]string
	rules   directionRules
	dir     directionState
	spaceOK bool
}

const directionSessionInfoTimeout = 5 * time.Second

func matchListedSession(list []proto.Session, sid string) (proto.Session, bool, bool) {
	return convpins.MatchListedSession(list, sid)
}

func directionSessionIDsOf(sid string, listed bool, row proto.Session) []string {
	return convpins.DirectionSessionIDsOf(sid, listed, row)
}

func (s *Service) directionSessionInfo(ctx context.Context, machine, sid string) (proto.Session, string, bool) {
	probeCtx, cancel := context.WithTimeout(ctx, directionSessionInfoTimeout)
	defer cancel()
	var raw json.RawMessage
	if err := s.call(probeCtx, machine, "session.info", map[string]any{"session_id": sid}, &raw); err != nil {
		return proto.Session{}, "", false
	}
	return convpins.ParseDirectionSessionInfo(machine, sid, raw)
}

func (b *todoBook) openSupervisedTaskID(taskID string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.OpenSupervisedTask(b.todos[taskID])
}

// directionState is what a write's target is: a current direction, an ended one, or none.
type directionState int

const (
	directionCurrent directionState = iota
	directionEndedState
	directionUnknown
)

// directionRefusal is a write refused, with its status, code and reason; call is the session's computer's own error
// when its list could not be read.
type directionRefusal struct {
	status int
	code   string
	err    error
	call   error
}

// fileDirectionSessionInput is one filing request shared by PUT /api/v1/assistant/sessions/{mid}/{sid}/direction and
// the local direction.file node RPC (#22440). Target is a direction id, "" for explicitly on its own, or nil to remove
// the session's entry. Extension enforces protected-space isolation for scoped HTTP tokens.
type fileDirectionSessionInput struct {
	Machine   string
	Session   string
	Target    *string
	Extension bool
}

// serveDirectionFiling is the owner's or leaders.write extension's write. It delegates to fileDirectionSessionInput so
// the HTTP route and the local direction.file node RPC share one validation, lock and publish path.
func (s *Service) serveDirectionFiling(w http.ResponseWriter, r *http.Request) {
	convpins.ServeDirectionFiling(w, r, todoWriter, errDirectionRole, decodeBody,
		func(ctx context.Context, mid, sid string, target *string, ext bool) (convpins.FilingReply, bool, int, string, error, error, error) {
			out, ref, err := s.fileDirectionSessionInput(ctx, fileDirectionSessionInput{Machine: mid, Session: sid, Target: target, Extension: ext})
			if ref != nil {
				return out, true, ref.status, ref.code, ref.err, ref.call, err
			}
			return out, false, 0, "", nil, nil, err
		}, s.answerDirectionFiling)
}

// fileDirectionSessionInput asks the session's computer and the directions first, then decides and saves under the
// book's lock (convpins.WriteFiling) and publishes when changed. Taking an entry out (null) asks nothing of the
// session for full credentials, so an entry whose session its computer no longer lists, or whose computer left, can
// always go. Scoped extension callers cannot read or modify sessions or directions in spaces hidden from extensions
// (returning 404). Filing never invokes a model or wakes any conversation.
func (s *Service) fileDirectionSessionInput(ctx context.Context, in fileDirectionSessionInput) (convpins.FilingReply, *directionRefusal, error) {
	machine, sid := s.canonical(strings.TrimSpace(in.Machine)), strings.TrimSpace(in.Session)
	if machine == "" || !validSessionID(sid) {
		return convpins.FilingReply{}, &directionRefusal{
			status: http.StatusNotFound, code: "session_not_found", err: errDirectionSessionNotFound,
		}, nil
	}
	ask := directionAsk{key: [2]string{machine, sid}, target: in.Target, parents: map[string]string{}, spaceOK: true}
	unavailable := &directionRefusal{status: http.StatusServiceUnavailable, code: "direction_unavailable", err: errDirectionUnavailable}
	ids, err := s.supervisors(ctx).Identities(ctx, nil) // before anything is written: the answer names leads too
	if err != nil {
		return convpins.FilingReply{}, unavailable, nil
	}
	if in.Target != nil {
		list, listErr := s.sessions(ctx, machine)
		ask.listErr = listErr
		for _, c := range list {
			if c.ParentSessionID != "" {
				ask.parents[c.SessionID] = c.ParentSessionID
				for _, alias := range c.Aliases() {
					if alias != "" && ask.parents[alias] == "" {
						ask.parents[alias] = c.ParentSessionID
					}
				}
			}
		}
		row, found, deletedInList := matchListedSession(list, sid)
		if found {
			ask.row, ask.listed = row, true
		} else if listErr == nil && !deletedInList {
			deleted, err := s.directionDeleted(ctx)
			if err == nil && !deleted[[2]string{machine, sid}] {
				if infoRow, taskID, ok := s.directionSessionInfo(ctx, machine, sid); ok && !deleted[[2]string{machine, infoRow.SessionID}] {
					ask.row, ask.listed, ask.taskID = infoRow, true, taskID
				}
			}
		}
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return convpins.FilingReply{}, unavailable, nil
		}
		cfg := s.settings(ctx)
		if ask.rules, err = s.directionRulesNow(ctx, cfg); err != nil {
			return convpins.FilingReply{}, unavailable, nil
		}
		if *in.Target != "" {
			lead, _ := ids.Current(*in.Target) // record, leader and space are kept by the conversation that leads
			ask.target = &lead
			rec, known, ok := s.directions().Snapshot(ctx, lead)
			if !ok {
				return convpins.FilingReply{}, unavailable, nil
			}
			if in.Extension && s.directionHiddenFromExtension(ctx, lead, rec, known) {
				return convpins.FilingReply{}, &directionRefusal{
					status: http.StatusNotFound, code: "direction_not_found", err: errDirectionNotFound,
				}, nil
			}
			if lead == cfg.Main || !slices.Contains(cfg.Leaders, lead) {
				ask.dir = cond(known, directionEndedState, directionUnknown)
			}
			if space, known := s.conversationSpace(ctx, lead); ask.listed && known && spaceOf(ask.row) != space {
				ask.spaceOK = false
			}
		}
	}
	if in.Extension {
		if refusal := s.directionFilingExtensionGuard(ctx, ids, machine, sid, ask.listed, ask.row); refusal != nil {
			return convpins.FilingReply{}, refusal, nil
		}
	}
	look := newDirectionLook(s, nil)
	out, refusal, err := convpins.WriteFiling(ctx, s.filings(ctx), ids, ask.key, in.Target, look,
		func(d *convpins.Draft) (*directionRefusal, error) { return s.decideDirectionFiling(ctx, ask, d, look) })
	if err == nil && refusal == nil && out.Changed() {
		// The snapshot's keep follows the book at once (#11515), and publishing builds the tree again. Never under the
		// book's lock: WriteFiling has let it go, and the snapshot reads the book.
		s.publish(ctx)
	}
	return out, refusal, err
}

// directionFilingExtensionGuard enforces protected-space isolation for extension writes: an extension cannot file,
// move, mark on its own, or remove a session that runs in a hidden space or is currently filed under a hidden
// direction. Both cases return 404 session_not_found so hidden spaces are never revealed.
func (s *Service) directionFilingExtensionGuard(ctx context.Context, ids supervisionstore.Identities, machine, sid string, listed bool, row proto.Session) *directionRefusal {
	var live *proto.Session
	if listed {
		live = &row
	} else if c, ok := s.session(ctx, machine, sid); ok && !c.IsDeleted() {
		live = &c
	} else if list, err := s.sessions(ctx, machine); err == nil {
		if matched, ok, deleted := matchListedSession(list, sid); ok {
			live = &matched
		} else if !deleted {
			if infoRow, _, ok := s.directionSessionInfo(ctx, machine, sid); ok {
				live = &infoRow
			}
		}
	}
	for _, id := range directionSessionIDsOf(sid, live != nil, func() proto.Session {
		if live != nil {
			return *live
		}
		return proto.Session{}
	}()) {
		if s.directionSessionHidden(ctx, id, live, func(sp string) bool { return s.trackPolicy(ctx, sp).HidesFromExtensions() }) {
			return &directionRefusal{status: http.StatusNotFound, code: "session_not_found", err: errDirectionSessionNotFound}
		}
	}
	filed, err := s.filings(ctx).Under(ctx, ids)
	if err != nil {
		return &directionRefusal{status: http.StatusServiceUnavailable, code: "direction_unavailable", err: errDirectionUnavailable}
	}
	if entry := filed[[2]string{machine, sid}]; entry.Unled() { // no conversation left to tell the direction's space by
		return &directionRefusal{status: http.StatusNotFound, code: "session_not_found", err: errDirectionSessionNotFound}
	} else if lead := entry.Lead(); lead != "" {
		rec, known, loaded := s.directions().Snapshot(ctx, lead)
		if !loaded {
			return &directionRefusal{status: http.StatusServiceUnavailable, code: "direction_unavailable", err: errDirectionUnavailable}
		}
		if s.directionHiddenFromExtension(ctx, lead, rec, known) {
			return &directionRefusal{status: http.StatusNotFound, code: "session_not_found", err: errDirectionSessionNotFound}
		}
	}
	return nil
}

// directionHiddenFromExtension reports whether direction id is in a space hidden from extensions (or, for a
// conversation-backed direction, whether its space cannot be determined). Outside directions without a hidden coding
// Agent live in the default space and remain visible.
func (s *Service) directionHiddenFromExtension(ctx context.Context, id string, record directionowner.Direction, known bool) bool {
	return s.directionHidden(ctx, id, record, known, func(sp string) bool { return s.trackPolicy(ctx, sp).HidesFromExtensions() })
}

func (s *Service) directionHidden(ctx context.Context, id string, record directionowner.Direction, known bool, blocked func(string) bool) bool {
	if known && record.Outside != nil {
		if record.Outside.MachineID != "" && record.Outside.SessionID != "" {
			if sp := s.notedSpaces(ctx, []string{record.Outside.SessionID})[record.Outside.SessionID]; sp != "" && blocked(sp) {
				return true
			}
			if c, ok := s.session(ctx, record.Outside.MachineID, record.Outside.SessionID); ok {
				return blocked(runSpace(c))
			}
		}
		return false
	}
	if sp := s.notedSpaces(ctx, []string{id})[id]; sp != "" && blocked(sp) {
		return true
	}
	if m := cmp.Or(s.conversationMachine(ctx, id, ""), record.MachineID, s.settings(ctx).MachineID); m != "" {
		if c, ok := s.session(ctx, m, id); ok {
			if blocked(runSpace(c)) {
				return true
			}
			if s.logicalHistory().IsLogicalOfflineRow(c) {
				sp, spKnown := s.logicalHistory().LogicalRowSpace(ctx, c)
				return !spKnown || blocked(sp)
			}
			return false
		}
	}
	space, spKnown := s.conversationSpace(ctx, id)
	return !spKnown || blocked(space)
}

// Check both the recorded space and the live directory, including logical offline rows.
func (s *Service) directionSessionHidden(ctx context.Context, sid string, live *proto.Session, blocked func(string) bool) bool {
	if sp := s.notedSpaces(ctx, []string{sid})[sid]; sp != "" && blocked(sp) {
		return true
	}
	if live != nil {
		if blocked(runSpace(*live)) {
			return true
		}
		if s.logicalHistory().IsLogicalOfflineRow(*live) {
			sp, spKnown := s.logicalHistory().LogicalRowSpace(ctx, *live)
			if !spKnown || blocked(sp) {
				return true
			}
		}
		return live.Assistant && s.extensionHidesConversation(ctx, *live)
	}
	space, known := s.conversationSpace(ctx, sid)
	return known && blocked(space)
}

func directionFileNodeReply(out convpins.FilingReply, refusal *directionRefusal, err error) map[string]any {
	var r directionRefusal
	if refusal != nil {
		r = *refusal
	}
	return convpins.DirectionFileNodeReply(out, refusal != nil, r.status, r.code, r.err, r.call, err,
		func(e error) bool { return errors.Is(e, errDirectionInvalid) })
}

// decideDirectionFiling refuses ask or puts it in d. The Undo of the session's last write puts back exactly the entry
// that write replaced or took out: it needs neither the session's row nor a current direction with room, as the write it
// undoes did not. The limit counts with look, whose computers were asked before the book's lock was taken (frozen: one
// it lacks is noted in missing).
func (s *Service) decideDirectionFiling(ctx context.Context, ask directionAsk, d *convpins.Draft, look *directionLook) (*directionRefusal, error) {
	key, sid, target := ask.key, ask.key[1], *ask.target
	refuse := func(status int, code string, err error) (*directionRefusal, error) {
		return &directionRefusal{status: status, code: code, err: err}, nil
	}
	filed, undo, row := d.Placed(), d.Undo(), ask.row
	needsRow := !undo && (!filed || target != "")
	switch {
	case ask.listed && identity.IsAssistantDir(row.Cwd) && !identity.IsAssistantDirOf(row.Cwd, s.id):
		return refuse(http.StatusNotFound, "session_not_found", errDirectionSessionNotFound)
	case ask.listed:
	case needsRow && errors.Is(ask.listErr, ErrNoDevice):
		return refuse(http.StatusNotFound, "machine_not_found", errDirectionMachineNotFound)
	case needsRow && ask.listErr != nil:
		return &directionRefusal{call: ask.listErr}, nil
	case needsRow:
		return refuse(http.StatusNotFound, "session_not_found", errDirectionSessionNotFound)
	default: // in the book or its Undo, not listed now: kept as it was filed
		row.Title, row.ParentSessionID = d.Kept()
	}
	cfg := ask.rules.cfg
	mainMachine := s.canonical(cfg.mainRouteMachine())
	bgMachine := s.canonical(cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID))
	candidateIDs := directionSessionIDsOf(sid, ask.listed, row)
	parentOf := func(id string) string {
		if slices.Contains(candidateIDs, id) && row.ParentSessionID != "" {
			return row.ParentSessionID
		}
		return ask.parents[id]
	}
	for _, cid := range candidateIDs {
		ck := [2]string{key[0], cid}
		switch {
		case cid == cfg.Main && key[0] == mainMachine:
			return refuse(http.StatusConflict, "direction_main_conversation", errDirectionMain)
		case cid == cfg.BackgroundSupervisor && cid != cfg.Main && key[0] == bgMachine:
			return refuse(http.StatusConflict, "direction_background_supervisor", errDirectionBackground)
		case ask.rules.special[ck]:
			return refuse(http.StatusConflict, "direction_leader_conversation", errDirectionLeader)
		case ask.rules.followers.follows(ck, parentOf):
			return refuse(http.StatusConflict, "direction_supervised_task", errDirectionSupervised)
		}
	}
	if s.todos.openSupervisedTaskID(ask.taskID) {
		return refuse(http.StatusConflict, "direction_supervised_task", errDirectionSupervised)
	}
	if target != "" {
		switch {
		case ask.dir == directionUnknown:
			return refuse(http.StatusNotFound, "direction_not_found", errDirectionNotFound)
		case ask.dir == directionEndedState && !undo:
			return refuse(http.StatusConflict, "direction_ended", errDirectionEnded)
		case !undo && !ask.spaceOK:
			return refuse(http.StatusConflict, "direction_space_mismatch", errDirectionSpace)
		}
	}
	if d.Moves() && target != "" && !undo {
		n, err := s.directionHeld(ctx, ask.rules, d.All(), target, key, look)
		if err != nil {
			return nil, err
		}
		if n >= directionSessionsPerDirection {
			return refuse(http.StatusConflict, "direction_full", errDirectionFull)
		}
	}
	d.Put(titleByUser, row.Title, row.ParentSessionID)
	return nil, nil
}

func (s *Service) answerDirectionFiling(w http.ResponseWriter, r *http.Request, out convpins.FilingReply, err error) {
	if err != nil {
		directionFilingRefusal(w, r, http.StatusServiceUnavailable, "direction_unavailable", errDirectionUnavailable)
		return
	}
	apierr.WriteJSON(w, out)
}

// directionSpecialSessions includes current and ended leader conversations, plus main and the background supervisor, by
// canonical computer, and the ids that are or were directions. Special conversations are never listed as filed
// sessions, and only a known direction's recorded opener counts as an implicit placement.
func (s *Service) directionSpecialSessions(ctx context.Context, cfg Settings) (map[[2]string]bool, map[string]bool, error) {
	var keys [][2]string
	knownDirections := map[string]bool{}
	if cfg.Main != "" {
		keys = append(keys, [2]string{cfg.mainRouteMachine(), cfg.Main})
	}
	if cfg.BackgroundSupervisor != "" {
		keys = append(keys, [2]string{cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID), cfg.BackgroundSupervisor})
	}
	for _, id := range cfg.Leaders {
		if id != "" && id != cfg.Main {
			keys = append(keys, [2]string{s.directionMachine(ctx, cfg, id), id})
			knownDirections[id] = true
		}
	}
	records, loaded := s.directions().All(ctx)
	if !loaded {
		return nil, nil, errors.New("directions could not be read")
	}
	for id, d := range records {
		keys = append(keys, [2]string{cmp.Or(d.MachineID, cfg.MachineID), id})
		knownDirections[id] = true
	}
	out := make(map[[2]string]bool, len(keys))
	for _, k := range keys { // a direction recorded on a computer id another one absorbed since is that one's
		out[[2]string{s.canonical(k[0]), k[1]}] = true
	}
	return out, knownDirections, nil
}

// taskFollowers are the sessions placement rule 1 gives to their task: the active Agents of the open supervised tasks,
// by canonical computer and session. The write, the single-direction read and the tree ask follows, so the three
// never disagree on which Agents follow a task.
type taskFollowers map[[2]string]bool

func (b *todoBook) taskFollowers(canonical func(string) string) taskFollowers {
	b.mu.RLock()
	gen := b.gen.Load()
	var indexedIDs []string
	if gen != 0 {
		indexedIDs = b.indexCache.SnapshotLocked(gen, func() fleetinventory.TodoIndexSnapshot {
			return todobook.TodoIndexSnapshot(b.todos)
		}).OpenOrFailedIDs()
	}
	links := todobook.FollowerLinks(b.todos, indexedIDs, gen != 0)
	b.mu.RUnlock() // resolving an alias can read the store
	out := make(taskFollowers, len(links))
	for _, link := range links {
		out[[2]string{canonical(link[0]), link[1]}] = true
	}
	return out
}

const directionParentDepth = 8

func (f taskFollowers) follows(k [2]string, parentOf func(sid string) string) bool {
	return convpins.DirectionFollowsTask(f, k, directionParentDepth, parentOf)
}

func (s *Service) directionOrigins(ctx context.Context) (map[string]origins.Origin, error) {
	all, read := s.origins().All(ctx)
	if !read {
		return nil, errors.New("conversation origins could not be read")
	}
	return all, nil
}

// dropDirectionSession removes only an assistant conversation's filing (its entries under every id of its computer).
// Hub-side reversible Agent deletion has no manager notice, so those filings deliberately remain.
func (s *Service) dropDirectionSession(ctx context.Context, machine, sid string) error {
	dropped, err := s.filings(ctx).Drop(ctx, machine, sid)
	if dropped && err == nil {
		s.directionTreeSoon()
	}
	return err
}
