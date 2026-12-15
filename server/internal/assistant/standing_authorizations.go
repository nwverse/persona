package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/agentcomm"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const standingAuthorizationsKey = "assistant.standing_authorizations"

var (
	errStandingConflict     = errors.New("standing authorizations changed; read the current revision and try again")
	errStandingRequiresCard = errors.New("standing authorizations changed; owner confirmation is required")
)

// StandingAuthorization is a user-approved computer/directory grant or explicit message scope.
// Conditions are retained verbatim; only independently verified conditions permit automatic answers.
type StandingAuthorization struct {
	ID         string                    `json:"id"`
	MachineID  string                    `json:"machine_id"`
	Directory  string                    `json:"directory"`
	Actions    []string                  `json:"actions"`
	Conditions []string                  `json:"conditions"`
	Quote      string                    `json:"quote"`
	Source     string                    `json:"source"`
	GrantedAt  time.Time                 `json:"granted_at"`
	Reversible bool                      `json:"reversible"`
	Messages   *MessageAuthorization     `json:"messages,omitempty"`
	Identity   *proto.RepositoryIdentity `json:"identity,omitempty"`
}

// StandingAuthorizations keeps the revision and server-owned revoked scopes even after all grants are revoked.
type StandingAuthorizations struct {
	Revision       int64                     `json:"revision"`
	Authorizations []StandingAuthorization   `json:"authorizations"`
	RevokedScopes  []cardpolicy.RevokedScope `json:"revoked_scopes,omitempty"`
}

type standingCASStore interface {
	CompareSetting(context.Context, string, int64, any) (bool, error)
}

func (s *Service) standingAuthorizations(ctx context.Context) (StandingAuthorizations, error) {
	list := StandingAuthorizations{Authorizations: []StandingAuthorization{}}
	st := s.store()
	if st == nil {
		return list, nil
	}
	if _, err := st.Setting(ctx, standingAuthorizationsKey, &list); err != nil {
		return list, err
	}
	if list.Authorizations == nil {
		list.Authorizations = []StandingAuthorization{}
	}
	// Interpret the intermediate shape safely in this build while matching the normalized value used by CAS
	// comparisons. The migration rewrites durable JSON so older builds reject the grant instead of widening it.
	normalizeDelegationTargets(&list)
	return list, nil
}

func (s *Service) standingForDirectory(ctx context.Context, machine, cwd string) ([]StandingAuthorization, error) {
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return nil, err
	}
	return s.standingForDirectoryFromList(ctx, list, machine, cwd)
}

func (s *Service) standingForDirectoryFromList(ctx context.Context, list StandingAuthorizations, machine, cwd string) ([]StandingAuthorization, error) {
	out := []StandingAuthorization{}
	if !path.IsAbs(cwd) || strings.Contains(cwd, "\\") {
		return out, nil
	}
	if !strings.Contains(cwd, "/../") && !strings.HasSuffix(cwd, "/..") {
		cwd = path.Clean(cwd)
	}
	for _, grant := range list.Authorizations {
		if grant.Messages != nil || grant.MachineID != machine {
			continue
		}
		matches, err := s.standingScopeMatches(ctx, machine, grant.Directory, cwd)
		if err != nil {
			return nil, err
		}
		if matches {
			out = append(out, grant)
		}
	}
	return out, nil
}

func validStandingDirectory(dir string) bool { return cardpolicy.ValidStandingDirectory(dir) }

func checkStandingGrant(grant StandingAuthorization) error {
	if grant.Messages != nil {
		if err := checkMessageAuthorization(grant); err != nil {
			return err
		}
	}
	return cardpolicy.CheckStandingGrantFields(grant.Messages != nil, grant.MachineID, grant.Directory, grant.Actions, grant.Conditions, grant.Quote, grant.Source)
}

// prepareStandingChange never changes an existing grant in place. A changed scope gets a new identity and approval.
func normalizeDelegationTargets(list *StandingAuthorizations) {
	for i := range list.Authorizations {
		m := list.Authorizations[i].Messages
		if m != nil && m.Delegation != nil && m.Target == "" {
			messages := *m
			messages.Target = agentCommunicationLegacyTarget
			list.Authorizations[i].Messages = &messages
		}
	}
}

func grantEqualModuloIdentity(a, b StandingAuthorization) bool {
	a.Identity, b.Identity = nil, nil
	return reflect.DeepEqual(a, b)
}

