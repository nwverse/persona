// Runs owns one Antigravity model.run request end to end: the warm ACP worker pool, the isolated cold CLI run,
// launcher/channel key construction and the launcher health check.
//
// The scheduling state machine and the worker process/turn engine live in modelpool. This package keeps the
// Antigravity-specific decisions and private pool state; the node composition root resolves launcher, runtime and
// source-proxy facts into Facts and supplies the few process/profile operations that belong to the node.

package agymodels

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	agyAgent          = "agy"
	agyGeminiProvider = "gemini"
)

// Resolver resolves the node facts for one request and the orchestrator model catalog.
type Resolver interface {
	Resolve(ctx context.Context, p proto.ModelRunParams, builtinBacked bool) (context.Context, Facts, func())
	OrchestratorCatalog(ctx context.Context, name string) []proto.AgentModel
	// ColdSourceProxy resolves the attribution proxy only when a cold command is about to run.
	ColdSourceProxy() *sourceproxy.Lazy
}

// Checks supplies the runtime facts CheckRun turns into a launcher check result.
type Checks interface {
	// Runtime describes name's connected runtime. managed says a managed launcher owns the name; hasRuntime and
	// builtin describe the connection, label is its display name and quotaScope the runtime account scope.
	Runtime(name string) (managed, hasRuntime, builtin bool, label, quotaScope string)
	// QuotaScope resolves a shell launcher's account scope from its configuration, "" when it has none.
	QuotaScope(name string) string
}

// Runs is the only owner of one node's Antigravity warm workers.
type Runs struct {
	resolver  Resolver
	checks    Checks
	keychain  func(context.Context) string
	sanitizer modelpool.OutputSanitizer
	nodeBin   string

	mu   sync.Mutex
	warm *pool
}

var (
	_ agentexec.ModelInvoker        = (*Runs)(nil)
	_ agentexec.OrchestratorInvoker = (*Runs)(nil)
	_ agentexec.ModelRunChecker     = (*Runs)(nil)
)

// New builds the Antigravity invoker of one node. nodeBin is this node's own executable, used for model-source
// attribution in cold processes.
func New(resolver Resolver, checks Checks, keychain func(context.Context) string,
	sanitizer modelpool.OutputSanitizer, nodeBin string) *Runs {
	return &Runs{
		resolver: resolver, checks: checks, keychain: keychain, sanitizer: sanitizer, nodeBin: nodeBin,
	}
}

// Invoke reuses the on-demand warm `agy acp` worker when all zero-side-effect guardrails hold and transparently falls
// back to the isolated cold run otherwise.
func (r *Runs) Invoke(ctx context.Context, req agentexec.ModelInvokeRequest) (proto.ModelRunAnswer, error) {
	p := req.Params
	var finish func()
	ctx, facts, finish := r.resolver.Resolve(ctx, p, req.VerifiedRuntime)
	if finish != nil {
		defer finish()
	}
	if _, isProfile := profileID(p.Launcher); !isProfile && facts.remoteAgentOnly {
		// Its agy runs on remote agents, in a terminal pane only; a one-shot request has no pane, and `agy -p` and
		// `agy acp` refuse --remote-agent (proto.Launcher.RemoteAgent).
		return proto.ModelRunAnswer{}, remoteAgentRefusal(p.Launcher)
	}
	if ans, handled, err := r.modelRunAgyWarmFacts(ctx, p, req.VerifiedRuntime, req.Timeout, facts); handled {
		return ans, err
	}
	return r.modelRunAgyColdFacts(ctx, p, req.VerifiedRuntime, req.Timeout, facts)
}

// CheckOrchestrator: the roles belong to an Orchestrator model.
func (r *Runs) CheckOrchestrator(p proto.ModelRunParams) error {
	if p.Model != "" && !proto.IsOrchestratorModelID(p.Model) {
		return fmt.Errorf("model.run: orchestrator settings require an Orchestrator model")
	}
	return nil
}

func (r *Runs) agyPool() *pool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.warm == nil {
		r.warm = newPool()
	}
	return r.warm
}

// Close ends every warm worker before the node exits. It is safe on a nil *Runs.
func (r *Runs) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	p := r.warm
	r.warm = nil
	r.mu.Unlock()
	if p != nil {
		p.Close()
	}
}

// StopProfile ends the warm worker of an account that is being drained.
func (r *Runs) StopProfile(id string) {
	r.mu.Lock()
	p := r.warm
	r.mu.Unlock()
	if p != nil {
		p.StopProfile(profile.Scope(id))
	}
}

func profileID(launcher string) (string, bool) {
	return strings.CutPrefix(launcher, profile.Prefix)
}

func remoteAgentRefusal(launcher string) error {
	b, _ := json.Marshal(map[string]string{"delivered": "none"})
	return &rpc.Error{
		Code:    "agy_remote_agent_pane_only",
		Message: fmt.Sprintf("launcher %s runs Antigravity on remote agents in a terminal pane only; pick another launcher for model requests", launcher),
		Data:    b,
	}
}
