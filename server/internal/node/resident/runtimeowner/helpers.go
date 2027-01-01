package runtimeowner

import (
	"crypto/rand"
	"encoding/hex"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyAgent            = "agy"
	agyRuntimeID        = "agy"
	agyDesktopRuntimeID = runtimeextras.AgyDesktopRuntimeID
	cursorAgent         = "cursor"
	kiroRuntimeID       = "kiro"
	opencodeAgent       = "opencode"
	opencodeRuntimeID   = "opencode"
	piAgent             = "pi"

	agyInputMaxAge          = agyinput.MaxAge
	codeCommandInputRefused = agyinput.CodeRefused
)

var uuidRe = assistant.UUIDPattern

type agyPreview = agytranscript.AgyPreview

func agyConversationID(id string) (string, bool) {
	return panebind.ConversationID(id, agyAgent)
}

func newCommandInputCard(id, session, title, cwd, agent, label string, now time.Time, in proto.CommandInput) proto.Interaction {
	return agy.InputOrchNewCard(id, session, title, cwd, agent, label, now, in)
}

func nextAgyPreviews(previous map[string]agyPreview, rows []proto.Session) map[string]agyPreview {
	return agytranscript.NextPreviews(previous, rows)
}

func newAgyPreview() *agyPreview {
	return agytranscript.NewAgyPreview()
}

func parentPID(pid int) (int, error) {
	return procinfo.Parent(pid)
}

func sameDir(a, b string) bool {
	return localpath.SameDir(a, b)
}

func realPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

func validID(id string) bool {
	return nodeclient.ValidSessionID(id)
}