func prepareStandingChange(before StandingAuthorizations, in StandingAuthorizations, now time.Time) (StandingAuthorizations, error) {
	out, _, err := prepareStandingChangeWith(before, in, now, false, nil, nil)
	return out, err
}

func prepareStandingChangeWith(before, in StandingAuthorizations, now time.Time, clearRevoked bool, removeRevoked []cardpolicy.RevokedScopeSelector, read func(machine, dir string) (proto.RepositoryIdentity, bool)) (StandingAuthorizations, []cardpolicy.RevokedScope, error) {
	if in.Revision != before.Revision {
		return StandingAuthorizations{}, nil, errStandingConflict
	}
	normalizeDelegationTargets(&before)
	if len(in.Authorizations) > 64 {
		return StandingAuthorizations{}, nil, errors.New("at most 64 standing authorizations are allowed")
	}
	baseRevoked := before.RevokedScopes
	var removedSelected []cardpolicy.RevokedScope
	if clearRevoked {
		baseRevoked = nil
	} else if len(removeRevoked) > 0 {
		baseRevoked, removedSelected = cardpolicy.RemoveRevokedScopes(baseRevoked, removeRevoked)
	}
	out := StandingAuthorizations{Revision: before.Revision + 1, Authorizations: []StandingAuthorization{}, RevokedScopes: slices.Clone(baseRevoked)}
	seen := map[string]bool{}
	normalizeDelegationTargets(&in)
	var added, removed []StandingAuthorization
	for _, grant := range in.Authorizations {
		if err := checkStandingGrant(grant); err != nil {
			return StandingAuthorizations{}, nil, err
		}
		if grant.Conditions == nil {
			grant.Conditions = []string{}
		}
		if grant.ID == "" {
			if grant.Messages != nil && grant.Messages.Delegation != nil {
				if err := agentcomm.ValidDeadline(grant.Messages.Delegation.ExpiresAt, now); err != nil {
					return StandingAuthorizations{}, nil, err
				}
			}
			grant.Identity = nil
			grant.ID, grant.GrantedAt = "sa_"+randomHex(12), now.UTC()
			if grant.Messages == nil && read != nil {
				if id, ok := read(grant.MachineID, grant.Directory); ok && cardpolicy.ValidRepoIdentity(id) {
					cp := id
					grant.Identity = &cp
				}
			}
			added = append(added, grant)
		} else if i := slices.IndexFunc(before.Authorizations, func(old StandingAuthorization) bool { return old.ID == grant.ID }); i < 0 || !grantEqualModuloIdentity(before.Authorizations[i], grant) {
			return StandingAuthorizations{}, nil, errors.New("existing grant IDs cannot be edited; remove the old grant and add a new one without an ID")
		} else {
			grant.Identity = before.Authorizations[i].Identity
		}
		if seen[grant.ID] {
			return StandingAuthorizations{}, nil, errors.New("duplicate authorization ID")
		}
		seen[grant.ID] = true
		out.Authorizations = append(out.Authorizations, grant)
	}
	for _, old := range before.Authorizations {
		if !seen[old.ID] {
			removed = append(removed, old)
		}
	}
	addedDir := standingDirPairs(added)
	out.RevokedScopes = cardpolicy.UpdateRevokedScopesWithSnapshots(baseRevoked, standingRevokedInputs(removed), addedDir, read)
	if len(addedDir) > 0 {
		if err := cardpolicy.CheckRevokedScopeCapacity(out.RevokedScopes, cardpolicy.BuildActiveDirScopes(standingRevokedInputs(out.Authorizations), read)); err != nil {
			return StandingAuthorizations{}, nil, err
		}
	}
	return out, removedSelected, nil
}

func (s *Service) saveStandingAuthorizations(ctx context.Context, expected int64, after StandingAuthorizations) error {
	st, ok := s.store().(standingCASStore)
	if !ok {
		return errors.New("standing authorizations need a persistent revision-aware database")
	}
	updated, err := st.CompareSetting(ctx, standingAuthorizationsKey, expected, after)
	if err != nil {
		return err
	}
	if !updated {
		return errStandingConflict
	}
	return nil
}

func (s *Service) getStandingAuthorizations(ctx context.Context) (string, error) {
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(list)
	return string(raw), err
}

