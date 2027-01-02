package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Live model/effort switching orchestration for running Antigravity CLI
// terminal sessions (#14870). The root entry owns the session write slot, the
// Node state reads and the terminal adapter; this file owns the validation,
// ordering and screen rules.

// SwitchOrchPendingModel is the alias shape of a model override waiting for
// the transcript to settle.
type SwitchOrchPendingModel = switchOrchPendingModel

type switchOrchPendingModel struct {
	Model string
	From  string
	At    time.Time
}

// SwitchOrchMode is the alias shape of the agy-relevant fields of the node's
// session mode record; other mode fields stay in the root.
type SwitchOrchMode = switchOrchMode

type switchOrchMode struct {
	Mode        string
	Effort      string
	EffortAt    time.Time
	EffortModel string
	Model       *SwitchOrchPendingModel
	// ClearAwaited reports that the root must drop the mode's awaited marker
	// after a non-empty model switch.
	ClearAwaited bool
}

// SwitchRejectionKind names a root-bound refusal the switch rules decide.
type SwitchRejectionKind = string

const (
	SwitchRejectNoPane           SwitchRejectionKind = "no_pane"
	SwitchRejectBusy             SwitchRejectionKind = "busy"
	SwitchRejectDraft            SwitchRejectionKind = "draft"
	SwitchRejectModesUnsupported SwitchRejectionKind = "modes_unsupported"
)

// SwitchRejection is a refusal whose user-facing error and code the root builds
// in its own execution layer.
type SwitchRejection = switchRejectionDTO

type switchRejectionDTO struct {
	Kind    SwitchRejectionKind
	Code    string
	Message string
}

func (r *switchRejectionDTO) Error() string { return r.Message }

func reject(kind SwitchRejectionKind, message string) error {
	return &SwitchRejection{Kind: kind, Message: message}
}

// SwitchRequest is the validated switch request for one session.
type SwitchRequest = switchRequestDTO

type switchRequestDTO struct {
	ID     string
	Model  string
	Mode   string
	Effort string
}

type switchRPCParams struct {
	Model          string                    `json:"model"`
	PermissionMode string                    `json:"permission_mode"`
	Effort         string                    `json:"effort"`
	Orchestrator   *proto.OrchestratorConfig `json:"orchestrator"`
}

// PrepareSwitch parses and validates a session.modes request for an agy pane
// whose permission mode is mode. It does not touch Node state or the terminal.
func PrepareSwitch(raw json.RawMessage, mode string) (SwitchRequest, error) {
	var p switchRPCParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return SwitchRequest{}, err
	}
	if err := p.Orchestrator.Validate(); err != nil {
		return SwitchRequest{}, &SwitchRejection{Code: "invalid_orchestrator_model", Message: err.Error()}
	}
	if !p.Orchestrator.Empty() {
		return SwitchRequest{}, &SwitchRejection{Code: "orchestrator_override_unsupported", Message: "Live Antigravity terminal sessions do not support per-session Orchestrator Planner/Executor changes; configure defaults in Antigravity Settings (~/.gemini/antigravity-cli/settings.json) or start a new terminal session"}
	}
	req := SwitchRequest{
		Model:  strings.TrimSpace(p.Model),
		Mode:   strings.TrimSpace(p.PermissionMode),
		Effort: strings.TrimSpace(p.Effort),
	}
	if req.Mode != "" && (req.Mode != proto.ModeDefault && req.Mode != proto.ModePlan || mode == proto.ModeBypass) {
		return SwitchRequest{}, reject(SwitchRejectModesUnsupported, "permission mode is not supported")
	}
	if req.Model != "" {
		if _, err := ModelCommand(req.Model); err != nil {
			return SwitchRequest{}, err
		}
	}
	if req.Effort != "" {
		if _, err := EffortCommand(req.Effort); err != nil {
			return SwitchRequest{}, err
		}
	}
	return req, nil
}

// SwitchFacts are the node/terminal results the switch rules need. The root
// gathers every value outside the owner locks; this struct carries no callback.
type SwitchFacts = switchFactsDTO

