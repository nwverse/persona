package frontlane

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
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

// questionMost is how long a question may be, in bytes.
const questionMost = 64 << 10

// Ask decides about text, which a call or another way of talking to Persona heard, by the rules for a typed message. It
// claims nothing, hands over nothing and keeps nothing: whoever asks acts, or not, with the rights it has anyway.
// Anything but a lead is for the caller to do as it always did, and so is a text with two requests, because the caller
// has one message to send. sees says whether the caller may know of a lead.
func (l Lane) Ask(ctx context.Context, conversation, text string, sees func(lead wireids.ConversationID) bool) (string, wireids.ConversationID) {
	_, works := l.state()
	if text = strings.TrimSpace(text); l.router == nil || !works || text == "" || !carries(text) {
		return modapi.OwnerMessageMain, ""
	}
	before, leave := l.line.enter("ask\x00" + conversation) // beside the typed ones, which wait for none of these
	defer leave()
	if len(before) >= parallel {
		return modapi.OwnerMessageMain, ""
	}
	ctx, cancel := context.WithTimeout(ctx, decideWithin)
	defer cancel()
	m := l.message(ctx, text)
	m.Leads = slices.DeleteFunc(m.Leads, func(lead modapi.OwnerMessageLead) bool { return !sees(lead.ID) })
	if len(m.Leads) == 0 {
		return modapi.OwnerMessageMain, ""
	}
	m.Earlier = l.earlier(ctx, conversation, m.Leads, time.Now())
	route := l.router.RouteOwnerMessage(ctx, m)
	if route.Then.At > 0 || route.Outcome == modapi.OwnerMessageLeadTo && !offers(m.Leads, string(route.Lead)) {
		return modapi.OwnerMessageMain, ""
	}
	return cmp.Or(route.Outcome, modapi.OwnerMessageMain), route.Lead
}

// RegisterRoutes mounts RouteFrontLane. lane is a conversation's, false when it has none, and machine is where a
// conversation is. hidden says whether an extension is not shown one. always asks for the lane of one that has it off.
func RegisterRoutes(handle func(string, http.HandlerFunc), hidden func(ctx context.Context, conversation string) bool,
	machine func(ctx context.Context, conversation string) string, lane func(ctx context.Context, machine, conversation string, always bool) (Lane, bool)) {
	handle(assistantwire.RouteFrontLane, func(w http.ResponseWriter, r *http.Request) {
		ctx, id := r.Context(), r.PathValue("id")
		sees := func(wireids.ConversationID) bool { return true }
		if r.Header.Get(assistantwire.RoleHeader) != "" {
			sees = func(c wireids.ConversationID) bool { return !hidden(ctx, string(c)) }
		}
		var q assistantwire.FrontLaneQuestion
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, questionMost)).Decode(&q); err != nil {
			apierr.Write(w, http.StatusBadRequest, errors.New("bad request body"))
			return
		}
		out := assistantwire.FrontLaneDecision{Outcome: modapi.OwnerMessageMain}
		if l, ok := lane(ctx, machine(ctx, id), id, false); ok && sees(wireids.ConversationID(id)) {
			if out.Outcome, out.Lead = l.Ask(ctx, id, q.Text, sees); out.Lead != "" {
				out.MachineID = wireids.MachineID(machine(ctx, string(out.Lead)))
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		apierr.WriteJSON(w, out)
	})
}
