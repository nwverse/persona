package keptwatch

import "net/http"

// QuietTarget is the read-only facts behind quiet-message destination guards. Found and Machine describe session
// resolution; the remaining fields are deliberately explicit so the caller cannot accidentally skip a check.
type QuietTarget struct {
	Found               bool
	Machine             string
	Assistant           bool
	Pane                bool
	Deleted             bool
	Archived            bool
	Guest               bool
	Aside               bool
	Room                bool
	Background          bool
	PlaceholderInactive bool
	SpaceKnown          bool
	Space               string
	Hidden              bool
}

// CheckQuietTarget applies the quiet-message destination rules in their historical precedence. Scoped callers must
// not read a Space unless its Space membership is known and empty; extension-hidden conversations stay not-found.
func CheckQuietTarget(t QuietTarget, scoped bool) *QuietMessageError {
	notFound := func() *QuietMessageError {
		return NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "conversation not found", 0)
	}
	if !t.Found || t.Machine == "" || !t.Assistant || t.Pane || t.Deleted || t.Archived {
		return notFound()
	}
	if t.Guest {
		return notFound()
	}
	if scoped && (!t.SpaceKnown || t.Space != "") {
		return notFound()
	}
	if t.Hidden {
		return notFound()
	}
	if t.Aside {
		return NewQuietMessageError(http.StatusConflict, "side_chat_readonly", "read-only side chats only take messages from the owner", 0)
	}
	if t.Room || t.Background {
		return NewQuietMessageError(http.StatusConflict, "conversation_unavailable", "conversation cannot receive quiet messages", 0)
	}
	if t.PlaceholderInactive {
		return NewQuietMessageError(http.StatusConflict, "conversation_unavailable", "conversation has no active segment to receive quiet messages", 0)
	}
	return nil
}