func runtimeQuotaScope(runtime, launcher string) string {
	return proto.RuntimeQuotaScope(runtime, launcher)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (b *Directory) presenceClock() time.Time {
	if b != nil && b.timing.presenceNow != nil {
		return b.timing.presenceNow()
	}
	return b.Clock()
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
}

func cloneBackground(tasks []proto.BackgroundTask) []proto.BackgroundTask {
	out := slices.Clone(tasks)
	for i := range out {
		task := &out[i]
		task.ExpiresAt = clonePtr(task.ExpiresAt)
		task.EndedAt = clonePtr(task.EndedAt)
		task.ExitCode = clonePtr(task.ExitCode)
	}
	return out
}

func cloneHierarchy(src *proto.SessionHierarchy) *proto.SessionHierarchy {
	if src == nil {
		return nil
	}
	h := *src
	h.CompletedTodo = clonePtr(h.CompletedTodo)
	h.Children = clonePtr(h.Children)
	h.EngineHistory = slices.Clone(h.EngineHistory)
	h.Aliases = slices.Clone(h.Aliases)
	h.BackgroundEnded = cloneBackground(h.BackgroundEnded)
	h.ContextBreakdown = h.ContextBreakdown.Clone()
	h.QueuedUnconfirmed = slices.Clone(h.QueuedUnconfirmed)
	h.WithdrawnQueuedIDs = slices.Clone(h.WithdrawnQueuedIDs)
	if h.View != nil {
		h.View = clonePtr(h.View)
		h.View.Reason = clonePtr(h.View.Reason)
	}
	h.PromptCache = clonePtr(h.PromptCache)
	h.Routes = slices.Clone(h.Routes)
	h.RouteLease = h.RouteLease.Clone()
	h.ArchiveSource = clonePtr(h.ArchiveSource)
	h.TopicSummary = h.TopicSummary.Clone()
	h.Bot = h.Bot.Clone()
	h.ReportedModels = maps.Clone(h.ReportedModels)
	return &h
}

// cloneSession detaches mutable row data before it crosses the directory lock.
// Scalar-only rows do not allocate.
func cloneSession(s proto.Session) proto.Session {
	s.ToolLoop = clonePtr(s.ToolLoop)
	if cp := clonePtr(s.Capabilities); cp != nil {
		cp.Close = clonePtr(cp.Close)
		cp.Rename = clonePtr(cp.Rename)
		cp.Modes = clonePtr(cp.Modes)
		cp.Model = clonePtr(cp.Model)
		cp.QueueEdit = clonePtr(cp.QueueEdit)
		cp.QueueSendNow = clonePtr(cp.QueueSendNow)
		if cp.QueueWithdraw != nil {
			cp.QueueWithdraw = new(slices.Clone(*cp.QueueWithdraw))
		}
		cp.Rewind = clonePtr(cp.Rewind)
		cp.RewindCode = clonePtr(cp.RewindCode)
		cp.Takeover = clonePtr(cp.Takeover)
		cp.ClaudeTakeover = clonePtr(cp.ClaudeTakeover)
		s.Capabilities = cp
	}
	if s.Tags != nil {
		s.Tags = new(slices.Clone(*s.Tags))
	}
	s.RequestedModel = clonePtr(s.RequestedModel)
	s.PendingEffort = clonePtr(s.PendingEffort)
	s.Ultracode = clonePtr(s.Ultracode)
	s.UltracodeLostAt = clonePtr(s.UltracodeLostAt)
	if pending := clonePtr(s.SessionPending); pending != nil {
		pending.PendingPermissionMode = clonePtr(pending.PendingPermissionMode)
		pending.PendingSwitch = clonePtr(pending.PendingSwitch)
		pending.PendingModel = clonePtr(pending.PendingModel)
		s.SessionPending = pending
	}
	s.Efforts = slices.Clone(s.Efforts)
	s.ServiceTiers = slices.Clone(s.ServiceTiers)
	s.ModelPick = clonePtr(s.ModelPick)
	s.ArchiveChangedAt = clonePtr(s.ArchiveChangedAt)
	s.NativeArchive = clonePtr(s.NativeArchive)
	if s.Compaction != nil {
		s.Compaction = clonePtr(s.Compaction)
		s.Compaction.FinishedAt = clonePtr(s.Compaction.FinishedAt)
	}
	s.Channels = slices.Clone(s.Channels)
	s.PaneIndex = clonePtr(s.PaneIndex)
	s.Queued = slices.Clone(s.Queued)
	if s.Undelivered != nil {
		messages := slices.Clone(*s.Undelivered)
		for i := range messages {
			messages[i].NextAt = clonePtr(messages[i].NextAt)
			messages[i].BackgroundTasks = slices.Clone(messages[i].BackgroundTasks)
		}
		s.Undelivered = &messages
	}
	s.Background = cloneBackground(s.Background)
	s.Subagents = slices.Clone(s.Subagents)
	for i := range s.Subagents {
		s.Subagents[i].LastTool = clonePtr(s.Subagents[i].LastTool)
	}
	s.Workflows = slices.Clone(s.Workflows)
	for i := range s.Workflows {
		w := &s.Workflows[i]
		w.Phases = slices.Clone(w.Phases)
		w.PhaseStats = slices.Clone(w.PhaseStats)
		w.Agents = slices.Clone(w.Agents)
		for j := range w.Agents {
			w.Agents[j].LatestTool = clonePtr(w.Agents[j].LatestTool)
		}
	}
	s.Loop = clonePtr(s.Loop)
	s.Goal = clonePtr(s.Goal)
	if s.Plan != nil {
		s.Plan = clonePtr(s.Plan)
		s.Plan.Items = slices.Clone(s.Plan.Items)
	}
	s.Ports = slices.Clone(s.Ports)
	s.TurnErrorResetsAt = clonePtr(s.TurnErrorResetsAt)
	if s.ModelFallback != nil {
		s.ModelFallback = clonePtr(s.ModelFallback)
		s.ModelFallback.RecoveryReset = clonePtr(s.ModelFallback.RecoveryReset)
	}
	s.ModelRestore = clonePtr(s.ModelRestore)
	if s.Work != nil {
		s.Work = new(closeout.CloneWorkState(*s.Work))
	}
	s.ActivityAt = clonePtr(s.ActivityAt)
	s.StartErrorArgs = maps.Clone(s.StartErrorArgs)
	s.Todo = clonePtr(s.Todo)
	s.Dispatched = slices.Clone(s.Dispatched)
	s.AlsoOpenIn = slices.Clone(s.AlsoOpenIn)
	s.Hierarchy = cloneHierarchy(s.Hierarchy)
	return s
}

func cloneSessions(in []proto.Session) []proto.Session {
	if in == nil {
		return nil
	}
	out := make([]proto.Session, len(in))
	for i, s := range in {
		out[i] = cloneSession(s)
	}
	return out
}
