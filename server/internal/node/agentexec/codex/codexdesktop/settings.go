package codexdesktop

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// The model and effort a chat of the Codex App runs its next turn with, changed from the phone (#5575) as with the
// App's own picker: the window that owns the chat is asked over the App's bus (codex_desktop.go) to update the thread's
// settings for its next turn (thread-follower-update-thread-settings), so a running turn goes on as it was, and the
// App's picker shows the new model and effort too. The change counts once the window's read-model-settings shows it.
//
// The levels offered are what the chat's model takes on the App's own codex (model/list), as for a thread on an
// app-server (codex_effort.go); the phone's choice is shown until a turn starts after it, whose record then tells.

// codexAppModelsTTL: the App's model list is asked again after this long, in the background (the rows meanwhile offer
// the list kept).
const codexAppModelsTTL = 10 * time.Minute

type Catalog struct {
	read   func(context.Context, string) (map[string]agentexec.CodexModelEfforts, error)
	mu     sync.Mutex
	at     map[string]time.Time
	got    map[string]map[string]agentexec.CodexModelEfforts // home → model → its efforts
	failed map[string]string                                 // home → the failure last logged, not logged again on each retry (#9845)
	flight singleflight.Group
}

func NewCatalog(read func(context.Context, string) (map[string]agentexec.CodexModelEfforts, error)) *Catalog {
	return &Catalog{read: read, at: map[string]time.Time{}, got: map[string]map[string]agentexec.CodexModelEfforts{}, failed: map[string]string{}}
}

// ReadAppModels asks the codex the App bundles (codexAppCLI) for the models it lists for home, hidden ones too (a
// chat may run one), falling back to <home>/models_cache.json when the CLI is unavailable or empty.
func ReadAppModels(ctx context.Context, home string, find func() (string, error)) (map[string]agentexec.CodexModelEfforts, error) {
	cli, err := find()
	if err == nil {
		if s, startErr := openStdio(ctx, cli, home, os.TempDir()); startErr == nil {
			defer s.Close()
			if got, callErr := codex.ModelCatalog(ctx, s.Call); callErr == nil && len(got) > 0 {
				return got, nil
			} else if callErr != nil {
				err = callErr
			}
		} else {
			err = startErr
		}
	}
	if cached, ok := ReadHomeModelEfforts(home); ok {
		return cached, nil
	}
	return nil, err
}

func (n *Driver) codexAppModelMeta(home, model string) (agentexec.CodexModelEfforts, bool) {
	cache := n.catalog
	cache.mu.Lock()
	at, ok := cache.at[home]
	models := cache.got[home]
	cache.mu.Unlock()
	if !ok || time.Since(at) >= codexAppModelsTTL {
		cache.flight.DoChan(home, func() (any, error) {
			ctx, cancel := context.WithTimeout(context.Background(), SeedWait)
			defer cancel()
			got, err := cache.read(ctx, home)
			cache.mu.Lock()
			repeated := err != nil && cache.failed[home] == err.Error()
			if err != nil {
				got = models // the list kept, if any; asked again after the TTL
				cache.failed[home] = err.Error()
			} else {
				delete(cache.failed, home)
			}
			cache.mu.Unlock()
			if err != nil && !repeated {
				n.logf("codex app %s: model/list: %v; its chats offer every effort level", home, err)
			}
			cache.mu.Lock()
			cache.at[home], cache.got[home] = time.Now(), got
			cache.mu.Unlock()
			if err == nil && !ok {
				n.changes.Notify() // the rows can offer their models' own levels
			}
			return nil, nil
		})
	}
	if model == "" {
		return agentexec.CodexModelEfforts{}, false
	}
	e, found := models[model]
	return e, found
}

// codexAppEfforts are the levels a chat of the Codex App running model may be set to: the model's on the App's codex,
// else (a model it does not list, a list not read yet or that could not be read) Codex's whole list, as on an
// app-server (codex_effort.go). Empty: the model takes no effort. The list is read in the background, never here: the
// rows are listed again once it comes.
func (n *Driver) codexAppEfforts(home, model string) []string {
	if e, found := n.codexAppModelMeta(home, model); found {
		return e.Levels
	}
	return codex.EffortLevels
}

func (n *Driver) Decorate(s *proto.Session, home string, m Observation) {
	if s.Capabilities != nil {
		s.Capabilities.Model = proto.Bool(true)
	}
	p := n.ledger.Desktop(s.SessionID)
	s.Model = cmp.Or(p.ModelSince(m.modelAt), s.Model, m.appModel)
	s.Efforts, s.Effort = n.codexAppEfforts(home, cmp.Or(s.Model, m.model)), ""
	if len(s.Efforts) == 0 {
		s.Efforts = nil
		return
	}
	s.Effort = cmp.Or(m.effort, m.appEffort)
	if e, picked := p.EffortSince(m.effortAt); picked {
		s.Effort = e
	}
}

