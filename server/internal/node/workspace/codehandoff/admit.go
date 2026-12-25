package codehandoff

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
)

// A session that works in a copy is held to its grant by the node, whatever the caller or the prompt says: which modes
// it may run in, how many sessions there are, and that all of it ends with the handoff.

// SessionEnv is what the shell of a session in cwd gets on top: in a copy, Git reaches no remote.
func SessionEnv(cwd string) []string {
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	parts := strings.Split(filepath.ToSlash(cwd), "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == DirName && parts[i+1] == sideWork && wire.CodeHandoffID(parts[i+2]).Valid() {
			return []string{"GIT_ALLOW_PROTOCOL=none", "GIT_TERMINAL_PROMPT=0"}
		}
	}
	return nil
}

// Contains reports whether path is in this package's folders, which nothing but it reads out to another computer.
func (k *Keeper) Contains(path string) bool {
	_, ok := k.inside(path)
	return ok
}

// inside is path relative to this package's folder, when it is in it. Folders are compared by identity, not by name:
// a link, "~", another spelling of the case or another mount of the same folder leads to the same answer.
func (k *Keeper) inside(path string) (rel string, ok bool) {
	base, err := os.Stat(k.base)
	if err != nil || path == "" {
		return "", false
	}
	path, err = filepath.Abs(k.deps.Expand(path))
	if err != nil {
		return "", false
	}
	try := []string{path}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		try = append(try, real)
	}
	for _, p := range try {
		for dir := p; ; dir = filepath.Dir(dir) {
			if st, err := os.Stat(dir); err == nil && os.SameFile(st, base) {
				rel, err := filepath.Rel(dir, p)
				return filepath.ToSlash(rel), err == nil
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return "", false
}

// inWork is path relative to the folder of handoff id on this computer ("" for any), when it is in one.
func (k *Keeper) inWork(path string, id wire.CodeHandoffID) (rel string, ok bool) {
	in, ok := k.inside(path)
	parts := strings.SplitN(in, "/", 3)
	if !ok || len(parts) < 2 || !strings.EqualFold(parts[0], sideWork) || !strings.EqualFold(parts[1], string(id)) && id != "" {
		return "", false
	}
	return strings.Join(parts[1:], "/"), true
}

type call struct {
	SessionID       string `json:"session_id"`
	ResumeSessionID string `json:"resume_session_id"`
	Cwd             string `json:"cwd"`
	Host            string `json:"host"`
	Launcher        string `json:"launcher"`
	AgentType       string `json:"agent_type"`
	PermissionMode  string `json:"permission_mode"`
	PlanThen        string `json:"plan_then"`
	EnforceReadonly bool   `json:"enforce_readonly"`
	Pane            string `json:"pane"`

	Control json.RawMessage `json:"control"`
}

// harmless are the calls about a session that go on whatever became of its handoff: they read it, end it, or change
// only what Persona shows of it. Every other one is held (Held), so a method added later is until it is listed here.
var harmless = func() map[string]bool {
	out := map[string]bool{}
	for _, m := range strings.Fields(`
		session.items session.items_window session.item session.image session.visualization session.input_previews
		session.info session.get session.list session.search session.transcript session.snapshot session.execution session.skills
		session.branches session.branch_subtree session.swarm session.context_detail session.share_projection
		session.echoes session.echo_status session.screen session.screen.before session.watch session.unwatch
		session.seen session.focus session.follow session.unfollow session.start.options session.route_fence
		session.interrupt session.owner_interrupt session.stop session.stop_if_idle session.close session.close_task_terminal
		session.retire session.retire_guarded session.archive session.archive_guarded session.unarchive
		session.rename_tab_if_current
		start.status checkpoint.list checkpoint.discard
		terminal.unwatch terminal.pace terminal.resize terminal.keepalive terminal.output.grant terminal.output.lease
		panes.close`) {
		out[m] = true
	}
	return out
}()

// Held reports whether a call is checked against the grant of the copy its session works in or its folder is in.
func Held(method string) bool {
	if harmless[method] {
		return false
	}
	family, _, _ := strings.Cut(method, ".")
	return slices.Contains([]string{"session", "assistant", "codex", "claude", "terminal", "checkpoint", "start", "agent", "panes", "tabs"}, family)
}

// paneAddress starts the id of a terminal that is named by its pane and not by a session.
const paneAddress = "pane:"

type admitted struct{}

// Admit checks a call before the node acts on it. It answers the params to go on with (a start in a copy is held to its
// grant) and, for a start it let through, a function to call with the session that came of it; none says that surely no
// session did.
func (k *Keeper) Admit(ctx context.Context, method string, params json.RawMessage) (context.Context, json.RawMessage, func(session string, none bool), error) {
	pass := func(string, bool) {}
	r, c, inside, err := k.about(ctx, method, params)
	if err != nil || r == nil {
		return ctx, params, pass, err
	}
	if devicewire.IsSessionStart(method) {
		out, done, err := k.admitStart(ctx, r, c, inside, params)
		return context.WithValue(ctx, admitted{}, true), out, done, err
	}
	if inside && !strings.HasPrefix(method, "session.") {
		return ctx, params, pass, onlyAgents()
	}
	if err := k.open(ctx, r); err != nil {
		return ctx, params, pass, err
	}
	return ctx, params, pass, k.fits(r, method, c)
}

// AdmitEvent is Admit for what comes with no answer, as the keys typed in a watched terminal. It only looks, and
// leaves closing an expired copy to the calls and the sweep: events come one after another.
func (k *Keeper) AdmitEvent(ctx context.Context, event string, params json.RawMessage) error {
	r, c, _, err := k.about(ctx, event, params)
	if err != nil || r == nil {
		return err
	}
	return cmp.Or(k.shut(r), k.fits(r, event, c))
}

// CheckSession is the last look before something reaches a session that was let through earlier, or did not come as a
// call: a message that waited, the owner's answer to a card. It closes nothing, as its caller may hold the session.
func (k *Keeper) CheckSession(session, folder string) error {
	if _, err := os.Lstat(k.base); err != nil {
		return nil
	}
	r := k.holder(session)
	if r == nil {
		var err error
		if r, _, err = k.find(call{Cwd: folder}); err != nil || r == nil {
			return err
		}
	}
	return k.shut(r)
}

// Ended reports whether session's handoff ran out or was revoked, and not that its work was taken back.
func (k *Keeper) Ended(session string) bool {
	if _, err := os.Lstat(k.base); err != nil {
		return false
	}
	r := k.holder(session)
	return r != nil && (r.Reason != "" || slices.Contains(underWay, r.Phase) && !k.now().Before(r.Grant.ExpiresAt))
}

// about is the handoff a held call is about, nil when there is none.
func (k *Keeper) about(ctx context.Context, method string, params json.RawMessage) (r *record, c call, inside bool, err error) {
	if ctx.Value(admitted{}) != nil || !Held(method) {
		return nil, c, false, nil
	}
	if _, err := os.Lstat(k.base); err != nil { // no handoff ever came here
		return nil, c, false, nil
	}
	bad := json.Unmarshal(params, &c)
	if wrong := (*json.UnmarshalTypeError)(nil); bad != nil && !errors.As(bad, &wrong) {
		return nil, c, false, nil // no JSON: nothing can act on it
	}
	defer func() { // a field of another type is skipped, and the method may not read that field
		if bad != nil && r != nil && err == nil {
			r, err = nil, refuse(wire.CodeHandoffDenied, "the call does not read: %v", bad)
		}
	}()
	if method == "terminal.watch" && (len(c.Control) == 0 || string(c.Control) == "null") {
		return nil, c, false, nil // it only looks
	}
	if c.SessionID == "" && c.Pane != "" { // a menu of the terminal browser, or the tab a failed start left
		c.SessionID = paneAddress + c.Pane
	}
	// The session decides, whatever folder the caller names with it.
	r = k.holder(c.SessionID, c.ResumeSessionID)
	if r != nil && !devicewire.IsSessionStart(method) {
		return r, c, false, nil
	}
	in, inside, err := k.find(c)
	if err != nil || in == nil {
		return r, c, false, err
	}
	if r != nil && r.Grant.ID != in.Grant.ID {
		return nil, c, inside, refuse(wire.CodeHandoffDenied, "this session belongs to another handoff")
	}
	return in, c, inside, nil
}

// fits refuses what an open handoff does not give.
func (k *Keeper) fits(r *record, method string, c call) error {
	switch {
	case strings.HasPrefix(method, "checkpoint."):
		return refuse(wire.CodeHandoffDenied, "a handed-off copy has no checkpoints to go back to or to copy out")
	case strings.HasPrefix(method, "panes.") && method != "panes.agent": // that one ends in CheckStart
		return onlyAgents()
	case strings.HasPrefix(method, "session.fork") && !r.Grant.Delegate, k.twice(r, c.SessionID):
		return onlyOne()
	case strings.HasPrefix(method, "terminal."):
		if _, runs := k.deps.Live()[k.deps.CurrentID(c.SessionID)]; !runs {
			return refuse(wire.CodeHandoffDenied, "no Agent runs in this terminal, and a handed-off copy gives no shell")
		}
	}
	return modesFit(r, c.PermissionMode, c.PlanThen)
}

// shut is why r takes nothing more, nil while it is open.
func (k *Keeper) shut(r *record) error {
	if r.Phase != wire.CodeHandoffActive || r.Reason != "" {
		return closedRefusal(r)
	}
	if !k.now().Before(r.Grant.ExpiresAt) {
		return refuse(wire.CodeHandoffExpired, "the handoff has expired; its files are closed")
	}
	return nil
}

// open is shut for a call, which also closes a copy whose time is over.
func (k *Keeper) open(ctx context.Context, r *record) error {
	err := k.shut(r)
	if err != nil && r.Phase == wire.CodeHandoffActive && r.Reason == "" {
		if _, err := k.Shut(ctx, wire.CodeHandoffSealRequest{ID: r.Grant.ID, Reason: wire.CodeHandoffExpired}); err != nil {
			k.deps.Logf("code handoff %s: %v", r.Grant.ID, err)
		}
	}
	return err
}

// ModeWithin is mode, or the first one the grant allows when a session in a copy may not have it.
func (k *Keeper) ModeWithin(session, folder, mode string) string {
	if _, err := os.Lstat(k.base); err != nil {
		return mode
	}
	r := k.holder(session)
	if r == nil {
		r, _, _ = k.find(call{Cwd: folder})
	}
	if r != nil && modesFit(r, mode) != nil {
		return wire.CodeHandoffModes(r.Grant.Access)[0]
	}
	return mode
}

func modesFit(r *record, modes ...string) error {
	for _, mode := range modes {
		if mode != "" && !wire.CodeHandoffModeAllowed(r.Grant.Access, mode) {
			return modeRefusal(r, mode)
		}
	}
	return nil
}

// CheckStart is the last look before a terminal Agent starts in folder, whatever asked for it: a start that did not
// come through Admit (an Agent run in a pane) names no mode and ends here.
func (k *Keeper) CheckStart(folder, mode string) error {
	r, inside, err := k.find(call{Cwd: folder})
	if err != nil || !inside {
		return err
	}
	if err := k.shut(r); err != nil {
		return err
	}
	if mode == "" {
		return refuse(wire.CodeHandoffDenied, "a session in a handed-off copy starts with a permission mode of its own")
	}
	return modesFit(r, mode)
}

func onlyAgents() error {
	return refuse(wire.CodeHandoffDenied, "only an Agent session can be opened in a handed-off copy")
}

func onlyOne() error {
	return refuse(wire.CodeHandoffDenied, "this handoff allows one session and may not be passed on")
}

func modeRefusal(r *record, mode string) error {
	return refuse(wire.CodeHandoffDenied, "the permission mode %q goes beyond this handoff (%s); it allows %s", mode, r.Grant.Access,
		strings.Join(wire.CodeHandoffModes(r.Grant.Access), ", "))
}

// twice reports whether waking session would put a second one into a copy that allows one: it does not run, and
// another does, as after a clear, when the Agent goes on under a new id.
func (k *Keeper) twice(r *record, session string) bool {
	live := k.deps.Live()
	if _, runs := live[k.deps.CurrentID(session)]; runs || session == "" || r.Grant.Delegate {
		return false
	}
	for _, folder := range live {
		if _, in := k.inWork(folder, r.Grant.ID); in {
			return true
		}
	}
	return false
}

// find is the handoff a call is about: the one whose copy its folder is in (inside), else the one its session works in.
// Any other path in this package's folders is refused.
func (k *Keeper) find(c call) (r *record, inside bool, err error) {
	if rel, ok := k.inside(c.Cwd); ok {
		parts := strings.Split(strings.ToLower(rel), "/") // names here have no upper case of their own
		if len(parts) < 2 || parts[0] != sideWork || !wire.CodeHandoffID(parts[1]).Valid() {
			return nil, true, refuse(wire.CodeHandoffDenied, "nothing can be opened in Persona's handoff folder")
		}
		r, err := k.load(sideWork, wire.CodeHandoffID(parts[1]))
		if err != nil {
			return nil, true, err
		}
		if r.Phase != wire.CodeHandoffActive || len(parts) < 3 || parts[2] != r.Tree {
			return nil, true, closedRefusal(r)
		}
		return r, true, nil
	}
	return k.holder(c.SessionID, c.ResumeSessionID), false, nil
}

// holder is the handoff one of sessions works under, nil when none does.
func (k *Keeper) holder(sessions ...string) *record {
	sessions = slices.DeleteFunc(sessions, func(id string) bool { return id == "" })
	if len(sessions) == 0 {
		return nil
	}
	records := k.records(sideWork)
	if len(records) == 0 {
		return nil
	}
	traces := k.trace(sessions...)
	for _, r := range records {
		if slices.ContainsFunc(traces, func(s trace) bool { return k.owns(r, s) }) {
			return r
		}
	}
	return nil
}

// holds reports whether a session works under r: it was recorded, or it was started in r's folder and has another id
// since (cleared, forked, or a thread that got its own). An earlier id stands for the session it leads to now, as the
// node delivers there: it gets no more, and no less, than that session.
func (k *Keeper) holds(r *record, session string) bool {
	return k.owns(r, k.trace(session)[0])
}

// trace is what a session is told by: the ids it had and has, the folders it was started in, and those it runs in now.
type trace struct{ ids, started, live, runs []string }

func (k *Keeper) trace(sessions ...string) (out []trace) {
	live := k.deps.Live()
	for _, session := range sessions {
		var s trace
		for _, id := range slices.Compact([]string{session, k.deps.CurrentID(session)}) {
			s.ids, s.started = append(s.ids, id), append(s.started, k.deps.SessionFolder(id))
			if folder := live[id]; folder != "" {
				s.live, s.runs = append(s.live, folder), append(s.runs, k.deps.RunsIn(id))
			}
		}
		out = append(out, s)
	}
	return out
}

func (k *Keeper) owns(r *record, s trace) bool {
	in := func(folder string) bool { _, in := k.inWork(folder, r.Grant.ID); return in }
	// Some Agents are named by their pane, and a pane's id can come again: once the copy is deleted and its sessions
	// have ended, a session that runs elsewhere is another one.
	if r.Phase == wire.CodeHandoffPurgedNow && len(r.ToStop) == 0 && len(s.runs) > 0 {
		return slices.ContainsFunc(s.runs, in)
	}
	return slices.ContainsFunc(s.live, in) || slices.ContainsFunc(s.started, in) || slices.ContainsFunc(s.ids, func(id string) bool { return slices.Contains(r.Sessions, id) })
}

func (k *Keeper) admitStart(ctx context.Context, found *record, c call, inside bool, params json.RawMessage) (json.RawMessage, func(string, bool), error) {
	pass := func(string, bool) {}
	if err := k.open(ctx, found); err != nil {
		return params, pass, err
	}
	id := found.Grant.ID
	release, err := k.lock(sideWork, id)
	if err != nil {
		return params, pass, err
	}
	defer release()
	r, err := k.load(sideWork, id)
	if err != nil {
		return params, pass, err
	}
	if r.Phase != wire.CodeHandoffActive || r.Reason != "" {
		return params, pass, closedRefusal(r)
	}
	if err := modesFit(r, c.PermissionMode, c.PlanThen); err != nil {
		return params, pass, err
	}
	if !k.deps.Terminal(ctx, c.Host, c.Launcher, c.AgentType) {
		return params, pass, refuse(wire.CodeHandoffDenied, "a handed-off copy opens only with an Agent this computer can hold to the grant and stop: choose a terminal launcher")
	}
	again := c.ResumeSessionID != "" && k.holds(r, c.ResumeSessionID)
	if again && k.twice(r, c.ResumeSessionID) {
		return params, pass, onlyOne()
	}
	if again && !inside { // it goes on where it was, and nowhere else
		c.Cwd = filepath.Join(k.dir(sideWork, id), r.Tree)
	} else if real, err := filepath.EvalSymlinks(k.deps.Expand(c.Cwd)); err == nil {
		c.Cwd = real // by its own name, which the environment and the manager know it by
	}
	params, err = holdTo(r.Grant.Access, c, params)
	if err != nil || again {
		return params, pass, err
	}
	if !r.Grant.Delegate && (len(r.Sessions) > 0 || k.now().Sub(r.StartingAt) < startingFor || len(k.sessionsOf(r)) > 0) {
		return params, pass, onlyOne()
	}
	r.StartingAt = k.now().UTC()
	if err := k.save(r); err != nil {
		return params, pass, err
	}
	return params, func(session string, none bool) { k.started(id, session, none) }, nil
}

// holdTo writes what the grant decides into a start's params: a read-only copy's session cannot write, and an editing
// one that names no mode asks instead of taking the launcher's default, which may allow everything. The fields that
// were checked are written once, under the one spelling the node reads, so no second one of them counts.
func holdTo(a wire.CodeHandoffAccess, c call, params json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(params, &fields); err != nil {
		return params, err
	}
	set := map[string]any{"permission_mode": cmp.Or(c.PermissionMode, wire.CodeHandoffModes(a)[0]), "enforce_readonly": c.EnforceReadonly || a != wire.CodeHandoffEdit,
		"cwd": c.Cwd, "plan_then": c.PlanThen, "resume_session_id": c.ResumeSessionID, "session_id": c.SessionID, "host": c.Host, "launcher": c.Launcher, "agent_type": c.AgentType}
	for name := range fields {
		for known := range set {
			if strings.EqualFold(name, known) {
				delete(fields, name)
			}
		}
	}
	for name, v := range set {
		if v == "" || v == false {
			continue
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return params, err
		}
		fields[name] = raw
	}
	return json.Marshal(fields)
}

// started records the session a start made, or gives the place back when surely none runs. When that is not known the
// place stays taken for a while, and a session that did come up is found by its folder. A step that holds the handoff
// meanwhile is waited for: a session nobody recorded would escape the grant.
func (k *Keeper) started(id wire.CodeHandoffID, session string, none bool) {
	if session == "" && !none {
		return
	}
	release, err := k.lockWait(sideWork, id)
	if err != nil {
		k.deps.Logf("code handoff %s: a session was not recorded: %v", id, err)
		return
	}
	defer release()
	r, err := k.load(sideWork, id)
	if err == nil {
		r.StartingAt = time.Time{}
		if session != "" && !slices.Contains(r.Sessions, session) {
			r.Sessions = append(r.Sessions, session)
			if k.shut(r) != nil { // it ended while the session came up
				r.ToStop = append(r.ToStop, session)
			}
		}
		err = k.save(r)
	}
	if err == nil && k.shut(r) != nil {
		err = k.stop(context.Background(), r, false)
	}
	if err != nil {
		k.deps.Logf("code handoff %s: %v", id, err)
	}
}
