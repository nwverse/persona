package convswitch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// SegmentsKey controls admission of new switches. Existing segments keep routing.
const SegmentsKey = "assistant.segments"

// ActiveOperationView summarizes an open switch for GET /segments. When phase is "active",
// replaceable reports whether IdleSwitchTarget permits replacing the idle segment before first input,
// and carry reports the active fresh-segment carry mode when present.
func ActiveOperationView(sw *db.ConversationSwitch, replaceable bool) map[string]any {
	if sw == nil {
		return nil
	}
	out := map[string]any{"operation_id": sw.OperationID, "phase": sw.Phase, "error": sw.Error}
	if sw.Phase == "active" {
		out["replaceable"] = replaceable
	}
	var req LogicalSwitchRequest
	if json.Unmarshal(sw.Request, &req) == nil && req.Carry.Valid() {
		out["carry"] = string(req.Carry)
	}
	return out
}

// SegmentsEnabled reports whether this manager accepts new segment switches.
func (c *Component) SegmentsEnabled(ctx context.Context) bool {
	if c.host.Store() == nil {
		return false
	}
	var v struct {
		Enabled *bool `json:"enabled"`
	}
	_, err := c.host.Store().Setting(ctx, SegmentsKey, &v)
	return err == nil && (v.Enabled == nil || *v.Enabled)
}

// LogicalRoutes registers segment settings, explicit switches and operation receipts on the component Host.
func (c *Component) LogicalRoutes() {
	c.LogicalRoutesOn(c.host)
}

// LogicalRoutesOn registers the logical-switch routes through routes. Production supplies the kernel-backed route port;
// component tests supply their fake Host. Explicit switch starts go through Host.ConversationSwitch().Begin so a single
// conversation's mutations and operation receipts share one boundary.
func (c *Component) LogicalRoutesOn(routes platform.Routes) {
	routes.Handle("GET /api/v1/assistant/segments", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteJSON(w, map[string]any{"enabled": c.SegmentsEnabled(r.Context()), "feature": "assistant_segments", "routing": true})
	})
	routes.Handle("PUT /api/v1/assistant/segments", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		var p struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&p); err != nil {
			apierr.Write(w, 400, err)
			return
		}
		if c.host.Store() == nil {
			apierr.Call(w, c.host.Refusal(r.Context(), "unavailable"))
			return
		}
		if err := c.host.Store().PutSetting(r.Context(), SegmentsKey, p); err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, p)
	})
	start := func(w http.ResponseWriter, r *http.Request, machine string, request LogicalSwitchRequest, queue bool) {
		switches := c.host.ConversationSwitch()
		if switches == nil {
			apierr.Call(w, c.host.Refusal(r.Context(), "unavailable"))
			return
		}
		request.Owner = true
		var op Receipt
		var err error
		if queue {
			op, err = c.Queue(r.Context(), machine, r.PathValue("id"), request)
		} else if op, err = switches.Begin(r.Context(), machine, r.PathValue("id"), request); err == nil && op.epoch != 0 { // a replay started nothing
			c.replaceQueued(r.Context(), machine, r.PathValue("id"), request.OperationID)
		}
		if err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, struct {
			OperationID string `json:"operation_id"`
			Phase       string `json:"phase"`
			Epoch       int64  `json:"epoch,omitempty"`
		}{op.id, op.phase, op.epoch})
	}
	routes.Handle("POST /api/v1/assistant/conversations/{id}/new-segment", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		// The manager alone resolves the current execution, including a segment on another computer.
		var body assistantwire.NewSegmentRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF || !body.Carry.Valid() {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-conversation_segments.unavailable"))
			return
		}
		start(w, r, string(body.MachineID), LogicalSwitchRequest{
			OperationID: string(body.OperationID), ExpectedEpoch: body.ExpectedEpoch, FreshSegment: true, Carry: body.Carry,
		}, false)
	})
	routes.Handle("POST /api/v1/assistant/conversations/{id}/switch", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		var p struct {
			LogicalSwitchRequest
			SourceMachine string `json:"source_machine_id"`
			Queue         bool   `json:"queue"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			apierr.Write(w, 400, err)
			return
		}
		if p.AutoFreshSegment {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-conversation_segments.internal_auto_fresh_segment",
				i18n.Args{"field": "auto_fresh_segment"}))
			return
		}
		p.AllowOfflineSource, p.MachineFallback, p.FollowsDefault = false, nil, false
		if p.Carry != assistantwire.SegmentCarryUnset {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-conversation_segments.unavailable"))
			return
		}
		start(w, r, p.SourceMachine, p.LogicalSwitchRequest, p.Queue)
	})
	routes.Handle("DELETE /api/v1/assistant/conversations/{id}/switch/{operation}", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		op, err := c.CancelQueued(r.Context(), r.PathValue("id"), r.PathValue("operation"))
		switch {
		case errors.Is(err, ErrQueuedSwitchUnknown):
			apierr.Write(w, http.StatusNotFound, err)
		case errors.Is(err, ErrQueuedSwitchDone), errors.Is(err, ErrQueuedSwitchReplaced):
			apierr.Write(w, http.StatusConflict, err)
		case err != nil:
			apierr.Call(w, err)
		default:
			apierr.WriteJSON(w, cancelledView{op.id, op.phase})
		}
	})
	routes.Handle("GET /api/v1/assistant/conversations/{id}/switch/{operation}", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		switches := c.host.ConversationSwitch()
		if switches == nil {
			apierr.Call(w, c.host.Refusal(r.Context(), "unavailable"))
			return
		}
		k := OperationKey{ref: assistantwire.SessionRef{MachineID: r.URL.Query().Get("machine_id"), SessionID: r.PathValue("id")}, id: r.PathValue("operation"), public: true}
		op, err := c.observe(r.Context(), switches, k)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		if op.phase == "" {
			http.NotFound(w, r)
			return
		}
		apierr.WriteJSON(w, struct {
			OperationID   string                `json:"operation_id"`
			Phase         string                `json:"phase"`
			ExpectedEpoch int64                 `json:"expected_epoch"`
			Error         string                `json:"error"`
			BlockedInput  *db.ConversationInput `json:"blocked_input"`
		}{op.id, op.phase, op.epoch, op.reason, op.blocked})
	})
}
