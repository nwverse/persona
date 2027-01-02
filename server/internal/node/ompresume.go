package node

// Resuming a stopped omp. The session-file safety rule and the typed resume payload live in
// server/internal/node/agentexec/light (resume.go); this file keeps the Node lookup across disk, herdr-reported and live
// files and the engine resume orchestration.

import (
	"context"
	"encoding/json"
	"os"

	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"

	"github.com/nwverse/persona/server/internal/i18n"
	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// orcaResumeRefusal refuses a resume Orca does not carry out from the phone: an omp session's. Nothing was started or
// sent; the hub words it in the request's language (apierr, rpc-errors.orca_resume).
func orcaResumeRefusal(ctx context.Context) error {
	return sessionexec.Refusal("orca_resume", i18n.T(i18n.From(ctx), "rpc-errors.orca_resume"), nil)
}

// ompKnownFile is the session file of id the node knows about: from the disk scan, else what herdr reported.
func (n *Node) ompKnownFile(id string) string {
	if p := n.ompSessionPath(id); p != "" && light.ResumePath(n.home, p) {
		return p
	}
	if s, ok := n.ompDiskSession(id); ok && light.ResumePath(n.home, s.Path) { // a live one's file, for herdr's restore
		return s.Path
	}
	if s, ok := n.ompSession(id); ok && light.ResumePath(n.home, s.Path) {
		return s.Path
	}
	return ""
}

// ompSessionPath is the session file herdr's omp integration reported for id.
func (n *Node) ompSessionPath(id string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ompFiles[id]
}

// ompResumeSession is what resuming id needs: the session file and the directory to open the tab in.
func (n *Node) ompResumeSession(id string) (light.DiskSession, bool) {
	if s, ok := n.ompSession(id); ok {
		if !light.ResumePath(n.home, s.Path) {
			return light.DiskSession{}, false
		}
		if st, err := os.Stat(s.Path); err != nil || st.IsDir() {
			return light.DiskSession{}, false
		}
		return s, true
	}
	p := n.ompSessionPath(id)
	if p == "" || !light.ResumePath(n.home, p) {
		return light.DiskSession{}, false
	}
	s := light.ReadSession(p)
	if s.ID != id || s.Cwd == "" {
		return light.DiskSession{}, false
	}
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		return light.DiskSession{}, false
	}
	return s, true
}

// ompResumeParams is the session.send a session.start resuming id makes of its prompt: nil when it brought nothing to
// send (the session is started to be watched).
func ompResumeParams(ctx context.Context, id, prompt string) json.RawMessage {
	images, clientID := startflow.ResumeInput(ctx)
	return light.BuildResumeParams(id, prompt, light.ResumeSend{Images: images, ClientMsgID: clientID})
}

// resumeOmp resumes a stopped omp in herdr and sends the phone's message there. Without a usable session file nothing
// is started and nothing is sent, nor with Orca the default engine, where resumeInTerminal would start it: an omp is
// not resumed in Orca (#13597).
func (n *Node) resumeOmp(ctx context.Context, id string, params json.RawMessage) (any, error) {
	s, ok := n.ompResumeSession(id)
	if !ok {
		return nil, sessionexec.Refusal("omp_resume_unknown", light.ResumeUnknownNote, nil)
	}
	if n.defaultKind() == proto.EngineOrca {
		return nil, orcaResumeRefusal(ctx)
	}
	return n.resumeInTerminal(ctx, s.Cwd, []string{ompAgent, "--resume", s.Path}, id, params,
		func(owner *runtimeowner.Conn) bool { return owner != nil })
}
