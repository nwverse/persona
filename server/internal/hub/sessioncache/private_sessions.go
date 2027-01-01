package sessioncache

import (
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// Resume answers whether an extension's token may resume conversation id on computer m (POST
// /api/v1/sessions with resume_session_id), and whether only the computer's own check lets it (checked: the start
// carries resume_outside_health); not ok has written the answer. A conversation the computer lists goes on unless an
// extension may not control it (CanControl: a space's, one in a folder set to Hide, a deleted
// one): 404, as for one that does not exist. One it does not list (quiet for a week, past its 80 newest, a short
// transcript: a stopped Agent takes no message, so a resume is the only way back to one the extension started) goes,
// unless the owner deleted it, to a node that announces nodeproto.ResumeOutsideHealth, which resumes it only when it
// has it outside the space; an older node would start a new conversation under an id it has nothing of, which the
// manager would take for the one the id names, a health chat's included (#10941, docs/extensions/extensions.md
// "Resuming a chat"): 404. While the hub cannot tell which it is (no list of that computer's sessions yet, which may
// have it, or no word of its node since the hub or the devices manager started) the answer is 503, retryable. The
// caller asks it after every check that holds for any id, so that only this answer depends on the id.
func (h privateSessions[M]) Resume(w http.ResponseWriter, m *M, id string) (checked, ok bool) {
	if _, listed := h.Session(m, id); listed {
		if !h.CanControl(m, id) {
			apierr.Write(w, http.StatusNotFound, ErrDeleteUnknown)
			return false, false
		}
		return false, true
	}
	if _, deleted := h.Deletions().For(h.ID(m)).Lookup(id); deleted {
		apierr.Write(w, http.StatusNotFound, ErrDeleteUnknown)
		return false, false
	}
	if h.ResumeCheck(m) {
		return true, true
	}
	if !h.HadList(m) || !h.Reported(m) {
		body := apierr.CodeBody(w, http.StatusServiceUnavailable, codeSessionsNotListed, i18n.Err("hub-http.sessions_not_listed"))
		body["retryable"], body["delivered"] = true, "none"
		w.Header().Set("Retry-After", "5")
		apierr.WriteBody(w, http.StatusServiceUnavailable, body)
		return false, false
	}
	apierr.Write(w, http.StatusNotFound, ErrDeleteUnknown)
	return false, false
}

// codeSessionsNotListed: the hub has had no list of the computer's sessions yet, or no word of its node
// (Resume); 503, retryable.
const codeSessionsNotListed = "sessions_not_listed"

// Readable wraps a route of one conversation ({mid}/{sid}): an extension's token is answered 404, as for a
// conversation there is not, when it is a space's conversation or one the hub does not list (unless it was given
// it as a history row lately, sessions_history.go). Anyone else, and an
// unknown machine (the route's own 404), go on to next.
func (h privateSessions[M]) Readable(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.HideSpaces(r) {
			if m := h.Machine(r.PathValue("mid")); m != nil {
				s, ok := h.Session(m, r.PathValue("sid"))
				if !ok && h.History(h.ID(m), r.PathValue("sid"), time.Now()) {
					next(w, r) // a history row it was given (sessions_history.go), never a space's one
					return
				}
				if !ok || sessionlist.SpaceSession(&s) {
					apierr.Write(w, http.StatusNotFound, ErrDeleteUnknown) // "No such session"
					return
				}
			}
		}
		next(w, r)
	}
}

// Controllable protects controls before they record receipts or forward
// a request. A history read grant does not authorize changes to that session.
func (h privateSessions[M]) Controllable(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.Restricted(r) {
			if m := h.Machine(r.PathValue("mid")); m != nil && !h.CanControl(m, r.PathValue("sid")) {
				apierr.Write(w, http.StatusNotFound, ErrDeleteUnknown)
				return
			}
		}
		next(w, r)
	}
}

func (h privateSessions[M]) CanControl(m *M, id string) bool {
	s, ok := h.Session(m, id)
	return Controllable(s, ok, func() DeletionView { return h.Deletions().For(h.ID(m)) })
}

type PrivateSessions[M any] = privateSessions[M]
type privateSessions[M any] struct {
	Restricted, HideSpaces         func(*http.Request) bool
	Machine                        func(string) *M
	ID                             func(*M) string
	Session                        func(*M, string) (proto.Session, bool)
	Deletions                      func() Deletions
	History                        func(string, string, time.Time) bool
	ResumeCheck, HadList, Reported func(*M) bool
}

func (h privateSessions[M]) Promote(next http.HandlerFunc) http.HandlerFunc {
	return h.Controllable(func(w http.ResponseWriter, r *http.Request) {
		if h.Restricted(r) {
			if m := h.Machine(r.PathValue("mid")); m != nil {
				if row, ok := h.Session(m, r.PathValue("sid")); !ok || row.Archived {
					apierr.Write(w, http.StatusNotFound, ErrDeleteUnknown)
					return
				}
			}
		}
		next(w, r)
	})
}
