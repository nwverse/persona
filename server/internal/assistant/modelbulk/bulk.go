package modelbulk

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	maxBulkRequestBytes = 16 << 10
	maxBulkValueBytes   = 200
)

// Host is the minimal surface modelbulk needs from the assistant service.
type Host interface {
	LockModels() func()
	RequestCtxLang(ctx context.Context) i18n.Lang

	ModelProviderInfo(ctx context.Context, id assistantwire.ModelProviderID) (name string, isLauncher bool, defaultModel string, ok bool)
	CategoryPurposeIDs() []assistantwire.ModelPurposeID
	SubPurposeIDs() []assistantwire.ModelPurposeID
	PurposeSnapshot(ctx context.Context, id assistantwire.ModelPurposeID) (
		name string,
		parent assistantwire.ModelPurposeID,
		editable bool,
		hasOverride bool,
		effective assistantwire.ModelBindingSummary,
		override assistantwire.ModelBindingSummary,
		err error,
	)
	ValidatePurposeTarget(ctx context.Context, id assistantwire.ModelPurposeID, provider assistantwire.ModelProviderID, model, effort string) (assistantwire.ModelBulkSkipCode, string, error)

	ActiveProfileTiers(ctx context.Context) (profileID assistantwire.ModelProfileID, profileName string, tiers []assistantwire.ModelBulkTierSnapshot, hasActive bool, err error)
	ValidateTierTarget(ctx context.Context, tier assistantwire.ModelTierName, launcher, model, effort string) (assistantwire.ModelBulkSkipCode, string, error)

	ListConversationPicks(ctx context.Context) ([]assistantwire.ModelConversationPickOverride, error)
	ListRoutineOverrides(ctx context.Context) ([]assistantwire.ModelRoutineOverride, error)

	ApplyBulkChanges(
		ctx context.Context,
		actorKind, actorName string,
		purposes []assistantwire.ModelBulkPurposeWrite,
		profileID assistantwire.ModelProfileID,
		tiers []assistantwire.ModelBulkTierWrite,
	) (assistantwire.ModelRollbackID, error)
	ClearConversationPicks(ctx context.Context, picks []assistantwire.ModelConversationPickOverride) error
	ClearRoutineOverrides(ctx context.Context, routines []assistantwire.ModelRoutineOverride) error
	NotifyModelConfigChanged(ctx context.Context, publishSnapshot bool)
}

// Component owns bulk model switching and override reset HTTP orchestration.
type Component struct {
	host   Host
	kernel *seam.Kernel
}

// New builds a bulk model switch Component backed by h. A nil h is a defect.
func New(h Host) *Component {
	if h == nil {
		defect.Raise("modelbulk.New", "host is nil")
	}
	return &Component{host: h}
}

func (c *Component) routes() {
	full := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !c.full(r) {
				apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_bulk.err_role"))
				return
			}
			fn(w, r)
		}
	}
	c.route("GET /api/v1/model-config/overrides", full(c.handleOverrides))
	c.route("POST /api/v1/model-config/switch-all", full(c.handleSwitchAll))
	c.route("POST /api/v1/model-config/reset-overrides", full(c.handleResetOverrides))
	if ph, ok := c.host.(ProfileRoutesHost); ok {
		c.registerProfileRoutes(ph)
	}
	if ch, ok := c.host.(ConfigRoutesHost); ok {
		c.registerConfigRoutes(ch)
	}
}

func (c *Component) handleOverrides(w http.ResponseWriter, r *http.Request) {
	res, err := c.Overrides(r.Context())
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	apierr.WriteJSON(w, res)
}

func (c *Component) handleSwitchAll(w http.ResponseWriter, r *http.Request) {
	var in assistantwire.ModelSwitchAllRequest
	if err := DecodeSingleJSONObject(w, r, &in, maxBulkRequestBytes, false, CheckForbiddenObjectKeys); err != nil {
		c.bodyError(w, err, err)
		return
	}
	actorKind, actorName := RequestActor(r)
	res, status, err := c.SwitchAll(r.Context(), in, actorKind, actorName)
	if err != nil {
		apierr.Write(w, status, err)
		return
	}
	apierr.WriteJSON(w, res)
}

