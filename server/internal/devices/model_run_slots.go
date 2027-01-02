package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// How many background model requests a machine's launchers answer at once (#52264, docs/assistant/model-config.md
// "Running API purposes on a launcher"): each model.run is a CLI process there, so a laptop keeps to two and a
// workstation may take more.

// modelRunSlotsKey is where a machine's choice is kept (the hub's settings table).
func modelRunSlotsKey(machine string) string { return "model_run_slots/" + machine }

// modelRunSlots is how many model.run calls the machine runs at once: what the user chose, else the default. One out of
// range, kept by another version, is the one the node takes for it.
func (m *Machine) modelRunSlots(ctx context.Context) (proto.ModelRunSlots, error) {
	slots := proto.DefaultModelRunSlots
	if m.d.opts.Store != nil {
		if _, err := m.d.opts.Store.Setting(ctx, modelRunSlotsKey(m.cfg.ID), &slots); err != nil {
			return 0, err
		}
	}
	return slots.InRange(), nil
}

// modelRunSlotsUpdate is the number kept, for a node.configure. Its Seq is taken before the number is read, so of all
// the calls sent the one with the highest Seq has the last number kept.
func (m *Machine) modelRunSlotsUpdate(ctx context.Context) (proto.ModelRunSlotsUpdate, error) {
	seq := m.d.modelRunSlotsSeq.Add(1)
	slots, err := m.modelRunSlots(ctx)
	return proto.ModelRunSlotsUpdate{Slots: &slots, Seq: seq}, err
}

// setModelRunSlots stores the machine's choice and hands it to the node, as configureNode does when it connects. It
// reaches the calls already waiting there.
func (m *Machine) setModelRunSlots(ctx context.Context, slots proto.ModelRunSlots) error {
	if m.d.opts.Store == nil {
		return i18n.Err("devices-api.no_store")
	}
	if err := m.d.opts.Store.PutSetting(ctx, modelRunSlotsKey(m.cfg.ID), slots); err != nil {
		return err
	}
	told := make(chan struct{})
	m.d.workers.Add(1)
	go func() {
		defer m.d.workers.Done()
		defer close(told)
		m.tellModelRunSlots(context.WithoutCancel(ctx))
	}()
	select {
	case <-told:
	case <-time.After(modelRunSlotsWait): // it goes on without the caller
	}
	return nil
}

// modelRunSlotsWait bounds one try to tell the node, and how long a change waits for that.
const modelRunSlotsWait = 10 * time.Second

// tellModelRunSlots hands the node the number kept. A call the node did not take (the link is down and may be resumed,
// the node may restart, another node.configure holds it up) is made again, and so is one whose number could not be read:
// the connection may go on, and then nothing else tells the node. One it may have taken is not, and a computer that is
// offline is told when it connects.
func (m *Machine) tellModelRunSlots(ctx context.Context) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	if m.ctx != nil {
		defer context.AfterFunc(m.ctx, stop)() // the machine is let go
	}
	for again := true; again && ctx.Err() == nil; {
		try, cancel := context.WithTimeout(ctx, modelRunSlotsWait)
		update, err := m.modelRunSlotsUpdate(try)
		if again = err != nil; !again {
			err = m.call(try, nodeproto.MethodConfigure, update, nil)
			again = restartingError(err) || errors.Is(err, rpc.ErrSuspended) || errors.Is(err, rpc.ErrNotSent) && errors.Is(err, context.DeadlineExceeded)
		}
		if err != nil {
			m.d.logf("[%s] configure model run slots: %v", m.cfg.ID, err)
		}
		if again {
			<-try.Done()
		}
		cancel()
	}
}

// modelRunSlotsState is what GET / PUT /api/v1/machines/{mid}/model-run-slots answer: the setting in force.
type modelRunSlotsState struct {
	Slots proto.ModelRunSlots `json:"slots"`
}

// getModelRunSlots: GET /api/v1/machines/{mid}/model-run-slots.
func (d *Devices) getModelRunSlots(w http.ResponseWriter, r *http.Request, m *Machine) {
	slots, err := m.modelRunSlots(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, modelRunSlotsState{Slots: slots})
}

// putModelRunSlots: PUT /api/v1/machines/{mid}/model-run-slots {"slots": 1 to proto.MaxModelRunSlots}. Stored while the
// machine is offline too (sent when it connects).
func (d *Devices) putModelRunSlots(w http.ResponseWriter, r *http.Request, m *Machine) {
	var in modelRunSlotsState
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || !in.Slots.Valid() {
		writeErr(w, http.StatusBadRequest, i18n.Err("devices-api.model_run_slots_range", i18n.Args{"max": int(proto.MaxModelRunSlots)}))
		return
	}
	if err := m.setModelRunSlots(r.Context(), in.Slots); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, in)
}
