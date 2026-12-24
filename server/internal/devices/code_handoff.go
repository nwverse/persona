package devices

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/devices/codehandoff"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// CodeHandoffs are this manager's code handoffs (docs/server/code-handoff.md).
func (d *Devices) CodeHandoffs() *codehandoff.Service {
	d.handoffsOnce.Do(func() {
		st, _ := d.opts.Store.(codehandoff.Store)
		d.handoffs = codehandoff.New(handoffNodes{d}, st, d.logf)
	})
	return d.handoffs
}

type handoffNodes struct{ d *Devices }

func (n handoffNodes) Call(ctx context.Context, machine, method string, params, out any) error {
	m := n.d.machineByID(machine)
	if m == nil {
		return errOffline // its computer is not connected to this manager any more; it may come back
	}
	return m.call(ctx, method, params, out)
}

func (n handoffNodes) Computer(machine string) (devicewire.CodeHandoffComputer, bool) {
	m := n.d.machineByID(machine)
	if m == nil {
		return devicewire.CodeHandoffComputer{}, false
	}
	return devicewire.CodeHandoffComputer{ID: wireids.MachineID(m.cfg.ID), Name: m.cfg.Name, Online: m.isOnline()}, true
}

func (n handoffNodes) Capable(machine string) bool {
	m := n.d.machineByID(machine)
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return nodeHas(m.info, nodeproto.CodeHandoff)
}

func (d *Devices) codeHandoffRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/code-handoffs", d.getCodeHandoffs)
	api.HandleFunc("POST /api/v1/code-handoffs/{id}/return", d.codeHandoffStep(func(r *http.Request, id string) (devicewire.CodeHandoffView, error) {
		var in devicewire.CodeHandoffReturnRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			return devicewire.CodeHandoffView{}, errors.New("bad JSON: " + err.Error())
		}
		return d.CodeHandoffs().Return(r.Context(), id, devicewire.CodeHandoffCaller{}, in.DropIgnored)
	}))
	api.HandleFunc("POST /api/v1/code-handoffs/{id}/revoke", d.codeHandoffStep(func(r *http.Request, id string) (devicewire.CodeHandoffView, error) {
		return d.CodeHandoffs().Revoke(r.Context(), id, devicewire.CodeHandoffCaller{})
	}))
	api.HandleFunc("POST /api/v1/code-handoffs/{id}/discard", d.codeHandoffStep(func(r *http.Request, id string) (devicewire.CodeHandoffView, error) {
		return d.CodeHandoffs().Discard(r.Context(), id)
	}))
}

var errHandoffDevice = errors.New("only a signed-in device can see and change code handoffs")

func (d *Devices) getCodeHandoffs(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		writeErr(w, http.StatusForbidden, errHandoffDevice)
		return
	}
	list, err := d.CodeHandoffs().List(r.Context())
	if err != nil {
		apierr.Call(w, err)
		return
	}
	writeJSON(w, devicewire.CodeHandoffList{Enabled: d.opts.CodeHandoffsOn != nil && d.opts.CodeHandoffsOn(), Handoffs: list})
}

// codeHandoffStep answers the handoff as it stands after a step. A step that waits for a computer is a success: the
// handoff says what is open, and the manager goes on with it.
func (d *Devices) codeHandoffStep(step func(r *http.Request, id string) (devicewire.CodeHandoffView, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			writeErr(w, http.StatusForbidden, errHandoffDevice)
			return
		}
		v, err := step(r, r.PathValue("id"))
		var re *rpc.Error
		switch {
		case err == nil, v.ID != "" && !(errors.As(err, &re) && re.Code != ""):
			writeJSON(w, v)
		case re != nil && re.Code == wire.CodeHandoffUnknown:
			writeErrCode(w, http.StatusNotFound, re.Code, err)
		case re != nil && re.Code != "":
			writeErrCode(w, http.StatusConflict, re.Code, err)
		default:
			apierr.Call(w, err)
		}
	}
}