func (c *Component) handleResetOverrides(w http.ResponseWriter, r *http.Request) {
	var in assistantwire.ModelResetOverridesRequest
	if err := DecodeSingleJSONObject(w, r, &in, maxBulkRequestBytes, false, CheckForbiddenObjectKeys); err != nil {
		c.bodyError(w, err, err)
		return
	}
	res, err := c.ResetOverrides(r.Context(), in)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	apierr.WriteJSON(w, res)
}

// Overrides lists current conversation-level model picks and scheduled task model overrides.
func (c *Component) Overrides(ctx context.Context) (assistantwire.ModelOverridesSummary, error) {
	picks, err := c.host.ListConversationPicks(ctx)
	if err != nil {
		return assistantwire.ModelOverridesSummary{}, err
	}
	unlock := c.host.LockModels()
	routines, err := c.host.ListRoutineOverrides(ctx)
	unlock()
	if err != nil {
		return assistantwire.ModelOverridesSummary{}, err
	}
	if picks == nil {
		picks = []assistantwire.ModelConversationPickOverride{}
	}
	if routines == nil {
		routines = []assistantwire.ModelRoutineOverride{}
	}
	return assistantwire.ModelOverridesSummary{
		ConversationPicks: sortPicks(picks),
		RoutineOverrides:  sortRoutines(routines),
	}, nil
}

// ResetOverrides previews or clears conversation model picks and/or scheduled routine overrides.
func (c *Component) ResetOverrides(ctx context.Context, req assistantwire.ModelResetOverridesRequest) (assistantwire.ModelResetOverridesResponse, error) {
	res := assistantwire.ModelResetOverridesResponse{
		DryRun:            req.DryRun,
		ConversationPicks: []assistantwire.ModelConversationPickOverride{},
		RoutineOverrides:  []assistantwire.ModelRoutineOverride{},
	}
	if req.ClearConversationPicks {
		picks, err := c.host.ListConversationPicks(ctx)
		if err != nil {
			return res, err
		}
		if picks != nil {
			res.ConversationPicks = sortPicks(picks)
		}
	}
	unlock := c.host.LockModels()
	if req.ClearRoutineOverrides {
		routines, err := c.host.ListRoutineOverrides(ctx)
		if err != nil {
			unlock()
			return res, err
		}
		if routines != nil {
			res.RoutineOverrides = sortRoutines(routines)
		}
		if !req.DryRun && len(res.RoutineOverrides) > 0 {
			if err := c.host.ClearRoutineOverrides(ctx, res.RoutineOverrides); err != nil {
				unlock()
				return res, err
			}
		}
	}
	unlock()
	if req.DryRun {
		return res, nil
	}
	if req.ClearConversationPicks && len(res.ConversationPicks) > 0 {
		if err := c.host.ClearConversationPicks(ctx, res.ConversationPicks); err != nil {
			return res, err
		}
	}
	res.Applied = len(res.ConversationPicks) > 0 || len(res.RoutineOverrides) > 0
	if res.Applied {
		c.host.NotifyModelConfigChanged(ctx, true)
	}
	return res, nil
}

func validBulkText(v string) bool {
	return len(v) <= maxBulkValueBytes && !strings.ContainsAny(v, "\r\n\t\x00")
}

func matchesEffective(effective assistantwire.ModelBindingSummary, provider assistantwire.ModelProviderID, reqModel, defaultModel, reqEffort string) bool {
	if effective.Provider != provider || effective.Effort != reqEffort {
		return false
	}
	wantModel := cmp.Or(reqModel, defaultModel)
	return effective.Model == wantModel
}