func standingAuthorizationCard(l i18n.Lang, removed, added []StandingAuthorization, names map[string]string) settings.CardDiffGroup {
	group := settings.CardDiffGroup{
		Title: i18n.T(l, "assistant-settings_tool.title_standing_authorizations"),
		Note:  i18n.T(l, "assistant-standing_authorizations.impact"),
	}
	show := func(grant StandingAuthorization) string {
		if grant.Messages != nil {
			return messageScopeText(l, *grant.Messages) + "\n" + grant.Quote
		}
		return i18n.T(l, "assistant-standing_authorizations.folder_grant", i18n.Args{
			"computer": names[grant.MachineID], "folder": grant.Directory,
			"actions": strings.Join(grant.Actions, ", "), "conditions": strings.Join(grant.Conditions, ", "),
			"quote": grant.Quote,
		})
	}
	for _, grant := range removed {
		group.Fields = append(group.Fields, settings.CardDiffField{Label: settings.DiffLabel(l, "removed"), Before: show(grant)})
	}
	for _, grant := range added {
		group.Fields = append(group.Fields, settings.CardDiffField{Label: settings.DiffLabel(l, "added"), Before: show(grant)})
	}
	if len(group.Fields) == 0 {
		group.Note += "\n" + i18n.T(l, "assistant-standing_authorizations.reordered")
	}
	return group
}

func (s *Service) setStandingAuthorizations(ctx context.Context, value json.RawMessage) (*ownChange, error) {
	var wire struct {
		Revision            *int64                            `json:"revision"`
		Authorizations      *[]StandingAuthorization          `json:"authorizations"`
		ClearRevokedScopes  bool                              `json:"clear_revoked_scopes,omitempty"`
		RemoveRevokedScopes []cardpolicy.RevokedScopeSelector `json:"remove_revoked_scopes,omitempty"`
	}
	if err := json.Unmarshal(value, &wire); err != nil {
		return nil, err
	}
	if wire.Revision == nil || wire.Authorizations == nil {
		return nil, errors.New("value must contain revision and authorizations")
	}
	in := StandingAuthorizations{Revision: *wire.Revision, Authorizations: *wire.Authorizations}
	before, err := s.standingAuthorizations(ctx)
	if err != nil {
		return nil, err
	}
	if _, ok := s.store().(standingCASStore); !ok {
		return nil, errors.New("standing authorizations need a persistent revision-aware database")
	}
	cachedRead := newStandingIdentityReader(ctx, s)
	after, removedSelected, err := prepareStandingChangeWith(before, in, time.Now(), wire.ClearRevokedScopes, wire.RemoveRevokedScopes, cachedRead)
	if err != nil {
		return nil, err
	}
	clearedRevoked := wire.ClearRevokedScopes && len(before.RevokedScopes) > 0
	if reflect.DeepEqual(before.Authorizations, after.Authorizations) && !clearedRevoked && len(removedSelected) == 0 {
		return &ownChange{summary: "Standing authorizations are unchanged."}, nil
	}
	oldJSON, _ := json.MarshalIndent(before, "", "  ")
	newJSON, _ := json.MarshalIndent(after, "", "  ")
	machines := make([]string, 0, len(before.Authorizations)+len(after.Authorizations))
	for _, grant := range append(slices.Clone(before.Authorizations), after.Authorizations...) {
		if grant.MachineID != "" {
			machines = append(machines, grant.MachineID)
		}
	}
	names := s.machineApprovalNames(ctx, machines)
	var removed, added []StandingAuthorization
	for _, grant := range before.Authorizations {
		if !slices.ContainsFunc(after.Authorizations, func(g StandingAuthorization) bool { return g.ID == grant.ID }) {
			removed = append(removed, grant)
		}
	}
	for _, grant := range after.Authorizations {
		if !slices.ContainsFunc(before.Authorizations, func(g StandingAuthorization) bool { return g.ID == grant.ID }) {
			added = append(added, grant)
		}
	}
	cardGroup := func(l i18n.Lang) settings.CardDiffGroup {
		g := standingAuthorizationCard(l, removed, added, names)
		if clearedRevoked {
			g.Fields = append(g.Fields, settings.CardDiffField{Label: settings.DiffLabel(l, "removed"), Before: fmt.Sprintf("revoked history (%d)", len(before.RevokedScopes))})
		} else {
			for _, sc := range removedSelected {
				g.Fields = append(g.Fields, settings.CardDiffField{Label: settings.DiffLabel(l, "removed"), Before: "revoked scope " + sc.Label()})
			}
		}
		return g
	}
	return &ownChange{
		applyChecksProposal: true,
		decisionClass:       standingChangeDecisionClass(before.Authorizations, after.Authorizations),
		preview: &settingChangePreview{
			before: redactJSONForPreview(oldJSON),
			after:  redactJSONForPreview(newJSON),
		},
		proposalDigest: settingProposalDigest(standingAuthorizationsKey, "set", string(oldJSON), string(newJSON)),
		cardDiff: func(l i18n.Lang) *settings.CardDiff {
			return settings.NewCardDiff(l, []settings.CardDiffGroup{cardGroup(l)})
		},
		cardText: func(l i18n.Lang) string {
			group := cardGroup(l)
			var msgScopes, fields [][2]string
			for _, grant := range added {
				if grant.Messages != nil {
					msgScopes = append(msgScopes, [2]string{messageScopeText(l, *grant.Messages), grant.Quote})
				}
			}
			for _, f := range group.Fields {
				fields = append(fields, [2]string{f.Label, f.Before})
			}
			return cardpolicy.StandingFormatCardLines(group.Title, group.Note, settings.DiffLabel(l, "added"), msgScopes, fields)
		}, apply: func(ctx context.Context) (string, error) {
			applyRead := newStandingIdentityReader(ctx, s)
			s.standingMu.Lock()
			defer s.standingMu.Unlock()
			save := after
			save.Authorizations = slices.Clone(after.Authorizations)
			for i := range save.Authorizations {
				g := &save.Authorizations[i]
				if g.Messages == nil && g.Identity == nil {
					if id, ok := applyRead(g.MachineID, g.Directory); ok && cardpolicy.ValidRepoIdentity(id) {
						cp := id
						g.Identity = &cp
					}
				}
			}
			baseRevoked := before.RevokedScopes
			if wire.ClearRevokedScopes {
				baseRevoked = nil
			} else if len(wire.RemoveRevokedScopes) > 0 {
				baseRevoked, _ = cardpolicy.RemoveRevokedScopes(baseRevoked, wire.RemoveRevokedScopes)
			}
			addedDir := standingDirPairs(added)
			save.RevokedScopes = cardpolicy.UpdateRevokedScopesWithSnapshots(baseRevoked, standingRevokedInputs(removed), addedDir, applyRead)
			if len(addedDir) > 0 {
				if err := cardpolicy.CheckRevokedScopeCapacity(save.RevokedScopes, cardpolicy.BuildActiveDirScopes(standingRevokedInputs(save.Authorizations), applyRead)); err != nil {
					return "", err
				}
			}
			if err := s.saveStandingAuthorizations(ctx, before.Revision, save); err != nil {
				if errors.Is(err, errStandingConflict) {
					return "", fmt.Errorf("%w: %w", approvalops.ErrStale, err)
				}
				return "", err
			}
			return s.getStandingAuthorizations(ctx)
		}}, nil
}

