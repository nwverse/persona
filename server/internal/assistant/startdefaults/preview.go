package startdefaults

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// PreviewRequest holds a decoded and validated POST /api/v1/assistant/start-defaults/preview request.
type PreviewRequest struct {
	machine          string
	role             string
	readonly         bool
	supervisor       string
	doneWhen         int
	origin           string
	guest            bool
	workload         string
	permission       string
	workMode         string
	direction        string
	project          string
	launcher         string
	model            string
	tier             string
	effort           string
	ultracode        *bool
	agyMode          *string
	rawStartDefaults json.RawMessage
}

func (r PreviewRequest) Machine() string          { return r.machine }
func (r PreviewRequest) Role() string             { return r.role }
func (r PreviewRequest) Readonly() bool           { return r.readonly }
func (r PreviewRequest) Supervisor() string       { return r.supervisor }
func (r PreviewRequest) DoneWhen() int            { return r.doneWhen }
func (r PreviewRequest) Origin() string           { return r.origin }
func (r PreviewRequest) Guest() bool              { return r.guest }
func (r PreviewRequest) Workload() string         { return r.workload }
func (r PreviewRequest) Permission() string       { return r.permission }
func (r PreviewRequest) WorkMode() string         { return r.workMode }
func (r PreviewRequest) Direction() string        { return r.direction }
func (r PreviewRequest) Project() string          { return r.project }
func (r PreviewRequest) Launcher() string         { return r.launcher }
func (r PreviewRequest) Model() string            { return r.model }
func (r PreviewRequest) Tier() string             { return r.tier }
func (r PreviewRequest) Effort() string           { return r.effort }
func (r PreviewRequest) Ultracode() *bool         { return r.ultracode }
func (r PreviewRequest) AgyMode() *string         { return r.agyMode }
func (r PreviewRequest) RawStartDefaults() []byte { return r.rawStartDefaults }
func (r PreviewRequest) HasStartDefaults() bool {
	return len(r.rawStartDefaults) > 0 && string(r.rawStartDefaults) != "null"
}

