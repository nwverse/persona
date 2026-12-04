package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/modelbulk"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ---- comparing with the configuration ----

// profileRecords reads the records of the categories any of ps names, each once: the view compares every profile
// with them while it holds models.mu.
func (s *Service) profileRecords(ctx context.Context, ps []ModelProfile) (map[string]modelRecord, error) {
	records := map[string]modelRecord{}
	for _, id := range modelCategoryIDs {
		if !slices.ContainsFunc(ps, func(p ModelProfile) bool { _, ok := p.Purposes[id]; return ok }) {
			continue
		}
		r, err := s.modelRecord(ctx, id)
		if err != nil {
			return nil, err
		}
		records[id] = r
	}
	return records, nil
}

// modelProfileChanges is what switching to p would change now: the categories whose choice differs from their records
// (profileRecords) as ids, and the launcher fields (<launcher>.<field>). For the profile in use: where the
// configuration has moved away from it.
func modelProfileChanges(p ModelProfile, records map[string]modelRecord, stored []storedLauncher) []string {
	changes := []string{}
	for _, id := range modelCategoryIDs {
		b, ok := p.Purposes[id]
		if !ok {
			continue
		}
		r := records[id] // a copy: the new conversations' profile is cleared on it only
		r.Binding.ConfigDir = ""
		if r.Binding != b {
			changes = append(changes, id)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Launchers)) {
		i := slices.IndexFunc(stored, func(l storedLauncher) bool { return l.Name == name })
		var l *proto.ManagedLauncher
		if i >= 0 {
			l = &stored[i].ManagedLauncher
		}
		m := p.Launchers[name]
		for _, f := range m.fields(l) {
			if *f.set != nil && (l == nil || *f.launcher != **f.set) { // a launcher no longer there: all of it
				changes = append(changes, name+"."+f.name)
			}
		}
	}
	return changes
}

// ---- the view ----

// ModelProfileView is a profile as GET /api/v1/model-profiles shows it.
type ModelProfileView struct {
	ModelProfile
	Active bool `json:"active,omitempty"`
	// Changes: what switching to it would change now (for the one in use: where the configuration moved away from it).
	Changes []string `json:"changes"`
	// Trial: the last 7 days' dry-run counts for a profile not in use (#14702); omitted on the active profile.
	Trial *ModelProfileTrial `json:"trial,omitempty"`
	// PurposesResolved / TiersResolved carry concrete resolved defaults for display without changing stored bindings.
	PurposesResolved map[string]ResolvedBinding `json:"purposes_resolved,omitempty"`
	TiersResolved    map[string]ResolvedBinding `json:"tiers_resolved,omitempty"`
}

// ModelProfilesView is GET /api/v1/model-profiles.
type ModelProfilesView struct {
	Revision  int64               `json:"revision"`
	Active    string              `json:"active"`
	At        *time.Time          `json:"at,omitempty"`
	By        *ProfileActor       `json:"by,omitempty"`
	Rollback  *ModelProfileUndo   `json:"rollback,omitempty"`
	Rollbacks []ModelProfileUndo  `json:"rollbacks,omitempty"` // newest first, up to maxProfileRollbacks
	Profiles  []ModelProfileView  `json:"profiles"`
	Events    []ModelProfileEvent `json:"events"` // newest first
}

// ModelProfileUndo is what a rollback would do: back to profile To ("" none), changing Changes.
type ModelProfileUndo struct {
	ID      string    `json:"id,omitempty"`
	To      string    `json:"to,omitempty"`
	At      time.Time `json:"at"`
	Changes []string  `json:"changes"`
	Redo    bool      `json:"redo,omitempty"`
}