func standingChangeDecisionClass(before, after []StandingAuthorization) proto.DecisionClass {
	class := proto.DecisionDirection
	for _, grant := range after {
		if !slices.ContainsFunc(before, func(old StandingAuthorization) bool { return grantEqualModuloIdentity(old, grant) }) {
			class = cardpolicy.StandingGrantDecisionClass(class, grant.Messages != nil, grant.Reversible, grant.Actions)
		}
	}
	return class
}

func (s *Service) standingAuthorizationRoutes() {
	s.handle("GET /api/v1/assistant/standing-authorizations", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-standing_authorizations.full_access"))
			return
		}
		list, err := s.standingAuthorizations(r.Context())
		if s.store() == nil || err != nil {
			s.logf("standing authorizations: list: %v", err)
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		apierr.WriteJSON(w, list)
	})
	s.handle("DELETE /api/v1/assistant/standing-authorizations/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-standing_authorizations.full_access"))
			return
		}
		s.standingMu.Lock()
		defer s.standingMu.Unlock()
		before, err := s.standingAuthorizations(r.Context())
		if err != nil || s.store() == nil {
			s.logf("standing authorizations: read before revocation: %v", err)
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		if i := slices.IndexFunc(before.Authorizations, func(grant StandingAuthorization) bool { return grant.ID == r.PathValue("id") }); i >= 0 {
			after := StandingAuthorizations{Revision: before.Revision + 1, Authorizations: slices.Delete(slices.Clone(before.Authorizations), i, i+1), RevokedScopes: enrichStandingRevocations(r.Context(), s, before.RevokedScopes, before.Authorizations[i:i+1], nil)}
			if err := s.saveStandingAuthorizations(r.Context(), before.Revision, after); err != nil {
				s.logf("standing authorizations: revoke: %v", err)
				status, key := http.StatusServiceUnavailable, "http-status.unavailable"
				if errors.Is(err, errStandingConflict) {
					status, key = http.StatusConflict, "assistant-standing_authorizations.conflict"
				}
				apierr.Write(w, status, i18n.Err(key))
				return
			}
			before = after
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "revision": before.Revision})
	})
}