// DecodePreviewRequest decodes and validates the body of POST /api/v1/assistant/start-defaults/preview.
func DecodePreviewRequest(body io.Reader, allowedRoles, allowedSupervisors, allowedOrigins []string, inboxOrigin string) (PreviewRequest, error) {
	var in struct {
		Task struct {
			Machine    string `json:"machine"`
			Role       string `json:"role,omitempty"`
			Readonly   bool   `json:"readonly,omitempty"`
			Supervisor string `json:"supervisor,omitempty"`
			DoneWhen   int    `json:"done_when,omitempty"`
			Origin     string `json:"origin,omitempty"`
			Guest      bool   `json:"guest,omitempty"`
			Workload   string `json:"workload,omitempty"`
			Permission string `json:"permission,omitempty"`
			WorkMode   string `json:"work_mode,omitempty"`
			Direction  string `json:"direction,omitempty"`
			Project    string `json:"project,omitempty"`
		} `json:"task"`
		Caller struct {
			Launcher  string  `json:"launcher,omitempty"`
			Model     string  `json:"model,omitempty"`
			Tier      string  `json:"tier,omitempty"`
			Effort    string  `json:"effort,omitempty"`
			Ultracode *bool   `json:"ultracode,omitempty"`
			AgyMode   *string `json:"agy_mode,omitempty"`
		} `json:"caller"`
		StartDefaults json.RawMessage `json:"start_defaults,omitempty"`
	}
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return PreviewRequest{}, err
	}
	if strings.TrimSpace(in.Task.Machine) == "" {
		return PreviewRequest{}, i18n.ErrEnglish("assistant-start_defaults_preview.field_required", i18n.Args{"field": i18n.Verbatim("task.machine")})
	}
	if in.Task.Role != "" && !slices.Contains(allowedRoles, in.Task.Role) {
		return PreviewRequest{}, previewOneOf("task.role", allowedRoles)
	}
	if in.Task.Supervisor != "" && !slices.Contains(allowedSupervisors, in.Task.Supervisor) {
		return PreviewRequest{}, previewOneOf("task.supervisor", allowedSupervisors)
	}
	if in.Task.DoneWhen < 0 {
		return PreviewRequest{}, i18n.ErrEnglish("assistant-start_defaults_preview.field_nonnegative", i18n.Args{"field": i18n.Verbatim("task.done_when")})
	}
	origin := strings.TrimSpace(in.Task.Origin)
	if origin == "origin:"+inboxOrigin {
		origin = inboxOrigin
	}
	if origin != "" && !slices.Contains(allowedOrigins, origin) {
		return PreviewRequest{}, previewOneOf("task.origin", allowedOrigins)
	}
	workload := strings.ToLower(strings.TrimSpace(in.Task.Workload))
	allowedWorkloads := []string{"light", "standard", "heavy"}
	if workload != "" && !slices.Contains(allowedWorkloads, workload) {
		return PreviewRequest{}, previewOneOf("task.workload", allowedWorkloads)
	}
	permission := strings.TrimSpace(in.Task.Permission)
	if permission != "" && !slices.Contains(proto.PermissionModes, permission) {
		return PreviewRequest{}, previewOneOf("task.permission", proto.PermissionModes)
	}
	workMode := strings.TrimSpace(in.Task.WorkMode)
	allowedWorkModes := []string{"execute", "research", "coordinate"}
	if workMode != "" && !slices.Contains(allowedWorkModes, workMode) {
		return PreviewRequest{}, previewOneOf("task.work_mode", allowedWorkModes)
	}
	if in.Task.Direction != "" && !ValidMatcherID(in.Task.Direction) {
		return PreviewRequest{}, fmt.Errorf("task.direction must be 1 to %d valid identifier characters", MaxMatcherIDBytes)
	}
	if in.Task.Project != "" && !ValidMatcherID(in.Task.Project) {
		return PreviewRequest{}, fmt.Errorf("task.project must be 1 to %d valid identifier characters", MaxMatcherIDBytes)
	}
	var callerAgyMode *string
	if in.Caller.AgyMode != nil {
		v := strings.TrimSpace(*in.Caller.AgyMode)
		if !agentprompt.ValidAgyMode(v) {
			return PreviewRequest{}, previewOneOf("caller.agy_mode", agentprompt.AgyModes)
		}
		callerAgyMode = &v
	}
	role := in.Task.Role
	if role == "" {
		role = "worker"
	}
	return PreviewRequest{
		machine: in.Task.Machine, role: role, readonly: in.Task.Readonly,
		supervisor: in.Task.Supervisor, doneWhen: in.Task.DoneWhen,
		origin: origin, guest: in.Task.Guest, workload: workload,
		permission: permission, workMode: workMode,
		direction: in.Task.Direction, project: in.Task.Project,
		launcher: in.Caller.Launcher, model: in.Caller.Model, tier: in.Caller.Tier,
		effort: in.Caller.Effort, ultracode: in.Caller.Ultracode, agyMode: callerAgyMode,
		rawStartDefaults: in.StartDefaults,
	}, nil
}

func previewOneOf(field string, values []string) error {
	return i18n.ErrEnglish("assistant-start_defaults_preview.field_one_of", i18n.Args{
		"field": i18n.Verbatim(field), "values": i18n.Verbatim(strings.Join(values, ", ")),
	})
}

// PreviewErrorStatus separates deterministic resolve/fit refusals from operational read failures.
func PreviewErrorStatus(err error) int {
	var re *rpc.Error
	if errors.As(err, &re) {
		return http.StatusBadRequest
	}
	var lr *assistantwire.LaunchRefusalError
	if errors.As(err, &lr) {
		return http.StatusBadRequest
	}
	var msg *i18n.Message
	if errors.As(err, &msg) {
		if strings.HasPrefix(msg.Key, "external-adapter.") || strings.HasPrefix(msg.Key, "assistant-execution.launch_") {
			return http.StatusBadRequest
		}
		switch msg.Key {
		case "assistant-model_profiles.err_active_profile_missing",
			"assistant-model_profiles.err_no_active_profile",
			"assistant-model_profiles.err_tier_not_found",
			"assistant-models.err_model_invalid",
			"assistant-models.err_not_launcher",
			"assistant-models.err_api_as_launcher",
			"assistant-tasks.launcher_not_on_machine",
			"assistant-tasks.launcher_kind_missing":
			return http.StatusBadRequest
		}
	}
	return http.StatusInternalServerError
}