func rollbackUndoPreview(stack []modelProfileImage, targetIdx int) ModelProfileUndo {
	prev := composeRollbackImage(stack, targetIdx)
	changes := make([]string, 0, len(prev.Purposes))
	changes = append(changes, slices.Sorted(maps.Keys(prev.Purposes))...)
	for _, name := range slices.Sorted(maps.Keys(prev.Launchers)) {
		m := prev.Launchers[name]
		for _, f := range m.fields(nil) {
			if *f.set != nil {
				changes = append(changes, name+"."+f.name)
			}
		}
	}
	for _, pid := range slices.Sorted(maps.Keys(prev.ProfileTiers)) {
		for _, tn := range slices.Sorted(maps.Keys(prev.ProfileTiers[pid])) {
			changes = append(changes, "tiers."+tn)
		}
	}
	return ModelProfileUndo{ID: rollbackEntryID(prev), To: prev.Profile, At: prev.At, Changes: changes, Redo: prev.Redo}
}

func (s *Service) modelProfilesView(ctx context.Context) (ModelProfilesView, error) {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()
	ps, err := s.modelProfilesLocked(ctx)
	if err != nil {
		return ModelProfilesView{}, err
	}
	state, err := s.readModelProfileState(ctx)
	if err != nil {
		return ModelProfilesView{}, err
	}
	profiles, err := s.modelProfileViewsLocked(ctx, ps.Profiles, state.Active)
	if err != nil {
		return ModelProfilesView{}, err
	}
	v := ModelProfilesView{Revision: ps.Revision, Active: state.Active, Profiles: profiles, Events: []ModelProfileEvent{}}
	if state.Active != "" {
		at, by := state.At, state.By
		v.At, v.By = &at, &by
	}
	if stack := state.rollbackStack(); len(stack) > 0 {
		v.Rollbacks = make([]ModelProfileUndo, 0, len(stack))
		for i := len(stack) - 1; i >= 0; i-- {
			v.Rollbacks = append(v.Rollbacks, rollbackUndoPreview(stack, i))
		}
		latest := v.Rollbacks[0]
		v.Rollback = &latest
	}
	for i := len(state.Events) - 1; i >= 0 && len(v.Events) < shownProfileEvents; i-- {
		v.Events = append(v.Events, state.Events[i])
	}
	return v, nil
}

// modelProfileViewsLocked compares saved profiles with the live configuration (models.mu held).
func (s *Service) modelProfileViewsLocked(ctx context.Context, profiles []ModelProfile, activeID string) ([]ModelProfileView, error) {
	views := make([]ModelProfileView, 0, len(profiles))
	if len(profiles) == 0 {
		return views, nil
	}
	stored, err := s.readStoredLaunchers(ctx)
	if err != nil {
		return nil, err
	}
	ctx = withManagedSnapshot(ctx, stored)
	records, err := s.profileRecords(ctx, profiles)
	if err != nil {
		return nil, err
	}
	normalizedRecords := make(map[string]modelRecord, len(records))
	for _, id := range modelCategoryIDs {
		r, ok := records[id]
		if !ok {
			continue
		}
		if r.Binding.Provider == "" && r.Binding.Model != "" {
			provider, err := s.resolveLegacyModelProvider(ctx, id, nil, records, stored)
			if err != nil {
				return nil, err
			}
			if provider != "" {
				r.Binding.Provider = provider
			}
		}
		normalizedRecords[id] = r
	}
	trials, trialsKnown := s.modelProfileTrialSummaries(ctx, time.Now().UTC())
	providers := s.modelProviders(ctx)
	lang := s.requestCtxLang(ctx)
	recordCache := maps.Clone(records)
	for _, p := range profiles {
		p.Purposes, err = s.normalizeProfilePurposes(ctx, p.Purposes, records, stored)
		if err != nil {
			return nil, err
		}
		active := p.ID == activeID
		pv := ModelProfileView{ModelProfile: p, Active: active, Changes: modelProfileChanges(p, normalizedRecords, stored)}
		if len(p.Purposes) > 0 {
			resolved := make(map[string]ResolvedBinding, len(p.Purposes))
			for id, b := range p.Purposes {
				if rb, ok := s.resolveProfilePurposeBinding(ctx, lang, id, b, p.Purposes, recordCache, providers, stored); ok {
					resolved[id] = rb
				}
			}
			if len(resolved) > 0 {
				pv.PurposesResolved = resolved
			}
		}
		if len(p.Tiers) > 0 {
			resolvedTiers := make(map[string]ResolvedBinding, len(p.Tiers))
			for name, tier := range p.Tiers {
				resolvedTiers[name] = s.resolveProfileTierBinding(ctx, lang, name, tier, providers, stored)
			}
			if len(resolvedTiers) > 0 {
				pv.TiersResolved = resolvedTiers
			}
		}
		if !active && trialsKnown {
			t := trials[p.ID]
			pv.Trial = &ModelProfileTrial{Days: modelProfileTrialDays, Dispatches: t.Dispatches, WouldSwitch: t.WouldSwitch}
		}
		views = append(views, pv)
	}
	return views, nil
}