type switchFactsDTO struct {
	AgentID    string
	Live       host.Agent
	LiveOK     bool
	WorkRecent bool

	// State and settings.
	StateLauncher string
	StateModel    string
	ShownModel    string
	PrevEffort    string

	// Transcript resolution.
	RuntimeModel    string
	HasRuntimeModel bool
	TranscriptModel string

	// Observed catalog row sets.
	Catalog CatalogRows

	// First visible screen read before planning.
	Screen string
}

// SwitchLiveAllowed applies the live-pane guards after the root has taken the
// session write slot and re-fetched the agent row.
func SwitchLiveAllowed(req SwitchRequest, f SwitchFacts) error {
	if !f.LiveOK || f.Live.Agent != f.AgentID || f.Live.PaneID == "" ||
		f.Live.AgentStatus == proto.StatusOffline || f.Live.AgentStatus == proto.StatusInterrupted {
		return reject(SwitchRejectNoPane, "no live Antigravity pane")
	}
	if f.Live.AgentStatus == proto.StatusWorking || f.Live.AgentStatus == proto.StatusBlocked || f.WorkRecent {
		return reject(SwitchRejectBusy, "agent is busy")
	}
	return nil
}

// SwitchPlan is the ordered command sequence and the record writes it commits.
type SwitchPlan = switchPlanDTO

type switchPlanDTO struct {
	Request SwitchRequest

	// Before screen and resolved model identity.
	Before        string
	Launcher      string
	CurModel      string
	FromModel     string
	Reconciled    string
	VariantModel  string
	VariantEffort string

	Steps []SwitchStep

	// Mode is the permission mode to cycle after the model/effort steps.
	Mode string

	// Catalog rows for effort reconciliation.
	Catalog CatalogRows
}

// SwitchStep is one slash command confirmed by newly printed screen lines.
type SwitchStep = switchStepDTO

type switchStepDTO struct {
	Kind    SwitchStepKind
	Value   string
	Command string
}

// SwitchStepKind identifies which outcome rule confirms a step.
type SwitchStepKind = int

const (
	SwitchStepModel SwitchStepKind = iota
	SwitchStepEffort
)

// SwitchChangeKind identifies a record write the root commits.
type SwitchChangeKind = int

const (
	SwitchChangeNote SwitchChangeKind = iota
	SwitchChangeMode
	SwitchChangeNotify
)

// SwitchChange is one root-side commit emitted as a step completes.
type SwitchChange = switchChangeDTO

type switchChangeDTO struct {
	Kind SwitchChangeKind

	ID          string
	Model       string
	From        string
	EffortModel string
	Effort      string
	SetEffort   bool
	Mode        string
}

// PlanSwitch validates the current screen and catalog, then builds the command
// plan without touching the terminal.
func PlanSwitch(req SwitchRequest, f SwitchFacts) (SwitchPlan, error) {
	if req.Model == "" && req.Effort == "" && req.Mode == "" {
		return SwitchPlan{}, nil
	}
	if HasDraft(f.Screen) && PaneModeHint(f.Screen) == "" {
		return SwitchPlan{}, reject(SwitchRejectDraft, "unsent draft")
	}

	launcher := f.StateLauncher
	fromTranscript := TranscriptModel(f.RuntimeModel, f.HasRuntimeModel, f.TranscriptModel)
	curModel := firstNonEmpty(f.ShownModel, f.StateModel)
	targetModel := firstNonEmpty(req.Model, curModel)

	if req.Effort != "" && targetModel != "" {
		if entry, found := CatalogFor(f.Catalog, targetModel); found {
			if len(entry.Efforts) == 0 {
				return SwitchPlan{}, fmt.Errorf("Antigravity model %q does not support reasoning effort", targetModel)
			}
			if !slices.Contains(entry.Efforts, req.Effort) {
				return SwitchPlan{}, fmt.Errorf("Antigravity model %q does not support effort %q (available: %s)", targetModel, req.Effort, strings.Join(entry.Efforts, ", "))
			}
		}
	}

	plan := SwitchPlan{
		Request:   req,
		Before:    f.Screen,
		Launcher:  launcher,
		CurModel:  curModel,
		FromModel: fromTranscript,
		Catalog:   f.Catalog,
		Mode:      req.Mode,
	}

	if req.Model != "" {
		cmd, err := ModelCommand(req.Model)
		if err != nil {
			return SwitchPlan{}, err
		}
		plan.Steps = append(plan.Steps, SwitchStep{Kind: SwitchStepModel, Value: req.Model, Command: cmd})
		plan.Reconciled = ReconcileEffort(f.Catalog, req.Model, f.PrevEffort)
		if req.Effort != "" && ModelEffort(req.Model) == req.Effort {
			// The suffix already selects the tier; no separate effort command.
			req.Effort = ""
		}
	}
	if req.Effort != "" {
		cmd, err := EffortCommand(req.Effort)
		if err != nil {
			return SwitchPlan{}, err
		}
		plan.Steps = append(plan.Steps, SwitchStep{Kind: SwitchStepEffort, Value: req.Effort, Command: cmd})
	}
	return plan, nil
}

