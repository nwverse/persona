package httpauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// MachineSettings adds the settings a machine's manager keeps for it: agents.op_guard and agents.model_run_slots.
func MachineSettings(
	userLang func() i18n.Lang,
	machines func() []proto.Machine,
	canonical func(id string) string,
	call func(ctx context.Context, mid, method, path string, body, out any) error,
	add func(key, title, about, value string, get func(context.Context) (string, error), set func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)),
) {
	OpGuardSetting(userLang, machines, canonical, call, add)
	modelRunSlotsSetting(userLang, machines, canonical, call, add)
}

// modelRunSlotsSetting adds agents.model_run_slots: how many background model requests a machine's launchers answer at
// once (the manager's devices/model_run_slots.go, #52264). canonical and call are OpGuardSetting's.
func modelRunSlotsSetting(
	userLang func() i18n.Lang,
	machines func() []proto.Machine,
	canonical func(id string) string,
	call func(ctx context.Context, mid, method, path string, body, out any) error,
	add func(key, title, about, value string, get func(context.Context) (string, error), set func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)),
) {
	type state struct {
		Slots proto.ModelRunSlots `json:"slots"`
	}
	path := func(mid string) string { return "/api/v1/machines/" + mid + "/model-run-slots" }
	read := func(ctx context.Context, mid string) (proto.ModelRunSlots, error) {
		var st state
		if err := call(ctx, mid, http.MethodGet, path(mid), nil, &st); err != nil {
			return 0, fmt.Errorf("read the background model request limit: %w", err)
		}
		return st.Slots, nil
	}
	get := func(ctx context.Context) (string, error) {
		var b strings.Builder
		for _, m := range machines() {
			at := "unknown (its manager did not answer)"
			if slots, err := read(ctx, m.ID); err == nil {
				at = fmt.Sprintf("%d at once", slots)
			}
			fmt.Fprintf(&b, "%s (%s): %s\n", m.ID, m.Name, at)
		}
		if b.Len() == 0 {
			return "No machines.", nil
		}
		return b.String(), nil
	}
	set := func(ctx context.Context, v json.RawMessage) (string, func(context.Context) (string, error), error) {
		var a struct {
			Machine string `json:"machine"`
			state
		}
		if err := json.Unmarshal(v, &a); err != nil || !a.Slots.Valid() {
			return "", nil, fmt.Errorf(`value must be {"machine", "slots"} with slots from 1 to %d`, proto.MaxModelRunSlots)
		}
		list, id := machines(), canonical(strings.TrimSpace(a.Machine))
		i := slices.IndexFunc(list, func(m proto.Machine) bool { return m.ID == id })
		if i < 0 {
			return "", nil, fmt.Errorf("no machine %q", a.Machine)
		}
		now, err := read(ctx, id)
		if err != nil {
			return "", nil, err
		}
		if now == a.Slots {
			return fmt.Sprintf("%s already answers %d background model requests at once.", id, now), nil, nil
		}
		apply := func(ctx context.Context) (string, error) {
			if err := call(ctx, id, http.MethodPut, path(id), a.state, nil); err != nil {
				return "", err
			}
			return fmt.Sprintf("%s now answers %d background model requests at once (it was %d). Requests already waiting "+
				"follow it at once; an offline computer takes it when it connects, and one whose node is too old for this "+
				"setting stays at %d.", id, a.Slots, now, proto.DefaultModelRunSlots), nil
		}
		return i18n.T(userLang(), "hub-self_settings_modelrun.change",
			i18n.Args{"machine": list[i].Name, "now": now, "slots": a.Slots}), apply, nil
	}
	add("agents.model_run_slots", i18n.T(userLang(), "hub-self_settings_modelrun.title"),
		fmt.Sprintf("per machine, how many background model requests its Claude Code, Codex and Antigravity launchers "+
			"answer at once (Inbox, suggestions, the knowledge base and extensions, where their model is a launcher): %d by "+
			"default, 1 to %d. Each is a CLI process on that computer using its account's quota. The others wait, and the "+
			"wait counts toward each request's own time limit, so raise it on a computer with CPU and memory to spare when "+
			"they time out. get lists each machine's number", proto.DefaultModelRunSlots, proto.MaxModelRunSlots),
		fmt.Sprintf(`{"machine": machine id, "slots": 1 to %d}`, proto.MaxModelRunSlots), get, set)
}
