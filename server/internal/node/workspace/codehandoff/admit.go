package codehandoff

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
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
}

// gives are the methods that give a session work or open something in a folder.
func gives(method string) bool {
	return devicewire.IsSessionStart(method) || strings.HasPrefix(method, "session.send") || strings.HasPrefix(method, "session.a2a.") ||
		strings.HasPrefix(method, "session.fork") || strings.HasPrefix(method, "session.clear") || strings.HasPrefix(method, "session.side") ||
		slices.Contains([]string{"session.keys", nodeproto.SourceSend, "assistant.send", "assistant.warm", "terminal.input"}, method) ||
		strings.HasPrefix(method, "panes.") || strings.HasPrefix(method, "tabs.")
}

type admitted struct{}

// Admit checks a call before the node acts on it. It answers the params to go on with (a start in a copy is held to its
// grant) and, for a start it let through, a function to call with the session that came of it; none says that surely no
// session did.
func (k *Keeper) Admit(ctx context.Context, method string, params json.RawMessage) (context.Context, json.RawMessage, func(session string, none bool), error) {
	pass := func(string, bool) {}
	if ctx.Value(admitted{}) != nil || !gives(method) && !(strings.HasPrefix(method, "session.") && bytes.Contains(bytes.ToLower(params), []byte("permission_mode"))) {
		return ctx, params, pass, nil
	}
	if _, err := os.Lstat(k.base); err != nil { // no handoff ever came here
		return ctx, params, pass, nil
	}
	var c call
	if err := json.Unmarshal(params, &c); err != nil {
		return ctx, params, pass, nil // the method itself says what is wrong with it
	}
	r, inside, err := k.find(c)
	if err != nil || r == nil {
		return ctx, params, pass, err
	}
	if devicewire.IsSessionStart(method) {
		out, done, err := k.admitStart(ctx, r, c, inside, params)
		return context.WithValue(ctx, admitted{}, true), out, done, err
	}
	if inside && !strings.HasPrefix(method, "session.") {
		return ctx, params, pass, refuse(wire.CodeHandoffDenied, "only an Agent session can be opened in a handed-off copy")
	}
	if err := k.open(ctx, r); err != nil {
		return ctx, params, pass, err
	}
	if strings.HasPrefix(method, "session.fork") && !r.Grant.Delegate {
		return ctx, params, pass, onlyOne()
	}
	if k.twice(r, c.SessionID) {
		return ctx, params, pass, onlyOne()
	}
	return ctx, params, pass, modesFit(r, c.PermissionMode, c.PlanThen)
}

// open refuses a handoff that is not open any more, and closes one whose time is over.
func (k *Keeper) open(ctx context.Context, r *record) error {
	switch {
	case r.Phase != wire.CodeHandoffActive || r.Reason != "":
		return closedRefusal(r)
	case !k.now().Before(r.Grant.ExpiresAt):
		if _, err := k.Shut(ctx, wire.CodeHandoffSealRequest{ID: r.Grant.ID, Reason: wire.CodeHandoffExpired}); err != nil {
			k.deps.Logf("code handoff %s: %v", r.Grant.ID, err)
		}
		return refuse(wire.CodeHandoffExpired, "the handoff has expired; its files are closed")
	}
	return nil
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
	if r.Phase != wire.CodeHandoffActive || r.Reason != "" || !k.now().Before(r.Grant.ExpiresAt) {
		return closedRefusal(r)
	}
	if mode == "" {
		return refuse(wire.CodeHandoffDenied, "a session in a handed-off copy starts with a permission mode of its own")
	}
	return modesFit(r, mode)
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
	ids := slices.DeleteFunc([]string{c.SessionID, c.ResumeSessionID}, func(id string) bool { return id == "" })
	if len(ids) == 0 {
		return nil, false, nil
	}
	for _, r := range k.records(sideWork) {
		if slices.ContainsFunc(ids, func(id string) bool { return k.holds(r, id) }) {
			return r, false, nil
		}
	}
	return nil, false, nil
}

// holds reports whether a session works under r: it was recorded, or it was started in r's folder and has another id
// since (cleared, forked, or a thread that got its own).
func (k *Keeper) holds(r *record, session string) bool {
	if slices.Contains(r.Sessions, session) {
		return true
	}
	for _, folder := range []string{k.deps.SessionFolder(session), k.deps.Live()[session]} {
		if _, in := k.inWork(folder, r.Grant.ID); in {
			return true
		}
	}
	return false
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
			if r.Phase != wire.CodeHandoffActive || r.Reason != "" { // it was closed while the session came up
				r.ToStop = append(r.ToStop, session)
			}
		}
		err = k.save(r)
	}
	if err == nil && (r.Phase != wire.CodeHandoffActive || r.Reason != "") {
		err = k.stop(context.Background(), r, false)
	}
	if err != nil {
		k.deps.Logf("code handoff %s: %v", id, err)
	}
}
