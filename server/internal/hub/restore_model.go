package hub

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/sessioncontrol"
)

func (h *Hub) restoreSessionModel(w http.ResponseWriter, r *http.Request, m *Machine) {
	sessioncontrol.RestoreModel(w, r, sessionPort{h, m})
}

func (h *Hub) sessionFocus(w http.ResponseWriter, r *http.Request, m *Machine) {
	sessioncontrol.Focus(w, r, sessionPort{h, m}, optionalObject)
}
