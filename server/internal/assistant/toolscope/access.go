package toolscope

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type provider interface {
	ReadOffers(context.Context) map[string]assistantwire.ReadOffer
	ToolAccess(string) (bool, bool)
}
type ledger interface {
	Custody(context.Context, string, string) (*db.CustodyRow, error)
}
type directory func(context.Context, string, string, bool, bool) ([]proto.Tool, error)

// Access has no cache. A failed ledger read must never fall back to the
// subagent index, which can outlive a revoked or reassigned task.
type Access struct {
	provider provider
	store    ledger
	list     directory
	allowed  func(context.Context, string, string, string) bool
	active   func(context.Context, string, string, string) bool
}

func New(ext any, store ledger, list directory, allowed, active func(context.Context, string, string, string) bool) Access {
	p, _ := ext.(provider)
	return Access{p, store, list, allowed, active}
}

func Bind(r *assistantwire.ResolvedLaunchWire, todo, peer string) {
	if g := r.DelegatedReadScopes; g != nil {
		bound := *g
		bound.TodoID, bound.A2ATaskID = todo, peer
		r.DelegatedReadScopes = &bound
	}
}

func (a Access) live(ctx context.Context, machine, session string, depth int) *assistantwire.DelegatedReadScopes {
	if depth >= 8 || a.provider == nil || a.store == nil || machine == "" || session == "" {
		return nil
	}
	row, err := a.store.Custody(ctx, machine, session)
	var r assistantwire.ResolvedLaunchWire
	if err != nil || row == nil || row.ChildMachine != machine || row.ChildSession != session || json.Unmarshal(row.ResolvedLaunch, &r) != nil || r.DelegatedReadScopes == nil {
		return nil
	}
	g := r.DelegatedReadScopes
	if !g.ChatScope.ExcludeDirectChats || len(g.Tools) == 0 || !valid(g.ChatScope.AllowedChats) {
		return nil
	}
	if g.A2ATaskID != "" {
		st, ok := a.store.(interface {
			A2AGet(context.Context, string) (*db.A2ARow, error)
		})
		if !ok || row.A2ATaskID != g.A2ATaskID {
			return nil
		}
		t, err := st.A2AGet(ctx, g.A2ATaskID)
		if err != nil || t == nil || t.TargetMachine != machine || t.TargetSession != session || relaypriority.A2ATerminal(t.State) {
			return nil
		}
	} else if g.TodoID == "" || row.TodoID != g.TodoID || !a.active(ctx, machine, session, g.TodoID) {
		return nil
	}
	if g.ParentSession != "" {
		parent := a.live(ctx, g.ParentMachine, g.ParentSession, depth+1)
		if parent == nil {
			return nil
		}
		for _, name := range g.Tools {
			if parent.Bindings[name] != g.Bindings[name] {
				return nil
			}
		}
		if ids := parent.ChatScope.AllowedChats; len(ids) > 0 && (len(g.ChatScope.AllowedChats) == 0 || slices.ContainsFunc(g.ChatScope.AllowedChats, func(id string) bool { return !slices.Contains(ids, id) })) {
			return nil
		}
	}
	for _, source := range g.Sources {
		if !a.allowed(ctx, machine, session, source) {
			return nil
		}
	}
	for _, name := range g.Tools {
		if g.Bindings[name] == "" || !slices.Contains(g.Sources, g.Bindings[name]) {
			return nil
		}
	}
	return g
}

// ForCall binds authorization to exactly one invocation, including ordinary
// agent-facing chat reads made by a scoped worker.
func (a Access) ForCall(ctx context.Context, machine, session, name string, assistant bool) (context.Context, bool) {
	if assistant || a.provider == nil {
		return ctx, false
	}
	known, read := a.provider.ToolAccess(name)
	if !known || !read {
		return ctx, false
	}
	g := a.live(ctx, machine, session, 0)
	if g == nil {
		return ctx, false
	}
	o, ok := a.provider.ReadOffers(ctx)[name]
	if !ok || !slices.Contains(g.Tools, name) || g.Bindings[name] != o.Source {
		if ok && o.Chat {
			return connector.WithDelegatedRead(ctx, name, "", true, nil), false
		}
		return ctx, false
	}
	return connector.WithDelegatedRead(ctx, name, o.Source, o.Chat, g.ChatScope.AllowedChats), true
}

func PlanRequest(args json.RawMessage, index int) (json.RawMessage, error) {
	type selector struct {
		ReadScopes json.RawMessage `json:"read_scopes"`
	}
	var in struct {
		selector
		Tasks []selector `json:"tasks"`
	}
	if json.Unmarshal(args, &in) != nil || index >= len(in.Tasks) {
		return nil, invalid
	}
	if raw := in.Tasks[index].ReadScopes; len(raw) > 0 {
		if len(in.ReadScopes) > 0 {
			return nil, invalid
		}
		return raw, nil
	}
	return in.ReadScopes, nil
}

func InSpace(source, space string, hidden, private bool) bool {
	return !hidden && !private && (space == "" || !strings.HasPrefix(source, "ext:"))
}
