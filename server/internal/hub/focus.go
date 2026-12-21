package hub

import (
	"errors"
	"net/http"
	"time"
)

// Keep this control separate from send, its retries, transcript and echo cache.
func (h *Hub) sessionFocus(w http.ResponseWriter, r *http.Request, m *Machine) {
	w.Header().Set("Cache-Control", "no-store")
	sid := r.PathValue("sid")
	if principalOf(r.Context()).Role != roleFull || restrictedAgentData(r) || paneAddress(sid) {
		writeErr(w, http.StatusForbidden, errors.New("full device required"))
		return
	}
	p, ok := optionalObject(w, r, 400<<10)
	if !ok {
		return
	}
	action, _ := p["action"].(string)
	valid := false
	id, _ := p["id"].(string)
	text, _ := p["text"].(string)
	rev, _ := p["revision"].(string)
	switch action {
	case "status":
		valid = len(p) == 1
	case "enable", "disable":
		valid = len(p) == 2 && rev != ""
	case "hold":
		valid = len(p) == 4 && id != "" && rev != "" && text != ""
	case "release-once", "cancel", "check":
		valid = len(p) == 3 && id != "" && rev != ""
	}
	if !valid {
		writeErr(w, http.StatusBadRequest, errors.New("invalid outbox request"))
		return
	}
	p["session_id"] = sid
	out, ok := h.callNode(w, r, m, "session.focus", p, 30*time.Second, "rpc-errors.node_outdated", nil)
	if ok {
		writeJSON(w, out)
	}
}
