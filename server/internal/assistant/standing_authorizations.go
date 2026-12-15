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
	ID         string                `json:"id"`
	MachineID  string                `json:"machine_id"`
	Directory  string                `json:"directory"`
	Actions    []string              `json:"actions"`
	Conditions []string              `json:"conditions"`
	Quote      string                `json:"quote"`
	Source     string                `json:"source"`
	GrantedAt  time.Time             `json:"granted_at"`
	Reversible bool                  `json:"reversible"`
	Messages   *MessageAuthorization `json:"messages,omitempty"`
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
	out := []StandingAuthorization{}
	if !path.IsAbs(cwd) || strings.Contains(cwd, "\\") {
		return out, nil
	}
	if !strings.Contains(cwd, "/../") && !strings.HasSuffix(cwd, "/..") {
		cwd = path.Clean(cwd)
	}
	for _, grant := range list.Authorizations {
		if grant.Messages != nil {
			continue
		}
		if grant.MachineID != machine {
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

func prepareStandingChange(before StandingAuthorizations, in StandingAuthorizations, now time.Time) (StandingAuthorizations, error) {
	return prepareStandingChangeOpts(before, in, now, false)
}

func prepareStandingChangeOpts(before StandingAuthorizations, in StandingAuthorizations, now time.Time, clearRevoked bool) (StandingAuthorizations, error) {
	if in.Revision != before.Revision {
		return StandingAuthorizations{}, errStandingConflict
	}
	normalizeDelegationTargets(&before)
	if len(in.Authorizations) > 64 {
		return StandingAuthorizations{}, errors.New("at most 64 standing authorizations are allowed")
	}
	baseRevoked := before.RevokedScopes
	if clearRevoked {
		baseRevoked = nil
	}
	out := StandingAuthorizations{Revision: before.Revision + 1, Authorizations: []StandingAuthorization{}, RevokedScopes: slices.Clone(baseRevoked)}
	seen := map[string]bool{}
	normalizeDelegationTargets(&in)
	var added, removed []StandingAuthorization
	for _, grant := range in.Authorizations {
		if err := checkStandingGrant(grant); err != nil {
			return StandingAuthorizations{}, err
		}
		if grant.Conditions == nil {
			grant.Conditions = []string{}
		}
		if grant.ID == "" {
			if grant.Messages != nil && grant.Messages.Delegation != nil {
				if err := agentcomm.ValidDeadline(grant.Messages.Delegation.ExpiresAt, now); err != nil {
					return StandingAuthorizations{}, err
				}
			}
			grant.ID, grant.GrantedAt = "sa_"+randomHex(12), now.UTC()
			added = append(added, grant)
		} else if i := slices.IndexFunc(before.Authorizations, func(old StandingAuthorization) bool { return old.ID == grant.ID }); i < 0 || !reflect.DeepEqual(before.Authorizations[i], grant) {
			return StandingAuthorizations{}, errors.New("existing grant IDs cannot be edited; remove the old grant and add a new one without an ID")
		}
		if seen[grant.ID] {
			return StandingAuthorizations{}, errors.New("duplicate authorization ID")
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
	out.RevokedScopes = cardpolicy.UpdateRevokedScopes(baseRevoked, standingDirPairs(removed), addedDir, nil)
	if len(addedDir) > 0 {
		if err := cardpolicy.CheckRevokedScopeCapacity(out.RevokedScopes, len(standingDirPairs(out.Authorizations))); err != nil {
			return StandingAuthorizations{}, err
		}
	}
	return out, nil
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
		Revision           *int64                   `json:"revision"`
		Authorizations     *[]StandingAuthorization `json:"authorizations"`
		ClearRevokedScopes bool                     `json:"clear_revoked_scopes,omitempty"`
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
	after, err := prepareStandingChangeOpts(before, in, time.Now(), wire.ClearRevokedScopes)
	if err != nil {
		return nil, err
	}
	clearedRevoked := wire.ClearRevokedScopes && len(before.RevokedScopes) > 0
	if reflect.DeepEqual(before.Authorizations, after.Authorizations) && !clearedRevoked {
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
			var lines []string
			messageQuotes := make(map[string]string)
			for _, grant := range added {
				if grant.Messages != nil {
					scope := messageScopeText(l, *grant.Messages)
					lines = append(lines, scope, "")
					messageQuotes[scope+"\n"+grant.Quote] = grant.Quote
				}
			}
			lines = append(lines, group.Title, group.Note)
			for _, f := range group.Fields {
				value := f.Before
				if quote, ok := messageQuotes[value]; ok && f.Label == settings.DiffLabel(l, "added") {
					value = quote
				}
				lines = append(lines, f.Label+" · "+value)
			}
			return strings.Join(lines, "\n")
		}, apply: func(ctx context.Context) (string, error) {
			s.standingMu.Lock()
			defer s.standingMu.Unlock()
			save := after
			baseRevoked := before.RevokedScopes
			if wire.ClearRevokedScopes {
				baseRevoked = nil
			}
			save.RevokedScopes = enrichStandingRevocations(ctx, s, baseRevoked, removed, added)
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
		if !slices.ContainsFunc(before, func(old StandingAuthorization) bool { return reflect.DeepEqual(old, grant) }) {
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
		if s.store() == nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		list, err := s.standingAuthorizations(r.Context())
		if err != nil {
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

func readStandingIdentity(ctx context.Context, s *Service, machine, dir string) (proto.RepositoryIdentity, bool) {
	var out proto.RepositoryIdentity
	if s.call(ctx, machine, "git.status", map[string]any{"cwd": dir, "identity_only": true}, &out) != nil || out.Version != 1 || !path.IsAbs(out.Cwd) {
		return proto.RepositoryIdentity{}, false
	}
	return out, true
}

func enrichStandingRevocations(ctx context.Context, s *Service, base []cardpolicy.RevokedScope, removed, added []StandingAuthorization) []cardpolicy.RevokedScope {
	return cardpolicy.UpdateRevokedScopes(base, standingDirPairs(removed), standingDirPairs(added), func(m, d string) (proto.RepositoryIdentity, bool) { return readStandingIdentity(ctx, s, m, d) })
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

func standingRevocationBlocksTask(ctx context.Context, s *Service, t PlanTask, extra ...string) (bool, int64, error) {
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return true, 0, err
	}
	if len(list.RevokedScopes) == 0 || t.Skipped || t.Machine == "" {
		return false, list.Revision, nil
	}
	return cardpolicy.MatchRevokedScopes(list.RevokedScopes, t.Machine, standingTaskPaths(t, extra...), func(d string) (proto.RepositoryIdentity, bool) { return readStandingIdentity(ctx, s, t.Machine, d) }) != cardpolicy.ScopeNoMatch, list.Revision, nil
}

func standingRevocationBlocksAutoStart(ctx context.Context, s *Service, tasks []PlanTask) (bool, int64) {
	list, err := s.standingAuthorizations(ctx)
	if err != nil || len(list.RevokedScopes) == 0 {
		return err != nil, list.Revision
	}
	for _, t := range tasks {
		if t.Skipped || t.Machine == "" {
			continue
		}
		if cardpolicy.MatchRevokedScopes(list.RevokedScopes, t.Machine, standingTaskPaths(t), func(d string) (proto.RepositoryIdentity, bool) { return readStandingIdentity(ctx, s, t.Machine, d) }) != cardpolicy.ScopeNoMatch {
			return true, list.Revision
		}
	}
	return false, list.Revision
}