// Terminal is the minimal terminal capability the switch loop needs.
type Terminal interface {
	Prompt(ctx context.Context, pane, cmd string) error
	Read(ctx context.Context, pane, source string, lines int) (string, error)
	Keys(ctx context.Context, pane, keys string) error
}

// RunSwitch executes the plan and yields record changes in completion order.
// A change with SwitchChangeNotify is emitted at the historical notification
// points; the root owns session notification timing.
func RunSwitch(ctx context.Context, term Terminal, pane string, plan SwitchPlan, interval time.Duration) iter.Seq2[SwitchChange, error] {
	return func(yield func(SwitchChange, error) bool) {
		screenNow := plan.Before
		modelRan := false

		for _, step := range plan.Steps {
			var err error
			screenNow, err = RunCommand(ctx, term, pane, step.Command, screenNow, func(delta string) error {
				if step.Kind == SwitchStepModel {
					return ModelOutcome(delta, step.Value)
				}
				return EffortOutcome(delta, step.Value)
			}, interval)
			if err != nil {
				if step.Kind == SwitchStepEffort && modelRan {
					if !yield(SwitchChange{Kind: SwitchChangeNotify}, nil) {
						return
					}
				}
				yield(SwitchChange{}, err)
				return
			}

			switch step.Kind {
			case SwitchStepModel:
				modelRan = true
				if !yield(SwitchChange{
					Kind:        SwitchChangeNote,
					ID:          plan.Request.ID,
					Model:       step.Value,
					From:        plan.FromModel,
					EffortModel: step.Value,
					Effort:      plan.Reconciled,
					SetEffort:   true,
				}, nil) {
					return
				}
			case SwitchStepEffort:
				active := firstNonEmpty(plan.Request.Model, plan.CurModel)
				nextModel, effortModel := "", active
				if active != "" {
					if variant, _ := RuntimeModelEffort(plan.Catalog, active, step.Value); variant != active {
						nextModel = variant
						effortModel = variant
					}
				}
				plan.VariantModel = nextModel
				plan.VariantEffort = effortModel
				if !yield(SwitchChange{
					Kind:        SwitchChangeNote,
					ID:          plan.Request.ID,
					Model:       nextModel,
					From:        plan.FromModel,
					EffortModel: effortModel,
					Effort:      step.Value,
					SetEffort:   true,
				}, nil) {
					return
				}
			}
		}

		// Past the model/effort block the sessions are announced once, after all
		// that was recorded, also when the permission mode fails.
		var err error
		if plan.Mode != "" {
			if err = SetPermissionMode(ctx, term, pane, plan.Mode, interval); err == nil &&
				!yield(SwitchChange{Kind: SwitchChangeMode, ID: plan.Request.ID, Mode: plan.Mode}, nil) {
				return
			}
		}
		if yield(SwitchChange{Kind: SwitchChangeNotify}, nil) && err != nil {
			yield(SwitchChange{}, err)
		}
	}
}

