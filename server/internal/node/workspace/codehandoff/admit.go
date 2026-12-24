package codehandoff

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	wire "github.com/nwverse/persona/server/internal/repositorywire"
)

// A session that works in a copy is held to its grant by the node, whatever the caller or the prompt says: which modes
// it may run in, how many sessions there are, and that all of it ends with the handoff.

// SessionEnv is what the shell of a session in cwd gets on top: in a copy, Git reaches no remote.
func SessionEnv(cwd string) []string {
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
// a link, another spelling of the case or another mount of the same folder leads to the same answer.
func (k *Keeper) inside(path string) (rel string, ok bool) {
	base, err := os.Stat(k.base)
	if err != nil || !filepath.IsAbs(path) {
		return "", false
	}
	try := []string{filepath.Clean(path)}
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

type call struct {
	SessionID       string `json:"session_id"`
	ResumeSessionID string `json:"resume_session_id"`
	Cwd             string `json:"cwd"`
	PermissionMode  string `json:"permission_mode"`
	PlanThen        string `json:"plan_then"`
}

const startMethod = "session.start"

// gives are the methods that give a session work or open something in a folder.
func gives(method string) bool {
	return strings.HasPrefix(method, "session.send") || strings.HasPrefix(method, "session.a2a.") || strings.HasPrefix(method, "session.fork") ||
		slices.Contains([]string{startMethod, "session.keys", "assistant.send", "assistant.warm"}, method) ||
		strings.HasPrefix(method, "panes.") || strings.HasPrefix(method, "tabs.")
}

type admitted struct{}

// Admit checks a call before the node acts on it. It answers the params to go on with (a start in a read-only copy is
// made read-only) and, for a start it let through, a function to call with the session that came of it ("" for none).
func (k *Keeper) Admit(ctx context.Context, method string, params json.RawMessage) (context.Context, json.RawMessage, func(session string), error) {
	pass := func(string) {}
	if ctx.Value(admitted{}) != nil || !gives(method) && !(strings.HasPrefix(method, "session.") && bytes.Contains(params, []byte("permission_mode"))) {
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
	if method == startMethod {
		out, done, err := k.admitStart(ctx, r, c, inside, params)
		return context.WithValue(ctx, admitted{}, true), out, done, err
	}
	if inside && !strings.HasPrefix(method, "session.") {
		return ctx, params, pass, refuse(wire.CodeHandoffDenied, "only an Agent session can be opened in a handed-off copy")
	}
	if r.Reason != "" {
		return ctx, params, pass, closedRefusal(r)
	}
	if r.Phase == wire.CodeHandoffActive && !k.now().Before(r.Grant.ExpiresAt) {
		_, err := k.Shut(ctx, wire.CodeHandoffSealRequest{ID: r.Grant.ID, Reason: wire.CodeHandoffExpired})
		if err != nil {
			k.deps.Logf("code handoff %s: %v", r.Grant.ID, err)
		}
		return ctx, params, pass, refuse(wire.CodeHandoffExpired, "the handoff has expired; its files are closed")
	}
	if strings.HasPrefix(method, "session.fork") && !r.Grant.Delegate {
		return ctx, params, pass, onlyOne()
	}
	for _, mode := range []string{c.PermissionMode, c.PlanThen} {
		if mode != "" && !wire.CodeHandoffModeAllowed(r.Grant.Access, mode) {
			return ctx, params, pass, modeRefusal(r, mode)
		}
	}
	return ctx, params, pass, nil
}

func onlyOne() error {
	return refuse(wire.CodeHandoffDenied, "this handoff allows one session and may not be passed on")
}

func modeRefusal(r *record, mode string) error {
	return refuse(wire.CodeHandoffDenied, "the permission mode %q goes beyond this handoff (%s); it allows %s", mode, r.Grant.Access,
		strings.Join(wire.CodeHandoffModes(r.Grant.Access), ", "))
}

// find is the handoff a call is about: the one whose copy its folder is in (inside), else the one its session was
// started in. Any other path in this package's folders is refused.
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
	if c.SessionID == "" && c.ResumeSessionID == "" {
		return nil, false, nil
	}
	for _, r := range k.records(sideWork) {
		if holds(r, c) {
			return r, false, nil
		}
	}
	return nil, false, nil
}

func holds(r *record, c call) bool {
	return slices.ContainsFunc(r.Sessions, func(id string) bool { return id != "" && (id == c.SessionID || id == c.ResumeSessionID) })
}

func (k *Keeper) admitStart(ctx context.Context, found *record, c call, inside bool, params json.RawMessage) (json.RawMessage, func(string), error) {
	pass := func(string) {}
	if !k.now().Before(found.Grant.ExpiresAt) && found.Phase == wire.CodeHandoffActive {
		if _, err := k.Shut(ctx, wire.CodeHandoffSealRequest{ID: found.Grant.ID, Reason: wire.CodeHandoffExpired}); err != nil {
			k.deps.Logf("code handoff %s: %v", found.Grant.ID, err)
		}
		return params, pass, refuse(wire.CodeHandoffExpired, "the handoff has expired; its files are closed")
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
	if r.Reason != "" || inside && r.Phase != wire.CodeHandoffActive {
		return params, pass, closedRefusal(r)
	}
	for _, mode := range []string{c.PermissionMode, c.PlanThen} {
		if mode != "" && !wire.CodeHandoffModeAllowed(r.Grant.Access, mode) {
			return params, pass, modeRefusal(r, mode)
		}
	}
	params, err = holdTo(r.Grant.Access, c, params)
	if err != nil || c.ResumeSessionID != "" && holds(r, c) { // the same session again
		return params, pass, err
	}
	if !r.Grant.Delegate && (len(r.Sessions) > 0 || k.now().Sub(r.StartingAt) < startingFor) {
		return params, pass, onlyOne()
	}
	r.StartingAt = k.now().UTC()
	if err := k.save(r); err != nil {
		return params, pass, err
	}
	return params, func(session string) { k.started(id, session) }, nil
}

// holdTo sets what the grant decides in a start's params: a read-only copy's session cannot write, and an editing one
// that names no mode asks instead of taking the launcher's default, which may allow everything.
func holdTo(a wire.CodeHandoffAccess, c call, params json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(params, &fields); err != nil {
		return params, err
	}
	// Any other spelling the decoder would take for these two goes, so what is set here is what counts.
	for name := range fields {
		if strings.EqualFold(name, "enforce_readonly") || strings.EqualFold(name, "permission_mode") {
			delete(fields, name)
		}
	}
	mode := c.PermissionMode
	if mode == "" {
		mode = wire.CodeHandoffModes(a)[0]
	}
	fields["permission_mode"], _ = json.Marshal(mode)
	if a != wire.CodeHandoffEdit {
		fields["enforce_readonly"] = json.RawMessage("true")
	}
	return json.Marshal(fields)
}

// started records the session a start made, or gives the place back when it made none. A step that holds the handoff
// meanwhile is waited for: a session nobody recorded would escape the grant.
func (k *Keeper) started(id wire.CodeHandoffID, session string) {
	release, err := k.lockWait(sideWork, id)
	if err != nil {
		k.deps.Logf("code handoff %s: a session was not recorded: %v", id, err)
		return
	}
	defer release()
	r, err := k.load(sideWork, id)
	if err == nil {
		r.StartingAt = r.StartingAt.Add(-startingFor)
		if session != "" && !slices.Contains(r.Sessions, session) {
			r.Sessions = append(r.Sessions, session)
		}
		err = k.save(r)
	}
	if err == nil && session != "" && r.Reason != "" { // it was closed while the session came up
		err = k.deps.StopSession(context.Background(), session)
	}
	if err != nil {
		k.deps.Logf("code handoff %s: %v", id, err)
	}
}
