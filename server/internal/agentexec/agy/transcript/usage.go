package transcript

import (
	"math"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyplan"
	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func firstPositive64(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func firstPositiveInt(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func clampInt64ToInt(v int64) int {
	if v <= 0 {
		return 0
	}
	if v > math.MaxInt {
		return math.MaxInt
	}
	return int(v)
}

func addSaturatingInt(a int, b int64) int {
	if b <= 0 {
		return a
	}
	if b > math.MaxInt-int64(a) {
		return math.MaxInt
	}
	return a + int(b)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func isBracketedModel(id string) bool {
	return strings.HasPrefix(id, "<") && strings.HasSuffix(id, ">")
}

// NormalizedModel trims and drops bracketed placeholder model ids.
func (s AgyStep) NormalizedModel() string {
	m := strings.TrimSpace(s.Model)
	if m == "" || isBracketedModel(m) {
		return ""
	}
	return m
}

// TokenUsage extracts per-request token counts and an optional context window.
// agy reports input_tokens exclusive of cache_read_tokens, matching proto.TokenUsage.Input.
func (s AgyStep) TokenUsage() (usage proto.TokenUsage, contextTokens int, contextWindow int, ok bool) {
	var u AgyStepUsage
	if s.Usage != nil {
		u = *s.Usage
	}
	in := firstPositive64(s.InputTokens, u.InputTokens)
	out := firstPositive64(s.OutputTokens, u.OutputTokens)
	cacheRead := firstPositive64(s.CacheReadTokens, s.CacheReadInputTokens, u.CacheReadTokens, u.CacheReadInputTokens)
	cacheWrite := firstPositive64(s.CacheWriteTokens, s.CacheCreationInputTokens, u.CacheWriteTokens, u.CacheCreationInputTokens)
	cacheWrite1h := firstPositive64(s.CacheWrite1hTokens, u.CacheWrite1hTokens)
	if cacheWrite1h > cacheWrite {
		cacheWrite = cacheWrite1h
	}
	contextWindow = firstPositiveInt(s.ContextWindow, s.ModelContextWindow, u.ContextWindow, u.ModelContextWindow)
	if in == 0 && out == 0 && cacheRead == 0 && cacheWrite == 0 {
		return proto.TokenUsage{}, 0, contextWindow, false
	}
	usage = proto.TokenUsage{
		Model:        s.NormalizedModel(),
		Input:        in,
		Output:       out,
		CacheRead:    cacheRead,
		CacheWrite:   cacheWrite,
		CacheWrite1h: cacheWrite1h,
	}
	contextTokens = clampInt64ToInt(in + cacheRead + cacheWrite)
	return usage, contextTokens, contextWindow, true
}

func (u *AgyTranscriptUsage) ObserveCheckpoint() {
	u.Compactions++
	u.ContextTokens = 0
	u.Compacted = true
	u.ContextStats.ResetCompacted()
}

func (u *AgyTranscriptUsage) ObserveContextStep(step AgyStep) {
	switch step.Type {
	case "SYSTEM_MESSAGE", "CORTEX_STEP_TYPE_SYSTEM_MESSAGE":
		u.ContextStats.SystemBytes += transcript.SampleContextBytes(step.Content)
	case "USER_INPUT", "PLANNER_RESPONSE":
		u.ContextStats.ConversationBytes += transcript.SampleContextBytes(step.Content) + transcript.SampleContextBytes(step.Thinking)
		for _, call := range step.ToolCalls {
			if call != nil {
				u.ContextStats.ToolsBytes += transcript.SampleContextBytes(call.Name) + transcript.SampleContextBytes(call.Args)
			}
		}
	case "GENERIC":
		u.ContextStats.ToolOutputBytes += transcript.SampleContextBytes(firstNonEmpty(step.Error, step.Content))
	}
}

func (u *AgyTranscriptUsage) ObservePlanner(step AgyStep) (proto.TokenUsage, bool) {
	model := step.NormalizedModel()
	if model != "" {
		if u.Model != "" && !strings.EqualFold(u.Model, model) {
			u.ContextWindow = 0
		}
		u.Model = model
	}
	usage, ctxTokens, win, ok := step.TokenUsage()
	if win > 0 {
		u.ContextWindow = win
	}
	if !ok {
		return proto.TokenUsage{}, false
	}
	u.HasUsage = true
	if ctxTokens > 0 {
		u.ContextTokens = ctxTokens
		u.Compacted = false
	}
	if usage.Output > 0 {
		u.OutputTokens = addSaturatingInt(u.OutputTokens, usage.Output)
	}
	return usage, true
}

// ExtractUsage summarizes session-level and per-step token usage without building items,
// keeping the first user text plus workspace/subagent metadata for Desktop rows.
func ExtractUsage(steps []AgyStep) AgyTranscriptUsage {
	var u AgyTranscriptUsage
	var pairing agyplan.StepPairing
	explicitCompact := false
	for _, step := range steps {
		if step.Type == "PLANNER_RESPONSE" && promptnotice.PlannerFailure(step.Status, step.Error, step.Content).Kind() != "" {
			pairing.ObserveType(step.Type)
			continue
		}
		u.ObserveContextStep(step)
		pairing.ObserveType(step.Type)
		switch step.Type {
		case "USER_INPUT":
			if step.Source == "" || step.Source == "USER_EXPLICIT" {
				if u.Cwd == "" {
					u.Cwd = agytext.WorkspaceCwd(step.Content)
				}
				text := cleanUserText(step.Content)
				explicitCompact = agytext.IsCompactCommand(text)
				if explicitCompact {
					break
				}
				u.LastInput = step.Key
				if !step.Steered {
					u.Turns++
				}
				if u.First == "" {
					u.First = text
				}
			}
		case "SYSTEM_MESSAGE", "CORTEX_STEP_TYPE_SYSTEM_MESSAGE":
			if u.Turns == 0 && (u.ParentID == "" || u.SystemPrompt == "") {
				parentID, prompt := agytext.SystemMessageMeta(step.Content)
				if u.ParentID == "" {
					u.ParentID = parentID
				}
				if u.SystemPrompt == "" {
					u.SystemPrompt = prompt
				}
			}
		case "CHECKPOINT":
			u.ObserveCheckpoint()
			u.Checkpoints = append(u.Checkpoints, AgyCheckpoint{Key: step.Key, AfterInput: u.LastInput, Explicit: explicitCompact})
			explicitCompact = false
		case "PLANNER_RESPONSE":
			u.ObservePlanner(step)
			if len(step.ToolCalls) > 0 {
				at, _ := time.Parse(time.RFC3339Nano, step.CreatedAt)
				pairing.StartPlanner(step.Seq, step.Index, len(step.ToolCalls))
				for k, call := range step.ToolCalls {
					if call != nil {
						pairing.Record(k, "c", call.Name, call.Args, at)
					}
				}
			}
		case "GENERIC":
			at, _ := time.Parse(time.RFC3339Nano, step.CreatedAt)
			pairing.Resolve(step.Seq, step.Index, "", step.Error, step.Status, firstNonEmpty(step.Error, agytext.ToolOutput(step.Content)), at)
		}
	}
	u.Plan = pairing.Plan()
	return u
}