// RuntimeModelEffort resolves the concrete suffixed variant of model, and the
// effort still to be sent beside it, from catalog rows.
func RuntimeModelEffort(rows CatalogRows, model, effort string) (string, string) {
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" {
		return model, effort
	}
	if models := rows.Models(); len(models) > 0 {
		match := proto.ResolveCatalogModelEffort(models, model, effort, proto.CatalogResolveOptions{AllowDefaultEffort: true})
		if match.Matched {
			return match.ConcreteModel, match.WireEffort
		}
	} else if resolved, ok := proto.ResolveEffortVariantModel(model, effort); ok {
		return resolved, ""
	}
	return model, effort
}

const (
	// switchOrchModeKeys is how many shift+tab presses one change of mode takes at most.
	switchOrchModeKeys = 5
	// switchOrchModeUnseen is how many looks one change of mode spends on a prompt line its last key has not
	// changed yet: 16 s at the node's 200 ms, as long as Claude Code's terminal gets (modelpool's tuiModeUnseen).
	switchOrchModeUnseen = 80
)

// RunCommand types an agy slash command and polls the pane until check accepts
// the newly printed transcript, the picker opens, or the command is refused.
func RunCommand(ctx context.Context, term Terminal, pane, cmd, before string, check func(delta string) error, interval time.Duration) (string, error) {
	if err := term.Prompt(ctx, pane, cmd); err != nil {
		return before, err
	}
	last := before
	var lastErr error
	for range 15 {
		if ctx.Err() != nil {
			return last, ctx.Err()
		}
		if !sleep(ctx, interval) {
			return last, ctx.Err()
		}
		s, err := term.Read(ctx, pane, "visible", 60)
		if err != nil {
			if ctx.Err() != nil {
				return last, ctx.Err()
			}
			continue
		}
		last = s
		if PickerOpen(s) {
			_ = term.Keys(ctx, pane, "escape")
			return s, fmt.Errorf("Antigravity CLI opened an interactive picker instead of applying %q; cancelled", cmd)
		}
		err = check(ScreenDelta(before, s))
		if err == nil {
			return s, nil
		}
		lastErr = err
		var unconfirmed switchUnconfirmed
		if !errors.As(err, &unconfirmed) {
			return s, err
		}
	}
	if lastErr != nil {
		return last, lastErr
	}
	return last, check(ScreenDelta(before, last))
}

func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		d = 200 * time.Millisecond
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// PaneModeHint reads the cycle-mode hint from the composer box unless a start
// notice or chooser screen is showing.
func PaneModeHint(text string) string {
	if panebind.StartNotice(text) || screen.Choosing(text) {
		return ""
	}
	return PanePermissionMode(text)
}

// SetPermissionMode cycles the composer's permission mode until the screen
// shows the wanted mode or the keys run out. A key goes in only once the effect
// of the one before it was seen: a screen that did not change is no reason to
// press again.
func SetPermissionMode(ctx context.Context, term Terminal, pane, want string, interval time.Duration) error {
	before, unseen := "", switchOrchModeUnseen
	for keys := 0; ; {
		text, err := term.Read(ctx, pane, "visible", 60)
		if err != nil {
			return err
		}
		current := PaneModeHint(text)
		if current == want {
			return nil
		}
		if current == "" {
			break
		}
		// The prompt line and not the mode: several modes read as "other".
		if prompt := composerPromptLine(text); keys == 0 || prompt != before {
			if keys == switchOrchModeKeys {
				break
			}
			if err := term.Keys(ctx, pane, "shift+tab"); err != nil {
				return err
			}
			before = prompt
			keys++
		} else if unseen--; unseen < 0 {
			break
		}
		if !sleep(ctx, interval) {
			return ctx.Err()
		}
	}
	return NewSwitchUnconfirmed("permission mode", want)
}

// ReconcileEffort computes the effective effort after switching to model: a
// suffixed variant selects its own tier; an unsuffixed model keeps the previous
// effort only if supported.
func ReconcileEffort(rows CatalogRows, model, prevEffort string) string {
	if proto.IsOrchestratorModelID(model) {
		return ""
	}
	if e := ModelEffort(model); e != "" {
		return e
	}
	entry, found := CatalogFor(rows, model)
	if found {
		if len(entry.Efforts) == 0 {
			return ""
		}
		if entry.DefaultEffort != "" {
			return entry.DefaultEffort
		}
	}
	if prevEffort != "" && (!found || slices.Contains(entry.Efforts, prevEffort)) {
		return prevEffort
	}
	return ""
}