// ---- the routes ----

// profileActor is who sent r: the device the hub names, else the hub's own token.
func profileActor(r *http.Request) ProfileActor {
	k, n := modelbulk.RequestActor(r)
	return ProfileActor{Kind: k, Name: n}
}

func modelProfileStatus(err error) int {
	var bad modelProfileBadInputError
	return modelbulk.ProfileErrorStatus(err, errModelProfileAtomicStore, errModelProfileNotFound, errModelProfileConflict, errModelProfileNoRollback, errors.As(err, &bad))
}

// modelProfileInput is PUT /api/v1/model-profiles/{id}: the whole profile, or (capture) the configuration as it is now
// with the tiers kept. Unknown optional fields from newer clients are ignored during decoding while known fields are
// strictly type-checked and validated and credential/endpoint fields are rejected.
type modelProfileInput struct {
	Revision            *int64                    `json:"revision"`
	Name                string                    `json:"name"`
	Description         string                    `json:"description"`
	Purposes            map[string]ModelBinding   `json:"purposes"`
	Launchers           map[string]LauncherModels `json:"launchers"`
	Tiers               map[string]ModelTier      `json:"tiers"`
	Capture             bool                      `json:"capture"`
	PinResolved         bool                      `json:"pin_resolved"`
	candidatePolicySent map[string]bool
}

// UnmarshalJSON remembers which tiers explicitly carried candidate_policy. A plain struct cannot distinguish an
// older client omitting the field from a newer client explicitly resetting it to "".
func (in *modelProfileInput) UnmarshalJSON(data []byte) error {
	type plain modelProfileInput
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	sent, err := modelbulk.ParseCandidatePolicyFields(data)
	if err != nil {
		return err
	}
	*in = modelProfileInput(decoded)
	in.candidatePolicySent = sent
	return nil
}

// mergeTierInput is the tiers a PUT stores, given the profile's own (was). A tier the body sends without candidates
// is in an older client's shape, which knows only the flat fields: they replace its first candidate, and the other
// candidates and the aliases stay as they were, also when that client renamed the tier (renamedTiers). A tier with
// candidates, or with aliases, says them itself (an empty list clears them). Omitting the tier host keeps its stored
// value. A tier the body leaves out is removed, as
// it always was. An alias kept for a client that did not send it gives way to a tier name or an alias the body did
// send, and to one another tier kept first (in name order): that client cannot see it, so it could not fix the
// refusal. An alias the body sends itself is checked as it is (checkModelTiers).
func mergeTierInput(was, in map[string]ModelTier, candidatePolicySent map[string]bool) map[string]ModelTier {
	if in == nil {
		return nil
	}
	from := renamedTiers(was, in)
	out := make(map[string]ModelTier, len(in))
	var kept []string // tiers whose aliases came from was, not from the body
	taken := map[string]bool{}
	for name, t := range in {
		taken[name] = true
		old, ok := was[name]
		if f, renamed := from[name]; renamed {
			old, ok = was[f], true
		}
		if ok && t.Candidates == nil {
			first := t.first()
			t.Candidates = slices.Clone(old.Candidates)
			t.setFirst(first)
		}
		if ok && t.Host == nil {
			t.Host = old.Host
		}
		if ok && !candidatePolicySent[name] {
			t.CandidatePolicy = old.CandidatePolicy
		}
		if t.Aliases == nil {
			if ok {
				t.Aliases = slices.Clone(old.Aliases)
			}
			kept = append(kept, name)
		} else {
			for _, a := range t.Aliases {
				taken[strings.TrimSpace(a)] = true
			}
		}
		t.normalize()
		out[name] = t
	}
	slices.Sort(kept)
	for _, name := range kept {
		t := out[name]
		var aliases []string
		for _, a := range t.Aliases {
			if !taken[a] {
				aliases, taken[a] = append(aliases, a), true
			}
		}
		t.Aliases = aliases
		out[name] = t
	}
	return out
}

