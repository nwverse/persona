package assistant

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

// connectionState holds this connection generation's assistant context.
// These tables do not outlive the connection; resident process state belongs
// to Owner and Resident respectively.
type connectionState struct {
	categories         map[string]agentexec.CategoriesState
	ctxSent            map[string]map[string]string
	ctxOpenTodo        map[string]string
	ctxRev             map[string]int64
	ctxTools           map[string][]string
	resumeSignIn       map[[2]string]resumeSignInAnswer
	skillImports       assistantskills.Importer
	settledCompactions SettledCompactions
	mcpMounts          MCPMountBook
}

type resumeSignInAnswer struct {
	state string
	at    time.Time
}

// SetSessionCategories records the manager's latest attestation for id.
func (o *Owner) SetSessionCategories(id string, state agentexec.CategoriesState) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.categories == nil {
		o.categories = map[string]agentexec.CategoriesState{}
	}
	o.categories[id] = state
}

// FailClosedSessionCategories retains an earlier attestation when one exists;
// otherwise recovery starts without categories rather than inheriting a track's defaults.
func (o *Owner) FailClosedSessionCategories(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.categories == nil {
		o.categories = map[string]agentexec.CategoriesState{}
	}
	if _, ok := o.categories[id]; !ok {
		o.categories[id] = agentexec.CategoriesState{}
	}
}

// SessionCategories returns the conversation's attested categories.
func (o *Owner) SessionCategories(id string) (agentexec.CategoriesState, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	state, ok := o.categories[id]
	return state, ok
}

// TurnContextBaseline returns the last snapshot sections and retained todo index.
func (o *Owner) TurnContextBaseline(id string) (map[string]string, string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return maps.Clone(o.ctxSent[id]), o.ctxOpenTodo[id]
}

// commitTurnContext records a snapshot after its message was accepted.
func (o *Owner) commitTurnContext(id string, next map[string]string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ctxSent, o.ctxOpenTodo = sessionassistant.CommitDelivery(o.ctxSent, o.ctxOpenTodo, id, maps.Clone(next))
}

// ForgetTurnContext makes the next turn send the complete snapshot.
func (o *Owner) ForgetTurnContext(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.ctxSent, id)
}

// noteTurnRevision records the hub snapshot revision accepted for id.
func (o *Owner) noteTurnRevision(id string, revision int64) {
	if revision <= 0 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.ctxRev == nil {
		o.ctxRev = map[string]int64{}
	}
	o.ctxRev[id] = revision
}

// TurnRevisionOlder reports whether answer predates the snapshot already sent.
func (o *Owner) TurnRevisionOlder(id string, revision int64) bool {
	if revision <= 0 {
		return false
	}
	return revision < o.TurnRevision(id)
}

// TurnRevision returns the last snapshot revision accepted for id.
func (o *Owner) TurnRevision(id string) int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.ctxRev[id]
}

// SwapContextTools records startup tools and returns the catalog changes.
func (o *Owner) SwapContextTools(id string, tools []string) (added, gone []string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return mcpcatalog.SwapTools(&o.ctxTools, id, tools)
}

// SetMCPMounts records the mounts from this directory's latest prepare.
func (o *Owner) SetMCPMounts(cwd string, mounts assistantwire.AssistantMCPMounts) {
	o.mcpMounts.Set(cwd, mounts)
}

// MCPMounts returns a copy of the prepared mounts for cwd.
func (o *Owner) MCPMounts(cwd string) assistantwire.AssistantMCPMounts { return o.mcpMounts.Get(cwd) }

// MCPRevision returns the prepared mount revision for cwd.
func (o *Owner) MCPRevision(cwd string) string { return o.mcpMounts.Revision(cwd) }

// ContextTools returns the tools recorded at id's last process start.
func (o *Owner) ContextTools(id string) []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.ctxTools[id])
}

// SkillImporter returns this connection's bounded skill-import receipts.
func (o *Owner) SkillImporter() *assistantskills.Importer { return &o.skillImports }

// SettledCompactions returns the connection's fileless compaction rows.
func (o *Owner) SettledCompactions() *SettledCompactions { return &o.settledCompactions }

// TurnContext prepares a message's incremental snapshot. A refused input
// leaves both the revision and the sections unchanged.
func (o *Owner) TurnContext(id string, st record.View, snapshot, recoveryID, recovery, viewErrors string, revision int64) (string, func(*record.Store)) {
	seen, openIndex := o.TurnContextBaseline(id)
	block, next, _ := sessionassistant.DeliveryBlock(seen, openIndex, snapshot)
	commitBaseline := block != "" || (snapshot != "" && len(next) > 0)
	block, recoveryID, recovery = RecoveryBlock(st, block, recoveryID, recovery)
	if viewErrors != "" {
		block = strings.TrimSpace(block + "\n" + viewErrors)
	}
	return block, func(rows *record.Store) {
		rows.ContextDelivered(id, recovery, recoveryID)
		o.noteTurnRevision(id, revision)
		if commitBaseline {
			o.commitTurnContext(id, next)
		}
	}
}

// ContextCompacted drops the old delivery baseline and opening, including any
// supervision or model fallback tied to the old context. Only the comparison
// index for open tasks survives.
func (o *Owner) ContextCompacted(records ModelRecords, newID func() string, id string) {
	records.rows.ContextCompacted(id, newID)
	o.ForgetTurnContext(id)
	if p := o.Session(id); p != nil {
		p.SupervisionForgotten()
	}
	o.ContextReplaced(records, id)
}