// HasLivePane reports whether any non-terminal agy agent row exists.
func HasLivePane(agents []host.Agent, agentID string) bool {
	for _, a := range agents {
		if a.Agent == agentID && a.PaneID != "" && a.AgentStatus != proto.StatusOffline && a.AgentStatus != proto.StatusInterrupted {
			return true
		}
	}
	return false
}

// TranscriptModel resolves the model agy is writing: a runtime row for the
// conversation, else the parsed transcript metadata.
func TranscriptModel(runtimeModel string, hasRuntime bool, transcriptModel string) string {
	if hasRuntime && runtimeModel != "" {
		return runtimeModel
	}
	return transcriptModel
}

// NoteSwitch records a model/effort switch in the mode record.
func SwitchOrchNoteSwitch(m *SwitchOrchMode, model, from, effortModel, effort string, setEffort bool, now time.Time, ttl time.Duration) {
	if model != "" {
		m.Model = &SwitchOrchPendingModel{Model: model, From: from, At: now}
		m.ClearAwaited = true
	} else if m.Model != nil && (m.Model.From != from || time.Since(m.Model.At) > ttl) {
		m.Model = nil
	}
	if setEffort {
		if effort == "" {
			m.Effort, m.EffortAt, m.EffortModel = "", time.Time{}, ""
		} else {
			m.Effort, m.EffortAt, m.EffortModel = effort, now, strings.TrimSpace(proto.TrimModelWindow(effortModel))
		}
	}
}

// ShownEffort reports the live effort override still valid for the active
// model and transcript.
func SwitchOrchShownEffort(m SwitchOrchMode, activeModel, fromTranscript string, ttl time.Duration) string {
	if m.Effort == "" || time.Since(m.EffortAt) > ttl {
		return ""
	}
	if m.EffortModel != "" {
		if activeModel == "" || SameModel(activeModel, m.EffortModel) {
			return m.Effort
		}
		return ""
	}
	if m.Model == nil || fromTranscript == m.Model.From || SameModel(fromTranscript, m.Model.Model) {
		return m.Effort
	}
	return ""
}

// PaneControls populates live model, effort and permission controls on a
// terminal agy row.
func PaneControls(s *proto.Session, f PaneControlFacts) {
	if s == nil {
		return
	}
	fromTranscript := s.Model
	s.Model = f.ShownModel
	stModel := f.StateModel
	activeModel := firstNonEmpty(s.Model, stModel)
	s.PermissionMode = firstNonEmpty(f.Mode.Mode, s.PermissionMode)
	// terminalModesRow pre-populates s.Effort using Claude's unconditional mode rule; recompute it for agy panes
	// so expired overrides and TUI model switches cannot leak stale effort values.
	s.Effort = ""
	if f.HasMode {
		s.Effort = SwitchOrchShownEffort(f.Mode, activeModel, fromTranscript, f.PendingTTL)
	}
	if s.Effort == "" {
		if e := ModelEffort(activeModel); e != "" {
			s.Effort = e
		}
	}

	if s.Capabilities == nil || !s.Capabilities.Send {
		return
	}
	s.Capabilities.Model = proto.Bool(true)
	s.Capabilities.Modes = proto.CanModes(s.PermissionMode != proto.ModeBypass)
	s.Capabilities.PermissionModes = 0
	if *s.Capabilities.Modes {
		s.Capabilities.PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan)
	}

	if entry, ok := CatalogFor(f.Catalog, activeModel); ok && len(entry.Efforts) > 0 {
		s.Efforts = entry.Efforts
		if s.Effort == "" && entry.DefaultEffort != "" {
			s.Effort = entry.DefaultEffort
		}
	}
}

// PaneControlFacts are the values PaneControls reads.
type PaneControlFacts = paneControlFactsDTO

type paneControlFactsDTO struct {
	ShownModel string
	StateModel string
	Mode       SwitchOrchMode
	HasMode    bool
	PendingTTL time.Duration
	Catalog    CatalogRows
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