// SwitchAll previews (when req.DryRun) or atomically applies one provider/model/effort across all compatible purposes
// and optional sub-purposes, active-profile Agent presets, and override resets.
func (c *Component) SwitchAll(ctx context.Context, req assistantwire.ModelSwitchAllRequest, actorKind, actorName string) (assistantwire.ModelSwitchAllResponse, int, error) {
	req.Provider = assistantwire.ModelProviderID(strings.TrimSpace(string(req.Provider)))
	req.Model = strings.TrimSpace(req.Model)
	req.Effort = strings.TrimSpace(req.Effort)
	if req.Provider == "" {
		return assistantwire.ModelSwitchAllResponse{}, http.StatusBadRequest, i18n.Err("assistant-model_bulk.err_provider_required")
	}
	if !validBulkText(string(req.Provider)) || !validBulkText(req.Model) || !validBulkText(req.Effort) {
		return assistantwire.ModelSwitchAllResponse{}, http.StatusBadRequest, i18n.Err("assistant-model_bulk.err_invalid_input")
	}

	lang := c.host.RequestCtxLang(ctx)
	res := assistantwire.ModelSwitchAllResponse{
		DryRun:            req.DryRun,
		Purposes:          []assistantwire.ModelBulkPurposeChange{},
		Tiers:             []assistantwire.ModelBulkTierChange{},
		Skipped:           []assistantwire.ModelBulkSkippedItem{},
		ConversationPicks: []assistantwire.ModelConversationPickOverride{},
		RoutineOverrides:  []assistantwire.ModelRoutineOverride{},
	}

	unlock := c.host.LockModels()
	unlocked := false
	release := func() {
		if !unlocked {
			unlocked = true
			unlock()
		}
	}
	defer release()

	providerName, isLauncher, defaultModel, ok := c.host.ModelProviderInfo(ctx, req.Provider)
	if !ok {
		return res, http.StatusBadRequest, i18n.Err("assistant-model_bulk.err_provider_missing")
	}
	target := assistantwire.ModelBindingSummary{
		Provider:     req.Provider,
		ProviderName: cmp.Or(providerName, string(req.Provider)),
		Model:        cmp.Or(req.Model, defaultModel),
		Effort:       req.Effort,
	}
	res.Target = target

	parentMatches := map[assistantwire.ModelPurposeID]bool{}
	var purposeWrites []assistantwire.ModelBulkPurposeWrite

	for _, id := range c.host.CategoryPurposeIDs() {
		name, _, editable, _, effective, _, err := c.host.PurposeSnapshot(ctx, id)
		if err != nil {
			return res, http.StatusInternalServerError, err
		}
		if !editable {
			res.Skipped = append(res.Skipped, assistantwire.ModelBulkSkippedItem{
				PurposeID: id,
				Name:      name,
				Code:      assistantwire.ModelBulkSkipReadOnly,
				Reason:    i18n.T(lang, "assistant-model_bulk.skip_read_only"),
			})
			continue
		}
		if matchesEffective(effective, req.Provider, req.Model, defaultModel, req.Effort) {
			parentMatches[id] = true
			res.Skipped = append(res.Skipped, assistantwire.ModelBulkSkippedItem{
				PurposeID: id,
				Name:      name,
				Code:      assistantwire.ModelBulkSkipAlreadyMatches,
				Reason:    i18n.T(lang, "assistant-model_bulk.skip_already_matches"),
			})
			continue
		}
		skipCode, reason, err := c.host.ValidatePurposeTarget(ctx, id, req.Provider, req.Model, req.Effort)
		if err != nil {
			return res, http.StatusInternalServerError, err
		}
		if skipCode != "" {
			res.Skipped = append(res.Skipped, assistantwire.ModelBulkSkippedItem{
				PurposeID: id,
				Name:      name,
				Code:      skipCode,
				Reason:    reason,
			})
			continue
		}
		parentMatches[id] = true
		res.Purposes = append(res.Purposes, assistantwire.ModelBulkPurposeChange{
			PurposeID: id,
			Name:      name,
			Before:    effective,
			After:     target,
		})
		purposeWrites = append(purposeWrites, assistantwire.ModelBulkPurposeWrite{
			PurposeID: id,
			Provider:  req.Provider,
			Model:     req.Model,
			Effort:    req.Effort,
		})
	}

	if req.IncludeSubPurposes {
		for _, id := range c.host.SubPurposeIDs() {
			name, parent, editable, hasOverride, effective, _, err := c.host.PurposeSnapshot(ctx, id)
			if err != nil {
				return res, http.StatusInternalServerError, err
			}
			if !editable {
				res.Skipped = append(res.Skipped, assistantwire.ModelBulkSkippedItem{
					PurposeID:  id,
					Name:       name,
					SubPurpose: true,
					Code:       assistantwire.ModelBulkSkipReadOnly,
					Reason:     i18n.T(lang, "assistant-model_bulk.skip_read_only"),
				})
				continue
			}
			skipCode, reason, err := c.host.ValidatePurposeTarget(ctx, id, req.Provider, req.Model, req.Effort)
			if err != nil {
				return res, http.StatusInternalServerError, err
			}
			if skipCode != "" {
				res.Skipped = append(res.Skipped, assistantwire.ModelBulkSkippedItem{
					PurposeID:  id,
					Name:       name,
					SubPurpose: true,
					Code:       skipCode,
					Reason:     reason,
				})
				continue
			}
			if matchesEffective(effective, req.Provider, req.Model, defaultModel, req.Effort) {
				if hasOverride {
					res.Skipped = append(res.Skipped, assistantwire.ModelBulkSkippedItem{
						PurposeID:  id,
						Name:       name,
						SubPurpose: true,
						Code:       assistantwire.ModelBulkSkipAlreadyMatches,
						Reason:     i18n.T(lang, "assistant-model_bulk.skip_already_matches"),
					})
				}
				continue
			}
			if hasOverride {
				res.Purposes = append(res.Purposes, assistantwire.ModelBulkPurposeChange{
					PurposeID:  id,
					Name:       name,
					SubPurpose: true,
					Before:     effective,
					After:      target,
				})
				if parentMatches[parent] {
					purposeWrites = append(purposeWrites, assistantwire.ModelBulkPurposeWrite{
						PurposeID:     id,
						ClearOverride: true,
					})
				} else {
					purposeWrites = append(purposeWrites, assistantwire.ModelBulkPurposeWrite{
						PurposeID: id,
						Provider:  req.Provider,
						Model:     req.Model,
						Effort:    req.Effort,
					})
				}
			} else if !parentMatches[parent] {
				res.Purposes = append(res.Purposes, assistantwire.ModelBulkPurposeChange{
					PurposeID:  id,
					Name:       name,
					SubPurpose: true,
					Before:     effective,
					After:      target,
				})
				purposeWrites = append(purposeWrites, assistantwire.ModelBulkPurposeWrite{
					PurposeID: id,
					Provider:  req.Provider,
					Model:     req.Model,
					Effort:    req.Effort,
				})
			}
		}
	}

	var tierWrites []assistantwire.ModelBulkTierWrite
	var activeProfileID assistantwire.ModelProfileID
	if req.IncludeTiers {
		profileID, profileName, tiers, hasActive, err := c.host.ActiveProfileTiers(ctx)
		if err != nil {
			return res, http.StatusInternalServerError, err
		}
		activeProfileID = profileID
		res.ActiveProfileID = profileID
		res.ActiveProfileName = profileName
		if !hasActive {
			res.Skipped = append(res.Skipped, assistantwire.ModelBulkSkippedItem{
				Name:   i18n.T(lang, "assistant-model_bulk.tiers_label"),
				Code:   assistantwire.ModelBulkSkipNoActiveProfile,
				Reason: i18n.T(lang, "assistant-model_bulk.skip_no_active_profile"),
			})
		} else if len(tiers) > 0 {
			launcherName, hasLauncherPrefix := strings.CutPrefix(string(req.Provider), "launcher.")
			if !isLauncher || !hasLauncherPrefix || launcherName == "" {
				for _, tier := range tiers {
					res.Skipped = append(res.Skipped, assistantwire.ModelBulkSkippedItem{
						Tier:   tier.Tier,
						Name:   string(tier.Tier),
						Code:   assistantwire.ModelBulkSkipLauncherRequired,
						Reason: i18n.T(lang, "assistant-model_bulk.skip_launcher_required"),
					})
				}
			} else {
				for _, tier := range tiers {
					if !tier.MultiCandidate && tier.Launcher == launcherName && tier.Current.Model == req.Model && tier.Current.Effort == req.Effort {
						res.Skipped = append(res.Skipped, assistantwire.ModelBulkSkippedItem{
							Tier:   tier.Tier,
							Name:   string(tier.Tier),
							Code:   assistantwire.ModelBulkSkipAlreadyMatches,
							Reason: i18n.T(lang, "assistant-model_bulk.skip_already_matches"),
						})
						continue
					}
					skipCode, reason, err := c.host.ValidateTierTarget(ctx, tier.Tier, launcherName, req.Model, req.Effort)
					if err != nil {
						return res, http.StatusInternalServerError, err
					}
					if skipCode != "" {
						res.Skipped = append(res.Skipped, assistantwire.ModelBulkSkippedItem{
							Tier:   tier.Tier,
							Name:   string(tier.Tier),
							Code:   skipCode,
							Reason: reason,
						})
						continue
					}
					res.Tiers = append(res.Tiers, assistantwire.ModelBulkTierChange{
						Tier:   tier.Tier,
						Before: tier.Current,
						After:  target,
					})
					tierWrites = append(tierWrites, assistantwire.ModelBulkTierWrite{
						Tier:     tier.Tier,
						Launcher: launcherName,
						Model:    req.Model,
						Effort:   req.Effort,
					})
				}
			}
		}
	}

	if req.ClearRoutineOverrides {
		routines, err := c.host.ListRoutineOverrides(ctx)
		if err != nil {
			return res, http.StatusInternalServerError, err
		}
		if routines != nil {
			res.RoutineOverrides = sortRoutines(routines)
		}
	}

	if req.DryRun {
		release()
		if req.ClearConversationPicks {
			picks, err := c.host.ListConversationPicks(ctx)
			if err != nil {
				return res, http.StatusInternalServerError, err
			}
			if picks != nil {
				res.ConversationPicks = sortPicks(picks)
			}
		}
		res.RollbackAvailable = len(purposeWrites) > 0 || len(tierWrites) > 0
		return res, http.StatusOK, nil
	}

	changedGlobal := len(purposeWrites) > 0 || len(tierWrites) > 0
	if changedGlobal {
		rollbackID, err := c.host.ApplyBulkChanges(ctx, actorKind, actorName, purposeWrites, activeProfileID, tierWrites)
		if err != nil {
			status := http.StatusInternalServerError
			var m *i18n.Message
			if errors.As(err, &m) && strings.HasPrefix(m.Key, "assistant-model") {
				status = http.StatusBadRequest
			}
			return res, status, err
		}
		res.RollbackAvailable = rollbackID != ""
		res.RollbackID = rollbackID
	}
	if req.ClearRoutineOverrides && len(res.RoutineOverrides) > 0 {
		if err := c.host.ClearRoutineOverrides(ctx, res.RoutineOverrides); err != nil {
			return res, http.StatusInternalServerError, err
		}
	}
	release()

	if req.ClearConversationPicks {
		picks, err := c.host.ListConversationPicks(ctx)
		if err != nil {
			return res, http.StatusInternalServerError, err
		}
		if picks != nil {
			res.ConversationPicks = sortPicks(picks)
		}
		if len(res.ConversationPicks) > 0 {
			if err := c.host.ClearConversationPicks(ctx, res.ConversationPicks); err != nil {
				return res, http.StatusInternalServerError, err
			}
		}
	}

	changedOverrides := (req.ClearConversationPicks && len(res.ConversationPicks) > 0) ||
		(req.ClearRoutineOverrides && len(res.RoutineOverrides) > 0)
	res.Applied = changedGlobal || changedOverrides
	if res.Applied {
		c.host.NotifyModelConfigChanged(ctx, changedOverrides)
	}
	return res, http.StatusOK, nil
}

func sortPicks(list []assistantwire.ModelConversationPickOverride) []assistantwire.ModelConversationPickOverride {
	if list == nil {
		return []assistantwire.ModelConversationPickOverride{}
	}
	slices.SortFunc(list, func(a, b assistantwire.ModelConversationPickOverride) int {
		return strings.Compare(string(a.SessionID), string(b.SessionID))
	})
	return list
}

func sortRoutines(list []assistantwire.ModelRoutineOverride) []assistantwire.ModelRoutineOverride {
	if list == nil {
		return []assistantwire.ModelRoutineOverride{}
	}
	slices.SortFunc(list, func(a, b assistantwire.ModelRoutineOverride) int {
		return strings.Compare(string(a.TaskID), string(b.TaskID))
	})
	return list
}
