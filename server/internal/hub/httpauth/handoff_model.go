package httpauth

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/todoids"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// GuardHandoffModel refuses a queued inbox hand-off that names what its new conversation starts on when the target
// manager has not announced inbox_handoff_model: it would ignore the fields and start on the default without a word.
func GuardHandoffModel(w http.ResponseWriter, r *http.Request, capable bool) bool {
	if capable || r.Body == nil || r.Body == http.NoBody {
		return true
	}
	if _, ok := todoids.CheckCreate(w, r, proto.MessageBodyLimit); !ok {
		return false
	}
	raw, _ := io.ReadAll(r.Body) // CheckCreate left the whole body in memory
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var in assistantwire.QueuedHandoff
	_ = json.Unmarshal(raw, &in) // the manager answers a malformed body
	if in.PicksStart() {
		apierr.WriteCode(w, http.StatusNotImplemented, "inbox_handoff_model_unsupported", i18n.Err("inbox-errors.handoff_model_unsupported"))
		return false
	}
	return true
}