func (n *Driver) Change(ctx context.Context, id string, src Source, model, effort string, state *record.Store) error {
	var pending record.View
	if state != nil {
		if err := state.Loaded(ctx); err != nil {
			return err
		}
		pending, _ = state.Get(id)
	}
	wanted := cmp.Or(effort, pending.DesktopPendingEffort())
	if model != "" && effort == "" && pending.DesktopPendingEffort() != "" {
		if meta, known := n.codexAppModelMeta(src.Home(), model); known && !slices.Contains(meta.Levels, pending.DesktopPendingEffort()) {
			// Changing the model supersedes an initial effort that the new model cannot use, just as a normal model
			// change reconciles the current effort. The UI may choose its new effort in a subsequent request.
			wanted = codex.ReconcileEffort(codex.EffortsOf(meta))
		}
	}
	// A partial change also resolves the rest of the original setup before acknowledging it. Otherwise the first
	// message could replay older settings or reconcile its effort against a model the change never read back.
	if err := n.applySettings(ctx, id, src, cmp.Or(model, pending.DesktopPendingModel()), wanted); err != nil {
		return err
	}
	if pending.DesktopPendingModel() != "" || pending.DesktopPendingEffort() != "" {
		state.ConfirmDesktopPending(id, pending.DesktopPendingModel(), pending.DesktopPendingEffort())
	}
	return nil
}

// applySettings sets the model and/or effort of the next turn of a chat of the Codex App
// (Driver.SetSettings), and keeps what the window then has as the phone's choice.
func (n *Driver) applySettings(ctx context.Context, id string, src Source, model, effort string) error {
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" && effort == "" {
		return nil
	}
	if !CodexDesktopBusAvailable(src.Home()) {
		return CodexDesktopUnavailable(ctx)
	}
	if model != "" && !proto.ValidModelID(model) {
		return fmt.Errorf("invalid model %q", model)
	}
	m, prev := n.history.Observation(id, src), n.ledger.Desktop(id)
	curModel, curEffort, cleared := cmp.Or(prev.ModelSince(m.modelAt), m.model, m.appModel), cmp.Or(m.effort, m.appEffort), false
	if e, picked := prev.EffortSince(m.effortAt); picked {
		curEffort, cleared = e, e == ""
	}
	takesNone := false
	if effort != "" {
		levels := n.codexAppEfforts(src.Home(), cmp.Or(model, curModel))
		if len(levels) == 0 {
			return fmt.Errorf("这个会话的模型不支持设置思考强度")
		}
		if !slices.Contains(levels, effort) {
			return fmt.Errorf("这个会话的模型不支持思考强度 %s（可选：%s）", effort, strings.Join(levels, " / "))
		}
	} else if meta, known := n.codexAppModelMeta(src.Home(), model); known {
		if takesNone = len(meta.Levels) == 0; !takesNone && (cleared || curEffort != "" && !slices.Contains(meta.Levels, curEffort)) {
			effort = codex.ReconcileEffort(codex.EffortsOf(meta))
		}
	}
	read, err := n.SetSettings(ctx, src, model, effort)
	if err != nil {
		return err
	}
	n.ledger.PickDesktop(id, model, cmp.Or(effort, read), takesNone, cleared, time.Now())

	n.changes.Notify()
	return nil
}

// Observation combines the rollout and App database facts for the same thread.
type Observation struct {
	model, effort, appModel, appEffort string
	modelAt, effortAt                  time.Time
}

func Observe(model, effort, appModel, appEffort string, modelAt, effortAt time.Time) Observation {
	return Observation{model, effort, appModel, appEffort, modelAt, effortAt}
}

type History interface {
	Observation(id string, src Source) Observation
	Saved(ctx context.Context, home, thread string) (model, effort string, found bool, err error)
}

func (n *Driver) Settings(catalog *Catalog, ledger modelpool.CodexLedger, history History) {
	n.catalog, n.ledger, n.history = catalog, ledger, history
}

// ReadHomeModelEfforts reads effort metadata (including hidden models) from <home>/models_cache.json.
func ReadHomeModelEfforts(home string) (map[string]agentexec.CodexModelEfforts, bool) {
	leaf, ok := codexmodel.ReadHomeModelEfforts(home)
	if !ok {
		return nil, false
	}
	out := make(map[string]agentexec.CodexModelEfforts, len(leaf))
	for k, v := range leaf {
		out[k] = agentexec.CodexModelEfforts{Levels: v.Levels, Def: v.Def, Tiers: v.Tiers}
	}
	return out, len(out) > 0
}