// PreviewEffortVocab returns the effort levels accepted from a caller on agent.
func PreviewEffortVocab(agent string, providerVocab func(string) []string) []string {
	if agent != "" {
		return providerVocab(agent)
	}
	return slices.DeleteFunc(slices.Clone(proto.EffortWords), func(e string) bool {
		return !slices.Contains(proto.EffortLevels, e) && !slices.Contains(proto.CodexEffortLevels, e)
	})
}

// ApplyPreviewMatchedFields populates matched rule details, caller overrides, and agent-gated extras in out.
func ApplyPreviewMatchedFields(
	out map[string]any,
	ruleIndex int,
	appliesWhen any,
	planFirst bool,
	agent string,
	dEffort string,
	dUltracode *bool,
	effAgyMode, agyIgnored string,
	callerEffort string,
	tierEffort bool,
	callerUltracode *bool,
	callerAgyMode *string,
	callerNamedLaunch, hasPresets bool,
	usableRows []map[string]any,
	skippedRows []map[string]any,
	sampled string,
) {
	out["rule_index"] = ruleIndex
	out["applies_when"] = appliesWhen
	if planFirst {
		out["plan_first"] = true
	}
	var callerWins []string
	if dEffort != "" && agent == "claude" && (strings.TrimSpace(callerEffort) != "" || tierEffort) {
		callerWins = append(callerWins, "effort")
	}
	if dUltracode != nil && *dUltracode && agent == "claude" && callerUltracode != nil {
		callerWins = append(callerWins, "ultracode")
	}
	if effAgyMode != "" && callerAgyMode != nil {
		callerWins = append(callerWins, "agy_mode")
	}
	if callerNamedLaunch && hasPresets {
		out["preset_blocked_by_caller"] = true
	}
	if usableRows != nil {
		out["usable"] = usableRows
		if len(skippedRows) > 0 {
			out["passed_over"] = skippedRows
		}
		if sampled != "" {
			out["sample"] = sampled
			out["sample_agent"] = agent
		}
	}
	if agent == "claude" {
		if dEffort != "" {
			out["effort"] = dEffort
		}
		if dUltracode != nil && *dUltracode {
			out["ultracode"] = true
		}
	}
	if effAgyMode != "" {
		out["agy_mode"] = effAgyMode
	} else if agyIgnored != "" {
		out["agy_mode_ignored_reason"] = agyIgnored
	}
	if len(callerWins) > 0 {
		out["caller_wins"] = callerWins
	}
}

// ServeGet writes the active start-defaults policy (or an empty policy when none is set).
func ServeGet(w http.ResponseWriter, r *http.Request, active func(context.Context) any) {
	apierr.WriteJSON(w, map[string]any{"start_defaults": active(r.Context())})
}