func standingDirPairs(gs []StandingAuthorization) (out [][2]string) {
	for _, g := range gs {
		if g.Messages == nil {
			out = append(out, [2]string{g.MachineID, g.Directory})
		}
	}
	return out
}

func standingRevokedInputs(gs []StandingAuthorization) (out []cardpolicy.RevokedScopeInput) {
	for _, g := range gs {
		if g.Messages == nil {
			out = append(out, cardpolicy.NewRevokedScopeInput(g.MachineID, g.Directory, g.Identity))
		}
	}
	return out
}

func newStandingIdentityReader(ctx context.Context, s *Service) func(machine, dir string) (proto.RepositoryIdentity, bool) {
	return cardpolicy.CachedIdentityReader(func(m, d string) (proto.RepositoryIdentity, bool) { return readStandingIdentity(ctx, s, m, d) })
}

func readStandingIdentity(ctx context.Context, s *Service, machine, dir string) (proto.RepositoryIdentity, bool) {
	var out proto.RepositoryIdentity
	if s.call(ctx, machine, "git.status", map[string]any{"cwd": dir, "identity_only": true}, &out) != nil || out.Version != 1 || !path.IsAbs(out.Cwd) {
		return proto.RepositoryIdentity{}, false
	}
	return out, true
}

func enrichStandingRevocations(ctx context.Context, s *Service, base []cardpolicy.RevokedScope, removed, added []StandingAuthorization) []cardpolicy.RevokedScope {
	return cardpolicy.UpdateRevokedScopesWithSnapshots(base, standingRevokedInputs(removed), standingDirPairs(added), newStandingIdentityReader(ctx, s))
}

func standingTaskPaths(t PlanTask, extra ...string) []string {
	var repos []string
	targetDir := ""
	if t.WorkspaceResolved != nil {
		targetDir = t.WorkspaceResolved.TargetDir
		for _, repo := range t.WorkspaceResolved.Repositories {
			repos = append(repos, repo.AbsolutePath)
		}
	}
	return cardpolicy.StandingTaskPaths(t.containerWorkspace(), t.scratchWorkspace() || t.spaceWorkspace(), t.Cwd, taskRunDir(t), targetDir, repos, extra)
}

func standingRevocationBlocksTaskFromList(ctx context.Context, s *Service, list StandingAuthorizations, t PlanTask, extra ...string) bool {
	if len(list.RevokedScopes) == 0 || t.Skipped || t.Machine == "" {
		return false
	}
	return cardpolicy.MatchRevokedScopes(list.RevokedScopes, t.Machine, standingTaskPaths(t, extra...), func(d string) (proto.RepositoryIdentity, bool) { return readStandingIdentity(ctx, s, t.Machine, d) }) != cardpolicy.ScopeNoMatch
}

func standingRevocationBlocksTask(ctx context.Context, s *Service, t PlanTask, extra ...string) (bool, int64, error) {
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return true, 0, err
	}
	return standingRevocationBlocksTaskFromList(ctx, s, list, t, extra...), list.Revision, nil
}

func standingRevocationBlocksAutoStart(ctx context.Context, s *Service, tasks []PlanTask) (bool, int64) {
	list, err := s.standingAuthorizations(ctx)
	if err != nil || len(list.RevokedScopes) == 0 {
		return err != nil, list.Revision
	}
	return slices.ContainsFunc(tasks, func(t PlanTask) bool { return standingRevocationBlocksTaskFromList(ctx, s, list, t) }), list.Revision
}

type standingLaunchHoldError struct {
	machine, target, sourceCwd string
	releasedWorktree           bool
}

func (e *standingLaunchHoldError) Error() string {
	return "standing authorization was revoked for the launch directory; owner confirmation is required"
}

