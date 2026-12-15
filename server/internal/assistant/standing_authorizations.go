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

const standingAuthorizationsKey, standingRevokedKey = "assistant.standing_authorizations", "assistant.standing_authorizations_revoked"

var errStandingConflict = errors.New("standing authorizations changed; read the current revision and try again")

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

// StandingAuthorizations keeps the revision even after all grants are revoked.
type StandingAuthorizations struct {
	Revision       int64                   `json:"revision"`
	Authorizations []StandingAuthorization `json:"authorizations"`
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
	cwd = path.Clean(cwd)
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
	if in.Revision != before.Revision {
		return StandingAuthorizations{}, errStandingConflict
	}
	normalizeDelegationTargets(&before)
	if len(in.Authorizations) > 64 {
		return StandingAuthorizations{}, errors.New("at most 64 standing authorizations are allowed")
	}
	out := StandingAuthorizations{Revision: before.Revision + 1, Authorizations: []StandingAuthorization{}}
	seen := map[string]bool{}
	normalizeDelegationTargets(&in)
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
		} else {
			i := slices.IndexFunc(before.Authorizations, func(old StandingAuthorization) bool { return old.ID == grant.ID })
			if i < 0 || !reflect.DeepEqual(before.Authorizations[i], grant) {
				return StandingAuthorizations{}, errors.New("existing grant IDs cannot be edited; remove the old grant and add a new one without an ID")
			}
		}
		if seen[grant.ID] {
			return StandingAuthorizations{}, errors.New("duplicate authorization ID")
		}
		seen[grant.ID] = true
		out.Authorizations = append(out.Authorizations, grant)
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
		Revision       *int64                   `json:"revision"`
		Authorizations *[]StandingAuthorization `json:"authorizations"`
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
	after, err := prepareStandingChange(before, in, time.Now())
	if err != nil {
		return nil, err
	}
	if reflect.DeepEqual(before.Authorizations, after.Authorizations) {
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
		return standingAuthorizationCard(l, removed, added, names)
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
			if err := s.saveStandingAuthorizations(ctx, before.Revision, after); err != nil {
				if errors.Is(err, errStandingConflict) {
					return "", fmt.Errorf("%w: %w", approvalops.ErrStale, err)
				}
				return "", err
			}
			recordRevokedStanding(ctx, s.store(), removed)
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
		i := slices.IndexFunc(before.Authorizations, func(grant StandingAuthorization) bool { return grant.ID == r.PathValue("id") })
		if i >= 0 {
			after := StandingAuthorizations{Revision: before.Revision + 1, Authorizations: slices.Delete(slices.Clone(before.Authorizations), i, i+1)}
			if err := s.saveStandingAuthorizations(r.Context(), before.Revision, after); err != nil {
				s.logf("standing authorizations: revoke: %v", err)
				status, key := http.StatusServiceUnavailable, "http-status.unavailable"
				if errors.Is(err, errStandingConflict) {
					status, key = http.StatusConflict, "assistant-standing_authorizations.conflict"
				}
				apierr.Write(w, status, i18n.Err(key))
				return
			}
			recordRevokedStanding(r.Context(), s.store(), before.Authorizations[i:i+1])
			before = after
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "revision": before.Revision})
	})
}

func recordRevokedStanding(ctx context.Context, st Store, removed []StandingAuthorization) {
	if st == nil {
		return
	}
	var scopes []string
	_, _ = st.Setting(ctx, standingRevokedKey, &scopes)
	changed := false
	for _, g := range removed {
		if g.Messages == nil {
			var added bool
			if scopes, added = cardpolicy.AppendRevokedStandingScope(scopes, g.MachineID, g.Directory); added {
				changed = true
			}
		}
	}
	if changed {
		_ = st.PutSetting(ctx, standingRevokedKey, scopes)
	}
}

func standingBlocksAutoStart(ctx context.Context, s *Service, tasks []PlanTask) bool {
	list, err := s.standingAuthorizations(ctx)
	var revoked []string
	if err != nil || list.Revision > 0 && len(list.Authorizations) == 0 {
		return true
	}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, standingRevokedKey, &revoked); err != nil {
			return true
		}
	}
	match := func(m, g, d string) (bool, error) { return s.standingScopeMatches(ctx, m, g, d) }
	for _, t := range tasks {
		for _, dir := range []string{t.Cwd, taskRunDir(t)} {
			if !t.Skipped {
				if grants, err := s.standingForDirectory(ctx, t.Machine, dir); err != nil || len(grants) > 0 || cardpolicy.MatchesRevokedStanding(revoked, t.Machine, dir, match) {
					return true
				}
			}
		}
	}
	return false
}