// ServePut validates role, extension identity, and JSON body for PUT /api/v1/assistant/start-defaults, then delegates
// policy validation and persistence to save.
func ServePut(
	w http.ResponseWriter,
	r *http.Request,
	roleFull, roleExtension, extensionHeader string,
	save func(ctx context.Context, raw []byte, fromExtension bool, ext string, now time.Time) (any, int, error),
) {
	role := r.Header.Get(assistantwire.RoleHeader)
	if role != "" && role != roleFull && role != roleExtension {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change the start defaults"))
		return
	}
	var in struct {
		StartDefaults json.RawMessage `json:"start_defaults"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, BodyLimit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if len(in.StartDefaults) == 0 || string(in.StartDefaults) == "null" {
		apierr.Write(w, http.StatusBadRequest, errors.New("the body must name start_defaults"))
		return
	}
	fromExtension := role == roleExtension
	ext := strings.TrimSpace(r.Header.Get(extensionHeader))
	if fromExtension && ext == "" {
		apierr.Write(w, http.StatusForbidden, errors.New("the extension of this request is unknown"))
		return
	}
	saved, status, err := save(r.Context(), in.StartDefaults, fromExtension, ext, time.Now().UTC())
	if err != nil {
		apierr.Write(w, status, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"start_defaults": saved})
}

// ServePreview handles POST /api/v1/assistant/start-defaults/preview by decoding and validating the request and
// delegating policy evaluation to run.
func ServePreview(
	w http.ResponseWriter,
	r *http.Request,
	allowedRoles, allowedSupervisors, allowedOrigins []string,
	inboxOrigin string,
	run func(ctx context.Context, req PreviewRequest) (map[string]any, int, error),
) {
	req, err := DecodePreviewRequest(http.MaxBytesReader(w, r.Body, BodyLimit), allowedRoles, allowedSupervisors, allowedOrigins, inboxOrigin)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	out, status, err := run(r.Context(), req)
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) {
			apierr.CallStatus(w, status, err)
		} else {
			apierr.Write(w, status, err)
		}
		return
	}
	apierr.WriteJSON(w, out)
}

// PreviewGoal populates goal / goal_by_default in out when goal is active.
func PreviewGoal(out map[string]any, dGoal string, matched bool, agent string, doneWhen int, refusedDefault func() bool) {
	goal, byDefault := GoalSource(dGoal, matched, agent, false, doneWhen)
	if byDefault && refusedDefault != nil && refusedDefault() {
		goal = false
	}
	if !goal {
		return
	}
	if byDefault {
		out["goal_by_default"] = true
	} else {
		out["goal"] = dGoal
	}
}

// CheckPreviewEffort validates rawEffort against the preview vocabulary for agent.
func CheckPreviewEffort(agent, rawEffort string, providerVocab func(string) []string) error {
	if rawEffort == "" {
		return nil
	}
	vocab := PreviewEffortVocab(agent, providerVocab)
	if slices.Contains(vocab, rawEffort) {
		return nil
	}
	return previewOneOf("caller.effort", vocab)
}

// BuildPreviewCandidateRows builds the usable and passed_over preview maps for the top priority group.
func BuildPreviewCandidateRows(
	nUsable int,
	usableAt func(int) (name string, priority, weight int, launcher, agent string),
	sampled, sampledAgent string,
	nSkipped int,
	skippedAt func(int) (name, reason string),
) (usableRows, skippedRows []map[string]any) {
	usableRows = make([]map[string]any, 0, nUsable)
	for i := range nUsable {
		name, prio, weight, launcher, rowAgent := usableAt(i)
		if name == sampled {
			rowAgent = sampledAgent
		}
		usableRows = append(usableRows, map[string]any{"name": name, "priority": prio, "weight": weight, "launcher": launcher, "agent": rowAgent})
	}
	for i := range nSkipped {
		name, reason := skippedAt(i)
		skippedRows = append(skippedRows, map[string]any{"name": name, "reason": reason})
	}
	return usableRows, skippedRows
}

// TopPriorityItems returns the subset of items belonging to the highest priority group.
func TopPriorityItems[T any](items []T, priority func(T) int) []T {
	priorities := make([]int, len(items))
	for i, it := range items {
		priorities[i] = priority(it)
	}
	idxs := TopPriorityIndices(priorities)
	if len(idxs) == 0 {
		return nil
	}
	group := make([]T, len(idxs))
	for i, idx := range idxs {
		group[i] = items[idx]
	}
	return group
}

// PickWeightedItem selects one item from the highest priority group using roll.
func PickWeightedItem[T any](roll func(int) int, items []T, priority, weight func(T) int) T {
	priorities, weights := make([]int, len(items)), make([]int, len(items))
	for i, it := range items {
		priorities[i], weights[i] = priority(it), weight(it)
	}
	if idx := PickWeightedIndex(roll, priorities, weights); idx >= 0 {
		return items[idx]
	}
	var zero T
	return zero
}

// JoinNamedReasons renders items as "name: reason; ..." in order.
func JoinNamedReasons[T any](items []T, pair func(T) (string, string)) string {
	parts := make([]string, 0, len(items))
	for _, it := range items {
		name, reason := pair(it)
		parts = append(parts, name+": "+reason)
	}
	return strings.Join(parts, "; ")
}