// prepareStandingLaunchAttempt checks standing revocations and atomically claims the resolved target
// and fresh launch attempt against the checked registry revision before every real launch attempt.
func (s *Service) prepareStandingLaunchAttempt(ctx context.Context, t *PlanTask, sourceCwd, sourceRunDir string) (StandingAuthorizations, error) {
	list, err := s.standingAuthorizations(ctx)
	if err != nil || t.OwnerStarted {
		if err != nil {
			return StandingAuthorizations{}, fmt.Errorf("read standing authorizations: %w", err)
		}
		return list, nil
	}
	hold := &standingLaunchHoldError{machine: t.Machine, target: taskRunDir(*t), sourceCwd: sourceCwd}
	for attempt := range 2 {
		if standingRevocationBlocksTaskFromList(ctx, s, list, *t, sourceCwd, sourceRunDir) {
			return StandingAuthorizations{}, hold
		}
		claimID := "lc_" + randomHex(8)
		if t.planID != "" {
			err = s.patchPlanTaskWithStandingRevision(ctx, t.planID, t.planIndex, list.Revision, func(pt *PlanTask) {
				if pt.TodoID == t.TodoID || pt.TodoID == "" {
					pt.Cwd, pt.Repo, pt.WorkspaceResolved, pt.LaunchClaimID = t.Cwd, t.Repo, t.WorkspaceResolved, claimID
				}
			})
		}
		if t.planID == "" || errors.Is(err, errPlanNotFound) {
			s.standingMu.Lock()
			cur, rerr := s.standingAuthorizations(ctx)
			s.standingMu.Unlock()
			if rerr != nil {
				return StandingAuthorizations{}, fmt.Errorf("read standing authorizations: %w", rerr)
			}
			if err = nil; cur.Revision != list.Revision {
				err = db.ErrSettingRevisionConflict
			}
		}
		if errors.Is(err, db.ErrSettingRevisionConflict) && attempt == 0 {
			if list, err = s.standingAuthorizations(ctx); err != nil {
				return StandingAuthorizations{}, fmt.Errorf("read standing authorizations: %w", err)
			}
			continue
		}
		if errors.Is(err, db.ErrSettingRevisionConflict) {
			return StandingAuthorizations{}, hold
		}
		if err != nil {
			return StandingAuthorizations{}, err
		}
		t.LaunchClaimID = claimID
		return list, nil
	}
	return StandingAuthorizations{}, hold
}

// createStandingHoldPlan converts a launch-time standing hold into a durable open owner Start card
// scoped only to this task and its actual resolved target, without reopening started siblings.
func (s *Service) createStandingHoldPlan(ctx context.Context, planID, conversation string, i int, t PlanTask, hold *standingLaunchHoldError) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	if t.Queue != nil && !t.reconnectReplay {
		s.clearAdmissionQueue(wctx, planID, i, t.TodoID)
	}
	holdConv := conversation
	if t.Parent != "" {
		if parent, ok := s.todoNow(t.Parent); ok && parent.Origin != "" {
			holdConv = parent.Origin
		}
	}
	if holdConv == "" {
		holdConv = s.settings(wctx).Main
	}
	holdTask := t
	holdTask.ReuseTodo, holdTask.TodoID, holdTask.ReservedTodoID, holdTask.MachinePolicy = t.TodoID, "", "", machineFixed
	holdTask.Queue, holdTask.Placement, holdTask.StartOpID, holdTask.startAttempt, holdTask.WorkspaceError, holdTask.LaunchClaimID = nil, nil, "", nil, nil, ""
	holdTask.Error, holdTask.ErrorCode, holdTask.ErrorArgs, holdTask.RetryWith = "", "", nil, nil
	holdTask.OwnerStarted, holdTask.UserRequested, holdTask.OwnerRequestedVerified = false, false, false
	if hold.releasedWorktree && hold.sourceCwd != "" {
		holdTask.Cwd, holdTask.WorkspaceResolved = hold.sourceCwd, nil
	} else if t.usesPreparedWorkspace() {
		holdTask.WorkspaceResolved = nil
	}
	holdTask.noteWhy(fmt.Sprintf("Owner confirmation required for %s:%s", t.Machine, firstNonEmpty(hold.target, t.Cwd)))
	now := time.Now().UTC()
	holdPlan := &TaskPlan{ID: "plan_" + randomHex(6), Conversation: holdConv, Tasks: []PlanTask{holdTask}, State: planOpen, CreatedAt: now, UpdatedAt: now}
	if err := s.savePlan(wctx, holdPlan); err != nil {
		s.logf("task %s: save standing hold plan: %v", t.TodoID, err)
		return
	}
	s.appendPlanFeed(wctx, holdConv, holdPlan, now)
	s.broadcastEvent(wctx, assistantwire.TaskPlanEvent[*TaskPlan]{
		Type: assistantwire.TaskPlanChanged, Plan: s.planWithSpace(wctx, s.planWithSuggestion(wctx, holdPlan, s.lang(wctx))),
	})
	s.scheduleOpenPlanSuspectedRefresh(holdConv)
}
