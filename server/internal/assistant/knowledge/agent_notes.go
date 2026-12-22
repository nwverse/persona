package knowledge

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func (c *Component) AppendAgentNotes(ctx context.Context, m assistantwire.Device, cwd, project string, named []string, budget int, lookup time.Duration, prompt string) string {
	var repo proto.RepositoryIdentity
	if cwd != "" {
		probe, cancel := context.WithTimeout(ctx, lookup)
		if err := c.host.Call(probe, m.ID, proto.MethodGitStatus, proto.GitIdentityParams{Cwd: cwd, IdentityOnly: true}, &repo); err != nil || !repo.IsRepo {
			repo.Origin = ""
		}
		cancel()
	}
	full, index, omitted := kb.AgentNotesForDispatch(ctx, c.Dir(), repo.Origin, cwd, m.Home, m.HomeReal, project, named, budget)
	if len(full)+len(index) == 0 {
		return prompt
	}
	return agentprompt.AppendSection(prompt, prompts.RenderAgentNotesDispatch(prompts.AgentNotesDispatch{
		Lang: string(c.host.Lang(ctx)), Full: full, Index: index, Omitted: omitted,
	}))
}

func (c *Component) AgentKnowledgeCall(ctx context.Context, name string, args json.RawMessage, typed, backgroundOn bool) proto.ToolResult {
	return c.agentKnowledgeCall(ctx, name, args, typed, backgroundOn, nil)
}

// AgentKnowledgeCallScoped is the worker_recall adapter. The caller supplies
// only the manager-verified task coordinates. The old search/read wire shape
// remains unchanged for compatibility.
func (c *Component) AgentKnowledgeCallScoped(ctx context.Context, name string, args json.RawMessage, typed, backgroundOn bool, scope *kb.AgentNotesRecallScope) proto.ToolResult {
	return c.agentKnowledgeCall(ctx, name, args, typed, backgroundOn, scope)
}

// AgentKnowledgeCallForWorker resolves repository identity inside the same
// read-only adapter used by dispatch, then applies the task project boundary.
func (c *Component) AgentKnowledgeCallForWorker(ctx context.Context, m assistantwire.Device, cwd, project string, name string, args json.RawMessage, typed, backgroundOn bool) proto.ToolResult {
	repoOrigin := ""
	if cwd != "" {
		probe, cancel := context.WithTimeout(ctx, time.Second)
		var repo proto.RepositoryIdentity
		if err := c.host.Call(probe, m.ID, proto.MethodGitStatus, proto.GitIdentityParams{Cwd: cwd, IdentityOnly: true}, &repo); err == nil && repo.IsRepo {
			repoOrigin = repo.Origin
		}
		cancel()
	}
	scope := kb.NewAgentNotesRecallScope(project, repoOrigin, cwd, m.Home, m.HomeReal)
	return c.AgentKnowledgeCallScoped(ctx, name, args, typed, backgroundOn, &scope)
}

func (c *Component) agentKnowledgeCall(ctx context.Context, name string, args json.RawMessage, typed, backgroundOn bool, scope *kb.AgentNotesRecallScope) proto.ToolResult {
	if name == assistantwire.KBAgentSearch {
		var a struct {
			Query string `json:"query"`
			Scope string `json:"scope"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return proto.TextResult("invalid knowledge search arguments", true)
		}
		var paths []string
		var truncated bool
		var err error
		if scope != nil {
			paths, truncated, err = kb.SearchAgentNotesForRecall(ctx, c.Dir(), a.Query, *scope)
		} else {
			paths, truncated, err = kb.SearchAgentNotes(ctx, c.Dir(), a.Scope, a.Query)
		}
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		type match struct {
			Path      string     `json:"path"`
			Kind      string     `json:"kind"`
			Text      string     `json:"text,omitempty"`
			UpdatedAt *time.Time `json:"updated_at,omitempty"`
			Note      string     `json:"note,omitempty"`
		}
		result := struct {
			Paths           []string                        `json:"paths"`
			Truncated       bool                            `json:"truncated"`
			Results         *[]match                        `json:"results,omitempty"`
			SemanticResults []assistantwire.KBSemanticMatch `json:"semantic_results,omitempty"`
		}{Paths: paths, Truncated: truncated}
		if typed {
			rows := make([]match, 0, len(paths))
			for _, path := range paths {
				rows = append(rows, match{Path: path, Kind: "rule"})
			}
			if backgroundOn {
				background, limited := kb.SearchAgentBackground(ctx, c.Dir(), a.Scope, a.Query)
				result.Truncated = result.Truncated || limited
				note := prompts.RenderAgentBackgroundNotice(string(c.host.Lang(ctx)))
				for _, entry := range background {
					rows = append(rows, match{Path: entry.Path, Kind: "background", Text: entry.Text, UpdatedAt: &entry.UpdatedAt, Note: note})
				}
			}
			result.Results = &rows
		}
		result.SemanticResults = c.recallSearch(ctx, a.Query, 20, true, func(ref string) bool {
			if a.Scope != "" && !strings.HasPrefix(ref, a.Scope+"/") {
				return false
			}
			if scope != nil && !kb.AgentNoteVisibleForRecall(c.Dir(), ref, *scope) {
				return false
			}
			if _, err := kb.ReadAgentNote(c.Dir(), ref); err != nil {
				return false
			}
			e, err := c.Get(ctx)
			return err == nil && searchSourceNotSensitive(e, ref)
		})
		raw, err := json.Marshal(result)
		if err != nil {
			return proto.TextResult("knowledge search unavailable", true)
		}
		return proto.TextResult(string(raw), false)
	}
	var a struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return proto.TextResult("invalid knowledge read arguments", true)
	}
	if scope != nil && !kb.AgentNoteVisibleForRecall(c.Dir(), a.Path, *scope) {
		return proto.TextResult("knowledge note is outside the linked task", true)
	}
	note, err := kb.ReadAgentNote(c.Dir(), a.Path)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(note, false)
}