// renamedTiers is the stored name of each tier an older client renamed, by its new name. The older shape carries no
// earlier name, so a tier the body adds in it (a name was does not have, no candidates, no aliases) pairs with a
// stored tier the body no longer sends: the one whose first candidate and description it repeats unchanged, else,
// when exactly one tier went and one came, that one if both say the same non-empty description. Anything else stays
// unpaired, a new tier as before: deleting a tier and adding an unrelated one on the same launcher in one save must
// not hand the new one the old one's hidden candidates and aliases.
func renamedTiers(was, in map[string]ModelTier) map[string]string {
	var gone, added []string
	for _, name := range slices.Sorted(maps.Keys(was)) {
		if _, ok := in[name]; !ok {
			gone = append(gone, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(in)) {
		if t := in[name]; t.Candidates == nil && t.Aliases == nil {
			if _, ok := was[name]; !ok {
				added = append(added, name)
			}
		}
	}
	about := func(t ModelTier) string { return strings.TrimSpace(t.Description) }
	pairs, used := map[string]string{}, map[string]bool{}
	for _, a := range added {
		var match []string
		for _, g := range gone {
			if !used[g] && was[g].first() == in[a].first() && about(was[g]) == about(in[a]) {
				match = append(match, g)
			}
		}
		if len(match) == 1 {
			pairs[a], used[match[0]] = match[0], true
		}
	}
	gone = slices.DeleteFunc(gone, func(g string) bool { return used[g] })
	added = slices.DeleteFunc(added, func(a string) bool { _, ok := pairs[a]; return ok })
	if len(gone) == 1 && len(added) == 1 {
		if d := about(in[added[0]]); d != "" && d == about(was[gone[0]]) {
			pairs[added[0]] = gone[0]
		}
	}
	return pairs
}

type modelBulkHost struct{ *Service }

func (h modelBulkHost) ProfileStatus(err error) int { return modelProfileStatus(err) }
func (h modelBulkHost) ProfilesView(ctx context.Context) (any, error) {
	return h.modelProfilesView(ctx)
}
func (h modelBulkHost) ProfileCandidates(ctx context.Context, id string) (any, error) {
	return h.modelProfileCandidates(ctx, id)
}
func (h modelBulkHost) PutProfile(w http.ResponseWriter, r *http.Request) error {
	var in modelProfileInput
	if err := modelbulk.DecodeSingleJSONObject(w, r, &in, 64<<10, false, modelbulk.CheckForbiddenProfilePayload); err != nil {
		writeBodyErr(w, err, err)
		return modelbulk.ErrResponseWritten
	}
	if in.Revision == nil || *in.Revision < 0 {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-models.err_revision_required"))
		return modelbulk.ErrResponseWritten
	}
	ctx := r.Context()
	_, err := h.saveModelProfile(ctx, in.Revision, r.PathValue("id"), profileActor(r), func(p *ModelProfile, exists bool) error {
		p.Name, p.Description = in.Name, in.Description
		if !in.Capture {
			p.Purposes, p.Launchers, p.Tiers = in.Purposes, in.Launchers, mergeTierInput(p.Tiers, in.Tiers, in.candidatePolicySent)
			return nil
		}
		purposes, launchers, tiers, err := h.captureModelsWithOptions(ctx, in.PinResolved)
		if err != nil {
			return err
		}
		p.Purposes, p.Launchers = purposes, launchers
		if in.Tiers != nil {
			p.Tiers = mergeTierInput(p.Tiers, in.Tiers, in.candidatePolicySent)
		} else if !exists {
			p.Tiers = tiers
		}
		return nil
	})
	return err
}
func (h modelBulkHost) DeleteProfile(ctx context.Context, rev *int64, id, k, n string) error {
	return h.deleteModelProfile(ctx, rev, id, ProfileActor{Kind: k, Name: n})
}
func (h modelBulkHost) ClearProfiles(ctx context.Context, rev *int64, k, n string) error {
	return h.clearModelProfiles(ctx, rev, ProfileActor{Kind: k, Name: n})
}
func (h modelBulkHost) DeactivateProfile(ctx context.Context, k, n string) error {
	return h.deactivateModelProfile(ctx, ProfileActor{Kind: k, Name: n})
}
func (h modelBulkHost) ApplyProfile(ctx context.Context, id, k, n string) error {
	_, err := h.applyModelProfile(ctx, id, ProfileActor{Kind: k, Name: n})
	return err
}
func (h modelBulkHost) RollbackProfile(ctx context.Context, targetID, k, n string) error {
	_, err := h.rollbackModelProfileTo(ctx, targetID, ProfileActor{Kind: k, Name: n})
	return err
}
func (h modelBulkHost) LockModels() func()                           { h.models.mu.Lock(); return h.models.mu.Unlock }
func (h modelBulkHost) RequestCtxLang(ctx context.Context) i18n.Lang { return h.requestCtxLang(ctx) }
func (h modelBulkHost) CategoryPurposeIDs() []assistantwire.ModelPurposeID {
	out := make([]assistantwire.ModelPurposeID, len(modelCategoryIDs))
	for i, id := range modelCategoryIDs {
		out[i] = assistantwire.ModelPurposeID(id)
	}
	return out
}
func (h modelBulkHost) SubPurposeIDs() []assistantwire.ModelPurposeID {
	return []assistantwire.ModelPurposeID{purposeAgent, purposeLarkAgent, purposeSupervise, purposeMeetingRoom, purposeMeetingMinutes, purposeMain}
}
func (h modelBulkHost) bindingSummary(b ModelBinding, providers []ModelProvider) assistantwire.ModelBindingSummary {
	name := ""
	for _, v := range providers {
		if v.ID == b.Provider {
			name = v.Name
			break
		}
	}
	return assistantwire.ModelBindingSummary{Provider: assistantwire.ModelProviderID(b.Provider), ProviderName: cmp.Or(name, strings.TrimPrefix(b.Provider, "launcher.")), Model: b.Model, Effort: b.Effort}
}
func (h modelBulkHost) ModelProviderInfo(ctx context.Context, id assistantwire.ModelProviderID) (string, bool, string, bool) {
	for _, v := range h.modelProviders(ctx) {
		if v.ID == string(id) {
			return v.Name, v.Kind == "launcher", v.Model, true
		}
	}
	if name, ok := strings.CutPrefix(string(id), "launcher."); ok {
		if l, ok := h.configuredLauncher(ctx, h.settings(ctx).MachineID, name); ok {
			return cmp.Or(l.DisplayName, l.Name), true, l.Model, true
		}
	}
	return "", false, "", false
}
func (h modelBulkHost) PurposeSnapshot(ctx context.Context, id assistantwire.ModelPurposeID) (string, assistantwire.ModelPurposeID, bool, bool, assistantwire.ModelBindingSummary, assistantwire.ModelBindingSummary, error) {
	providers := h.modelProviders(ctx)
	p, err := h.modelPurpose(ctx, string(id), providers)
	if err != nil {
		return "", "", false, false, assistantwire.ModelBindingSummary{}, assistantwire.ModelBindingSummary{}, err
	}
	has := p.Override.Provider != "" || p.Override.Model != "" || p.Override.Effort != "" || !(&p.Override.Orchestrator).Empty()
	return p.Name, assistantwire.ModelPurposeID(p.Parent), len(p.Fields) > 0, has, h.bindingSummary(p.Effective, providers), h.bindingSummary(p.Override, providers), nil
}
func (h modelBulkHost) ValidatePurposeTarget(ctx context.Context, id assistantwire.ModelPurposeID, provider assistantwire.ModelProviderID, model, effort string) (assistantwire.ModelBulkSkipCode, string, error) {
	l, providers := h.requestCtxLang(ctx), h.modelProviders(ctx)
	p, err := h.modelPurpose(ctx, string(id), providers)
	if err != nil {
		return "", "", err
	}
	b := ModelBinding{Provider: string(provider), Model: model, Effort: effort, ConfigDir: p.Override.ConfigDir}
	if p.Kind == "launcher" {
		if err := checkModelID(b.Model); err != nil {
			return assistantwire.ModelBulkSkipInvalidModel, i18n.Localize(err, l), nil
		}
	}
	body, status, err := h.checkPurposeBinding(ctx, p, b, b.Effort != "", true, providers)
	if body != nil {
		return assistantwire.ModelBulkSkipTriageInUse, cmp.Or(fmt.Sprint(body["error"]), i18n.T(l, "assistant-model_bulk.skip_triage_in_use")), nil
	}
	if err != nil {
		if status >= 500 {
			return "", "", err
		}
		return assistantwire.ModelBulkSkipIncompatible, i18n.Localize(err, l), nil
	}
	return "", "", nil
}
func (h modelBulkHost) ActiveProfileTiers(ctx context.Context) (assistantwire.ModelProfileID, string, []assistantwire.ModelBulkTierSnapshot, bool, error) {
	state, err := h.readModelProfileState(ctx)
	if err != nil || state.Active == "" {
		return "", "", nil, false, err
	}
	ps, err := h.modelProfilesLocked(ctx)
	if err != nil {
		return "", "", nil, false, err
	}
	i := slices.IndexFunc(ps.Profiles, func(p ModelProfile) bool { return p.ID == state.Active })
	if i < 0 {
		return "", "", nil, false, nil
	}
	p, providers := ps.Profiles[i], h.modelProviders(ctx)
	out := make([]assistantwire.ModelBulkTierSnapshot, 0, len(p.Tiers))
	for _, name := range slices.Sorted(maps.Keys(p.Tiers)) {
		t := p.Tiers[name]
		out = append(out, assistantwire.ModelBulkTierSnapshot{Tier: assistantwire.ModelTierName(name), Launcher: t.Launcher, MultiCandidate: len(t.Candidates) > 1, Current: h.bindingSummary(ModelBinding{Provider: launcherProvider(t.Launcher), Model: t.Model, Effort: t.Effort}, providers)})
	}
	return assistantwire.ModelProfileID(p.ID), p.Name, out, true, nil
}
func (h modelBulkHost) ValidateTierTarget(ctx context.Context, tier assistantwire.ModelTierName, launcher, model, effort string) (assistantwire.ModelBulkSkipCode, string, error) {
	l, stored, err := h.requestCtxLang(ctx), []storedLauncher(nil), error(nil)
	if stored, err = h.readStoredLaunchers(ctx); err != nil {
		return "", "", err
	}
	if err := checkTierCandidate(string(tier), TierCandidate{Launcher: launcher, Model: model, Effort: effort}, stored); err != nil {
		return assistantwire.ModelBulkSkipIncompatible, i18n.Localize(err, l), nil
	}
	if err := checkTierModel(string(tier), ModelTier{Launcher: launcher, Model: model, Effort: effort}, nil); err != nil {
		return assistantwire.ModelBulkSkipInvalidModel, i18n.Localize(err, l), nil
	}
	return "", "", nil
}
func (h modelBulkHost) ListConversationPicks(ctx context.Context) ([]assistantwire.ModelConversationPickOverride, error) {
	h.modelPicks.mu.Lock()
	if !h.modelPicksLocked(ctx) {
		h.modelPicks.mu.Unlock()
		return nil, i18n.Err("assistant-model_pick.err_unreadable")
	}
	plain := maps.Clone(h.modelPicks.m)
	h.modelPicks.mu.Unlock()
	providers, out, seen := h.modelProviders(ctx), []assistantwire.ModelConversationPickOverride{}, map[string]bool{}
	for _, sid := range slices.Sorted(maps.Keys(plain)) {
		p := plain[sid]
		seen[sid] = true
		out = append(out, assistantwire.ModelConversationPickOverride{SessionID: wireids.SessionID(sid), MachineID: wireids.MachineID(p.MachineID), Title: cmp.Or(h.conversationTitle(ctx, p.MachineID, sid), short(sid)), Current: h.bindingSummary(ModelBinding{Provider: launcherProvider(p.Launcher), Model: p.Model, Effort: p.Effort}, providers)})
	}
	if h.storeFn.Load() != nil {
		if rows, _, err := h.logicalIndex(); err == nil {
			for _, c := range rows {
				if a, ok := c.Active(); ok && !c.Deleted && a.Ordinal > 1 && (a.Model != "" || a.Effort != "") && !seen[c.SessionID] {
					out = append(out, assistantwire.ModelConversationPickOverride{SessionID: wireids.SessionID(c.SessionID), MachineID: wireids.MachineID(c.MachineID), Title: cmp.Or(h.conversationTitle(ctx, c.MachineID, c.SessionID), short(c.SessionID)), Logical: true, Current: h.bindingSummary(ModelBinding{Provider: launcherProvider(a.Launcher), Model: a.Model, Effort: a.Effort}, providers)})
				}
			}
		}
	}
	return out, nil
}
func (h modelBulkHost) ListRoutineOverrides(ctx context.Context) ([]assistantwire.ModelRoutineOverride, error) {
	providers, out := h.modelProviders(ctx), []assistantwire.ModelRoutineOverride{}
	for _, tv := range h.taskViews(ctx) {
		r, err := h.modelRecord(ctx, "task."+tv.ID)
		if err != nil {
			return nil, err
		}
		if r.Binding.Provider != "" || r.Binding.Model != "" || r.Binding.Effort != "" || !(&r.Binding.Orchestrator).Empty() {
			out = append(out, assistantwire.ModelRoutineOverride{TaskID: assistantwire.ScheduledTaskID(tv.ID), Title: cmp.Or(tv.Label, tv.ID), Current: h.bindingSummary(r.Binding, providers)})
		}
	}
	return out, nil
}
func (h modelBulkHost) ApplyBulkChanges(ctx context.Context, actorKind, actorName string, purposes []assistantwire.ModelBulkPurposeWrite, profileID assistantwire.ModelProfileID, tiers []assistantwire.ModelBulkTierWrite) (assistantwire.ModelRollbackID, error) {
	state, err := h.readModelProfileState(ctx)
	if err != nil {
		return "", err
	}
	now, by, providers := time.Now().UTC(), ProfileActor{Kind: actorKind, Name: actorName}, h.modelProviders(ctx)
	img, writes, changed := modelProfileImage{Profile: state.Active, At: now, Purposes: map[string]ModelBinding{}}, map[string]any{}, []string{}
	for _, pw := range purposes {
		id := string(pw.PurposeID)
		p, err := h.modelPurpose(ctx, id, providers)
		if err != nil {
			return "", err
		}
		next := ModelBinding{ConfigDir: p.Override.ConfigDir, PermissionMode: p.Override.PermissionMode}
		if !pw.ClearOverride {
			next.Provider, next.Model, next.Effort = string(pw.Provider), pw.Model, pw.Effort
			if next.PermissionMode != "" {
				if base, _, berr := h.modelBaseline(ctx, p); berr == nil && h.validateModel(ctx, p, effectiveModel(p, base, next), providers) != nil {
					next.PermissionMode = ""
				}
			}
		}
		img.Purposes[id] = p.Override
		writes[modelRecordKey(id)] = modelRecord{Revision: p.Revision + 1, Binding: next}
		changed = append(changed, id)
	}
	if len(tiers) > 0 && profileID != "" {
		ps, err := h.modelProfilesLocked(ctx)
		if err != nil {
			return "", err
		}
		if pi := slices.IndexFunc(ps.Profiles, func(p ModelProfile) bool { return p.ID == string(profileID) }); pi >= 0 {
			prevTiers, stored := map[string]ModelTier{}, []storedLauncher(nil)
			stored, _ = h.readStoredLaunchers(ctx)
			if ps.Profiles[pi].Tiers == nil {
				ps.Profiles[pi].Tiers = map[string]ModelTier{}
			}
			for _, tw := range tiers {
				tn := string(tw.Tier)
				cur, ok := ps.Profiles[pi].Tiers[tn]
				if !ok {
					continue
				}
				prevTiers[tn] = cloneModelProfile(ModelProfile{Tiers: map[string]ModelTier{tn: cur}}).Tiers[tn]
				cand := TierCandidate{Launcher: tw.Launcher, Model: tw.Model, Effort: tw.Effort, Speed: cur.Speed, PermissionMode: cur.PermissionMode}
				if cand.PermissionMode != "" && checkTierCandidate(tn, cand, stored) != nil {
					cand.PermissionMode = ""
				}
				cur.Candidates, cur.Runtime, cur.Channel, cur.Orchestrator = nil, "", "", proto.OrchestratorConfig{}
				cur.setFirst(cand)
				cur.normalize()
				ps.Profiles[pi].Tiers[tn] = cur
				changed = append(changed, "tiers."+tn)
			}
			if len(prevTiers) > 0 {
				img.ProfileTiers = map[string]map[string]ModelTier{string(profileID): prevTiers}
				ps.Revision++
				ps.Profiles[pi].UpdatedAt = now
				writes[modelProfilesKey] = ps
			}
		}
	}
	state.pushRollback(img)
	state.record(ModelProfileEvent{At: now, Action: "switch", From: state.Active, To: state.Active, By: by, Changed: changed})
	writes[modelProfileStateKey] = state
	if err := h.putModelProfileSettings(ctx, writes); err != nil {
		return "", err
	}
	if state.Previous != nil {
		return assistantwire.ModelRollbackID(state.Previous.ID), nil
	}
	return "", nil
}
func (h modelBulkHost) ClearConversationPicks(ctx context.Context, picks []assistantwire.ModelConversationPickOverride) error {
	st := h.store()
	if st == nil {
		return i18n.Err("assistant-models.err_no_database")
	}
	var plain []string
	for _, p := range picks {
		if p.Logical {
			if err := h.setModelPick(ctx, string(p.SessionID), nil); err != nil {
				return err
			}
		} else {
			plain = append(plain, string(p.SessionID))
		}
	}
	if len(plain) > 0 {
		h.modelPicks.write.Lock()
		h.modelPicks.mu.Lock()
		if !h.modelPicksLocked(ctx) {
			h.modelPicks.mu.Unlock()
			h.modelPicks.write.Unlock()
			return i18n.Err("assistant-model_pick.err_unreadable")
		}
		next := maps.Clone(h.modelPicks.m)
		h.modelPicks.mu.Unlock()
		for _, sid := range plain {
			delete(next, sid)
		}
		if err := st.PutSetting(ctx, modelPicksKey, next); err != nil {
			h.modelPicks.write.Unlock()
			return err
		}
		h.modelPicks.mu.Lock()
		h.modelPicks.m = next
		h.modelPicks.mu.Unlock()
		h.modelPicks.write.Unlock()
	}
	return nil
}
func (h modelBulkHost) ClearRoutineOverrides(ctx context.Context, routines []assistantwire.ModelRoutineOverride) error {
	for _, rt := range routines {
		id := "task." + string(rt.TaskID)
		r, err := h.modelRecord(ctx, id)
		if err != nil {
			return err
		}
		if err := h.saveModelRecord(ctx, id, r.Revision, ModelBinding{PermissionMode: r.Binding.PermissionMode}); err != nil {
			return err
		}
	}
	return nil
}
func (h modelBulkHost) NotifyModelConfigChanged(ctx context.Context, publishSnapshot bool) {
	state, _ := h.readModelProfileState(ctx)
	h.ProfileChanged(ctx)
	h.profileEvent(ctx, state.Active)
	if publishSnapshot {
		h.publish(ctx)
	}
}
