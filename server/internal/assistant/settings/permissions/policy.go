package permissions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/permissionmodel/modelwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// PermissionPolicyKey is the persona_settings and profile member key of the canonical 3+1 permission policy.
const PermissionPolicyKey = "assistant.permission_policy"

// CodePermissionPolicyConfirmRequired is the stable HTTP 400 error code when a 3+1 policy write escalates
// authority without explicit owner confirmation.
const CodePermissionPolicyConfirmRequired = "permission_policy_confirmation_required"

// ErrPermissionPolicyConfirmRequired refuses an unconfirmed 3+1 policy escalation.
var ErrPermissionPolicyConfirmRequired = errors.New("permission policy escalation requires explicit owner confirmation")

// OptionalFlag is a JSON boolean that distinguishes absent from an explicit false in a block patch.
type OptionalFlag struct {
	set, value bool
}

// UnmarshalJSON decodes true or false and rejects an explicit null: absent is the only way to leave a flag unset.
func (f *OptionalFlag) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("confirm_high_risk_changes must be a boolean, not null")
	}
	var value bool
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*f = OptionalFlag{set: true, value: value}
	return nil
}

// Set reports whether the flag was present in the request.
func (f OptionalFlag) Set() bool { return f.set }

// Value returns the decoded boolean.
func (f OptionalFlag) Value() bool { return f.value }

// triggerPolicyPatch replaces the trigger fields it names.
type triggerPolicyPatch struct {
	AutomationTier         *modelwire.AutomationTier       `json:"automation_tier"`
	ExternalTier           *modelwire.ExternalTriggerTier  `json:"external_tier"`
	AutomationRules        *[]modelwire.AutomationRuleSpec `json:"automation_rules"`
	ExternalAllowedActions *[]string                       `json:"external_allowed_actions"`
}

// workspacePolicyPatch replaces the workspace fields it names.
type workspacePolicyPatch struct {
	Tier                   *modelwire.WorkspaceTier `json:"tier"`
	ConfirmHighRiskChanges OptionalFlag             `json:"confirm_high_risk_changes"`
}

// scopeLimitsPatch replaces the scope fields it names.
type scopeLimitsPatch struct {
	PerTransactionCapCents *int64    `json:"per_transaction_cap_cents"`
	DailyCapCents          *int64    `json:"daily_cap_cents"`
	AllowedMerchants       *[]string `json:"allowed_merchants"`
	AllowedChannels        *[]string `json:"allowed_channels"`
	AllowedRecipients      *[]string `json:"allowed_recipients"`
}

// personalDomainPolicyPatch replaces the personal sub-domain fields it names.
type personalDomainPolicyPatch struct {
	Tier  *modelwire.PersonalTier `json:"tier"`
	Scope *scopeLimitsPatch       `json:"scope"`
}

// personalPoliciesPatch replaces the personal sub-domains it names.
type personalPoliciesPatch struct {
	MoneySpending   *personalDomainPolicyPatch `json:"money_spending"`
	HealthPrivacy   *personalDomainPolicyPatch `json:"health_privacy"`
	SpeakingAsOwner *personalDomainPolicyPatch `json:"speaking_as_owner"`
}

// credentialDomainPolicyPatch replaces the credential sub-domain fields it names.
type credentialDomainPolicyPatch struct {
	Tier                *modelwire.CredentialTier `json:"tier"`
	AllowedVaultTargets *[]string                 `json:"allowed_vault_targets"`
}

// credentialPoliciesPatch replaces the credential sub-domains it names.
type credentialPoliciesPatch struct {
	PasswordsLogin         *credentialDomainPolicyPatch `json:"passwords_login"`
	SecondFactor           *credentialDomainPolicyPatch `json:"second_factor"`
	DevicePhysicalLock     *credentialDomainPolicyPatch `json:"device_physical_lock"`
	PolicySettingsMutation *credentialDomainPolicyPatch `json:"policy_settings_mutation"`
}

// permissionPolicyPatch is one explicit preset or block update to the canonical 3+1 policy.
type permissionPolicyPatch struct {
	Preset      *modelwire.PresetName    `json:"preset"`
	Trigger     *triggerPolicyPatch      `json:"trigger"`
	Workspace   *workspacePolicyPatch    `json:"workspace"`
	Personal    *personalPoliciesPatch   `json:"personal"`
	Credentials *credentialPoliciesPatch `json:"credentials"`
}

// parsePermissionPolicyPatch decodes one permission_policy request strictly: unknown members, explicit nulls,
// mixed preset and block writes, and empty objects fail closed.
func parsePermissionPolicyPatch(raw json.RawMessage) (*permissionPolicyPatch, error) {
	if raw == nil {
		return nil, nil
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("invalid permission_policy: value is blank")
	}
	if err := rejectJSONNull(raw); err != nil {
		return nil, fmt.Errorf("invalid permission_policy: %w", err)
	}
	var patch permissionPolicyPatch
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&patch); err != nil {
		return nil, fmt.Errorf("invalid permission_policy: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("invalid permission_policy: trailing data")
	}
	if patch.Preset != nil {
		if patch.Trigger != nil || patch.Workspace != nil || patch.Personal != nil || patch.Credentials != nil {
			return nil, errors.New("permission_policy must name a preset or blocks, not both")
		}
		if !patch.Preset.Selectable() {
			return nil, fmt.Errorf("permission_policy preset %q is not selectable", *patch.Preset)
		}
		return &patch, nil
	}
	if patch.Trigger == nil && patch.Workspace == nil && patch.Personal == nil && patch.Credentials == nil {
		return nil, errors.New("permission_policy must name a preset or at least one block")
	}
	if err := validatePermissionPolicyPatch(&patch); err != nil {
		return nil, err
	}
	return &patch, nil
}

// rejectJSONNull fails when raw carries an explicit null anywhere: null is never a block write or an absent field.
func rejectJSONNull(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var walk func() error
	walk = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch v := tok.(type) {
		case nil:
			return errors.New("null is not allowed")
		case json.Delim:
			switch v {
			case '{':
				for dec.More() {
					if _, err := dec.Token(); err != nil {
						return err
					}
					if err := walk(); err != nil {
						return err
					}
				}
				_, err := dec.Token()
				return err
			case '[':
				for dec.More() {
					if err := walk(); err != nil {
						return err
					}
				}
				_, err := dec.Token()
				return err
			}
		}
		return nil
	}
	if err := walk(); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}

func validatePermissionPolicyPatch(patch *permissionPolicyPatch) error {
	if patch.Trigger != nil {
		if patch.Trigger.AutomationTier == nil && patch.Trigger.ExternalTier == nil &&
			patch.Trigger.AutomationRules == nil && patch.Trigger.ExternalAllowedActions == nil {
			return errors.New("permission_policy trigger block must name at least one field")
		}
		if patch.Trigger.AutomationTier != nil && !patch.Trigger.AutomationTier.Valid() {
			return fmt.Errorf("permission_policy has invalid automation tier %q", *patch.Trigger.AutomationTier)
		}
		if patch.Trigger.ExternalTier != nil && !patch.Trigger.ExternalTier.Valid() {
			return fmt.Errorf("permission_policy has invalid external trigger tier %q", *patch.Trigger.ExternalTier)
		}
	}
	if patch.Workspace != nil {
		if patch.Workspace.Tier == nil && !patch.Workspace.ConfirmHighRiskChanges.Set() {
			return errors.New("permission_policy workspace block must name at least one field")
		}
		if patch.Workspace.Tier != nil && !patch.Workspace.Tier.Valid() {
			return fmt.Errorf("permission_policy has invalid workspace tier %q", *patch.Workspace.Tier)
		}
	}
	if patch.Personal != nil {
		if patch.Personal.MoneySpending == nil && patch.Personal.HealthPrivacy == nil && patch.Personal.SpeakingAsOwner == nil {
			return errors.New("permission_policy personal block must name at least one domain")
		}
		for _, named := range []struct {
			name string
			item *personalDomainPolicyPatch
		}{
			{"money_spending", patch.Personal.MoneySpending},
			{"health_privacy", patch.Personal.HealthPrivacy},
			{"speaking_as_owner", patch.Personal.SpeakingAsOwner},
		} {
			item := named.item
			if item == nil {
				continue
			}
			if item.Tier == nil && item.Scope == nil {
				return fmt.Errorf("permission_policy personal %s must name a tier or scope", named.name)
			}
			if item.Scope != nil && scopeLimitsPatchEmpty(*item.Scope) && item.Tier == nil {
				return fmt.Errorf("permission_policy personal %s scope must name at least one field", named.name)
			}
			if item.Tier != nil && !item.Tier.Valid() {
				return fmt.Errorf("permission_policy has invalid personal tier %q", *item.Tier)
			}
		}
	}
	if patch.Credentials != nil {
		if patch.Credentials.PasswordsLogin == nil && patch.Credentials.SecondFactor == nil &&
			patch.Credentials.DevicePhysicalLock == nil && patch.Credentials.PolicySettingsMutation == nil {
			return errors.New("permission_policy credentials block must name at least one domain")
		}
		for _, named := range []struct {
			name string
			item *credentialDomainPolicyPatch
		}{
			{"passwords_login", patch.Credentials.PasswordsLogin},
			{"second_factor", patch.Credentials.SecondFactor},
			{"device_physical_lock", patch.Credentials.DevicePhysicalLock},
			{"policy_settings_mutation", patch.Credentials.PolicySettingsMutation},
		} {
			item := named.item
			if item == nil {
				continue
			}
			if item.Tier == nil && item.AllowedVaultTargets == nil {
				return fmt.Errorf("permission_policy credential %s must name a tier or allowed vault targets", named.name)
			}
			if item.Tier != nil && !item.Tier.Valid() {
				return fmt.Errorf("permission_policy has invalid credential tier %q", *item.Tier)
			}
		}
	}
	return nil
}

// resolvePermissionPolicy applies patch to current and validates the resulting policy.
func resolvePermissionPolicy(patch permissionPolicyPatch, current modelwire.Policy) (modelwire.Policy, error) {
	if patch.Preset != nil {
		if !patch.Preset.Selectable() {
			return modelwire.Policy{}, fmt.Errorf("permission_policy preset %q is not selectable", *patch.Preset)
		}
		preset, ok := permissionmodel.Preset(*patch.Preset)
		if !ok {
			return modelwire.Policy{}, fmt.Errorf("permission_policy preset %q is unknown", *patch.Preset)
		}
		if err := permissionmodel.ValidatePolicy(preset); err != nil {
			return modelwire.Policy{}, err
		}
		return preset, nil
	}
	next := permissionmodel.ClonePolicy(current)
	if isFullPolicyDocument(patch) {
		next = modelwire.Policy{}
	}
	if patch.Trigger != nil {
		if patch.Trigger.AutomationTier != nil {
			next.Trigger.AutomationTier = *patch.Trigger.AutomationTier
		}
		if patch.Trigger.ExternalTier != nil {
			next.Trigger.ExternalTier = *patch.Trigger.ExternalTier
		}
		if patch.Trigger.AutomationRules != nil {
			next.Trigger.AutomationRules = cloneRules(*patch.Trigger.AutomationRules)
		}
		if patch.Trigger.ExternalAllowedActions != nil {
			next.Trigger.ExternalAllowedActions = slices.Clone(*patch.Trigger.ExternalAllowedActions)
		}
	}
	if patch.Workspace != nil {
		if patch.Workspace.Tier != nil {
			next.Workspace.Tier = *patch.Workspace.Tier
		}
		if patch.Workspace.ConfirmHighRiskChanges.Set() {
			next.Workspace.ConfirmHighRiskChanges = patch.Workspace.ConfirmHighRiskChanges.Value()
		}
	}
	if patch.Personal != nil {
		applyPersonalPatch(&next.Personal.MoneySpending, patch.Personal.MoneySpending)
		applyPersonalPatch(&next.Personal.HealthPrivacy, patch.Personal.HealthPrivacy)
		applyPersonalPatch(&next.Personal.SpeakingAsOwner, patch.Personal.SpeakingAsOwner)
	}
	if patch.Credentials != nil {
		applyCredentialPatch(&next.Credentials.PasswordsLogin, patch.Credentials.PasswordsLogin)
		applyCredentialPatch(&next.Credentials.SecondFactor, patch.Credentials.SecondFactor)
		applyCredentialPatch(&next.Credentials.DevicePhysicalLock, patch.Credentials.DevicePhysicalLock)
		applyCredentialPatch(&next.Credentials.PolicySettingsMutation, patch.Credentials.PolicySettingsMutation)
	}
	if err := permissionmodel.ValidatePolicy(next); err != nil {
		return modelwire.Policy{}, err
	}
	return next, nil
}

func cloneRules(rules []modelwire.AutomationRuleSpec) []modelwire.AutomationRuleSpec {
	out := make([]modelwire.AutomationRuleSpec, len(rules))
	for i, rule := range rules {
		out[i] = rule
		out[i].AllowedActions = slices.Clone(rule.AllowedActions)
		out[i].TargetAllowlist = slices.Clone(rule.TargetAllowlist)
	}
	return out
}

// scopeLimitsPatchEmpty reports whether a scope object names none of the five scope fields.
func scopeLimitsPatchEmpty(scope scopeLimitsPatch) bool {
	return scope.PerTransactionCapCents == nil && scope.DailyCapCents == nil &&
		scope.AllowedMerchants == nil && scope.AllowedChannels == nil && scope.AllowedRecipients == nil
}

// isFullPolicyDocument reports whether patch carries every block and domain of a complete 3+1 policy
// document as serialized by modelwire.Policy. A complete document replaces the stored policy so omitted
// optional members (empty scopes, rules, allowed actions and vault targets) cannot retain stale values.
func isFullPolicyDocument(patch permissionPolicyPatch) bool {
	if patch.Trigger == nil || patch.Trigger.AutomationTier == nil || patch.Trigger.ExternalTier == nil {
		return false
	}
	if patch.Workspace == nil || patch.Workspace.Tier == nil || !patch.Workspace.ConfirmHighRiskChanges.Set() {
		return false
	}
	if patch.Personal == nil || patch.Credentials == nil {
		return false
	}
	for _, item := range []*personalDomainPolicyPatch{
		patch.Personal.MoneySpending, patch.Personal.HealthPrivacy, patch.Personal.SpeakingAsOwner,
	} {
		if item == nil || item.Tier == nil || item.Scope == nil {
			return false
		}
	}
	for _, item := range []*credentialDomainPolicyPatch{
		patch.Credentials.PasswordsLogin, patch.Credentials.SecondFactor,
		patch.Credentials.DevicePhysicalLock, patch.Credentials.PolicySettingsMutation,
	} {
		if item == nil || item.Tier == nil {
			return false
		}
	}
	return true
}

func applyPersonalPatch(dst *modelwire.PersonalDomainPolicy, patch *personalDomainPolicyPatch) {
	if patch == nil {
		return
	}
	if patch.Tier != nil {
		dst.Tier = *patch.Tier
	}
	if patch.Scope == nil {
		return
	}
	if scopeLimitsPatchEmpty(*patch.Scope) {
		dst.Scope = modelwire.ScopeLimits{}
		return
	}
	if patch.Scope.PerTransactionCapCents != nil {
		dst.Scope.PerTransactionCapCents = *patch.Scope.PerTransactionCapCents
	}
	if patch.Scope.DailyCapCents != nil {
		dst.Scope.DailyCapCents = *patch.Scope.DailyCapCents
	}
	if patch.Scope.AllowedMerchants != nil {
		dst.Scope.AllowedMerchants = slices.Clone(*patch.Scope.AllowedMerchants)
	}
	if patch.Scope.AllowedChannels != nil {
		dst.Scope.AllowedChannels = slices.Clone(*patch.Scope.AllowedChannels)
	}
	if patch.Scope.AllowedRecipients != nil {
		dst.Scope.AllowedRecipients = slices.Clone(*patch.Scope.AllowedRecipients)
	}
}

func applyCredentialPatch(dst *modelwire.CredentialDomainPolicy, patch *credentialDomainPolicyPatch) {
	if patch == nil {
		return
	}
	if patch.Tier != nil {
		dst.Tier = *patch.Tier
	}
	if patch.AllowedVaultTargets != nil {
		dst.AllowedVaultTargets = slices.Clone(*patch.AllowedVaultTargets)
	}
}

// PermissionPolicyEscalates reports whether next grants any authority beyond current. It is conservative:
// widening a scope allowlist, adding a cap, adding or changing an automation rule, or lowering a tier never
// passes as a downgrade.
func PermissionPolicyEscalates(current, next modelwire.Policy) bool {
	if workspaceRank(next.Workspace.Tier) > workspaceRank(current.Workspace.Tier) {
		return true
	}
	if current.Workspace.ConfirmHighRiskChanges && !next.Workspace.ConfirmHighRiskChanges {
		return true
	}
	if automationRank(next.Trigger.AutomationTier) > automationRank(current.Trigger.AutomationTier) {
		return true
	}
	if externalRank(next.Trigger.ExternalTier) > externalRank(current.Trigger.ExternalTier) {
		return true
	}
	if addsStrings(current.Trigger.ExternalAllowedActions, next.Trigger.ExternalAllowedActions) {
		return true
	}
	if addsRules(current.Trigger.AutomationRules, next.Trigger.AutomationRules) {
		return true
	}
	if personalEscalates(modelwire.OutwardMoneySpending, current.Personal.MoneySpending, next.Personal.MoneySpending) ||
		personalEscalates(modelwire.OutwardHealthPrivacy, current.Personal.HealthPrivacy, next.Personal.HealthPrivacy) ||
		personalEscalates(modelwire.OutwardSpeakingAsOwner, current.Personal.SpeakingAsOwner, next.Personal.SpeakingAsOwner) {
		return true
	}
	return credentialEscalates(current.Credentials.PasswordsLogin, next.Credentials.PasswordsLogin) ||
		credentialEscalates(current.Credentials.SecondFactor, next.Credentials.SecondFactor) ||
		credentialEscalates(current.Credentials.DevicePhysicalLock, next.Credentials.DevicePhysicalLock) ||
		credentialEscalates(current.Credentials.PolicySettingsMutation, next.Credentials.PolicySettingsMutation)
}

func workspaceRank(t modelwire.WorkspaceTier) int {
	switch t {
	case modelwire.WorkspaceAutoEdit:
		return 1
	case modelwire.WorkspaceFullAccess:
		return 2
	default:
		return 0
	}
}

func automationRank(t modelwire.AutomationTier) int {
	switch t {
	case modelwire.AutomationRuleAllowlist:
		return 1
	case modelwire.AutomationFullDelegation:
		return 2
	default:
		return 0
	}
}

func externalRank(t modelwire.ExternalTriggerTier) int {
	switch t {
	case modelwire.ExternalReadOnlyDraft:
		return 1
	case modelwire.ExternalAllowlisted:
		return 2
	case modelwire.ExternalFullDelegation:
		return 3
	default:
		return 0
	}
}

func personalRank(t modelwire.PersonalTier) int {
	switch t {
	case modelwire.PersonalAskEveryTime:
		return 1
	case modelwire.PersonalAutoWithinScope:
		return 2
	case modelwire.PersonalFullDelegation:
		return 3
	default:
		return 0
	}
}

func credentialRank(t modelwire.CredentialTier) int {
	switch t {
	case modelwire.CredentialOwnerIsolatedOnly:
		return 1
	case modelwire.CredentialManagedVaultAutoFill:
		return 2
	case modelwire.CredentialFullDelegation:
		return 3
	default:
		return 0
	}
}

func addsStrings(current, next []string) bool {
	for _, value := range next {
		if !slices.Contains(current, value) {
			return true
		}
	}
	return false
}

func addsRules(current, next []modelwire.AutomationRuleSpec) bool {
	for _, candidate := range next {
		found := false
		for _, existing := range current {
			if candidate.ID == existing.ID && candidate.Source == existing.Source &&
				slices.Equal(candidate.AllowedActions, existing.AllowedActions) &&
				slices.Equal(candidate.TargetAllowlist, existing.TargetAllowlist) {
				found = true
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

// Cap guard acceptance classes for money_spending scope limits.
const (
	capReject = iota
	capZero
	capPositive
)

// capAcceptanceOf classifies the amount pair accepted by the money_spending cap guard in
// permissionmodel.Evaluate: positive caps accept zero and bounded amounts, zero caps accept only
// zero amount and zero daily spend, and one non-positive cap rejects every target.
func capAcceptanceOf(scope modelwire.ScopeLimits) int {
	per, daily := scope.PerTransactionCapCents, scope.DailyCapCents
	switch {
	case per > 0 && daily > 0:
		return capPositive
	case per <= 0 && daily <= 0:
		return capZero
	default:
		return capReject
	}
}

// capsWiden reports whether next accepts any amount pair that current rejects.
func capsWiden(current, next modelwire.ScopeLimits) bool {
	switch capAcceptanceOf(current) {
	case capReject:
		return capAcceptanceOf(next) != capReject
	case capZero:
		return capAcceptanceOf(next) == capPositive
	default:
		if capAcceptanceOf(next) != capPositive {
			return false
		}
		return next.PerTransactionCapCents > current.PerTransactionCapCents ||
			next.DailyCapCents > current.DailyCapCents
	}
}

// allowlistWidens reports whether changing the applicable allowlists for sub can accept a target
// that current rejects. Adding a pattern can widen matches. Clearing a configured allowlist makes
// the evaluator stop failing closed on targets that omit that field, so it widens whenever another
// applicable allowlist remains configured; clearing every allowlist stays fail-closed.
func allowlistWidens(sub modelwire.OutwardSubDomain, current, next modelwire.ScopeLimits) bool {
	type dimension struct {
		current, next []string
	}
	var dims []dimension
	switch sub {
	case modelwire.OutwardMoneySpending:
		dims = []dimension{
			{current.AllowedMerchants, next.AllowedMerchants},
			{current.AllowedRecipients, next.AllowedRecipients},
		}
	case modelwire.OutwardHealthPrivacy, modelwire.OutwardSpeakingAsOwner:
		dims = []dimension{
			{current.AllowedChannels, next.AllowedChannels},
			{current.AllowedRecipients, next.AllowedRecipients},
		}
	default:
		return true
	}
	otherConfiguredNext := false
	for _, d := range dims {
		if len(d.next) > 0 {
			otherConfiguredNext = true
			break
		}
	}
	for _, d := range dims {
		if addsStrings(d.current, d.next) {
			return true
		}
		if len(d.current) > 0 && len(d.next) == 0 && otherConfiguredNext {
			return true
		}
	}
	return false
}

func personalEscalates(sub modelwire.OutwardSubDomain, current, next modelwire.PersonalDomainPolicy) bool {
	if personalRank(next.Tier) > personalRank(current.Tier) {
		return true
	}
	if next.Tier != modelwire.PersonalAutoWithinScope || current.Tier != modelwire.PersonalAutoWithinScope {
		return false
	}
	if sub == modelwire.OutwardMoneySpending && capsWiden(current.Scope, next.Scope) {
		return true
	}
	return allowlistWidens(sub, current.Scope, next.Scope)
}

func credentialEscalates(current, next modelwire.CredentialDomainPolicy) bool {
	if credentialRank(next.Tier) > credentialRank(current.Tier) {
		return true
	}
	if next.Tier != modelwire.CredentialManagedVaultAutoFill || current.Tier != modelwire.CredentialManagedVaultAutoFill {
		return false
	}
	return addsStrings(current.AllowedVaultTargets, next.AllowedVaultTargets)
}

// ValidatePermissionPolicyHTTP parses permission_policy on PUT/PATCH /api/v1/assistant, resolves it against the
// current canonical policy, validates it, and requires explicit owner confirmation for any authority escalation.
func ValidatePermissionPolicyHTTP(raw json.RawMessage, confirm *bool, current modelwire.Policy) (modelwire.Policy, string, error) {
	patch, err := parsePermissionPolicyPatch(raw)
	if err != nil || patch == nil {
		return modelwire.Policy{}, "", err
	}
	next, err := resolvePermissionPolicy(*patch, current)
	if err != nil {
		return modelwire.Policy{}, "", err
	}
	if PermissionPolicyEscalates(current, next) && (confirm == nil || !*confirm) {
		return modelwire.Policy{}, CodePermissionPolicyConfirmRequired, ErrPermissionPolicyConfirmRequired
	}
	return next, "", nil
}

// ValidatePermissionPolicyHTTPWrite validates permission_policy on PUT/PATCH /api/v1/assistant, rejecting a body that
// also carries legacy permission fields. It returns the stable HTTP error code and error.
func ValidatePermissionPolicyHTTPWrite(raw json.RawMessage, legacyPresent bool, confirm *bool, current modelwire.Policy) (string, error) {
	if legacyPresent {
		return "permission_policy_conflict", errors.New("permission_policy cannot be combined with legacy permission fields")
	}
	_, code, err := ValidatePermissionPolicyHTTP(raw, confirm, current)
	return code, err
}

// ApplyPermissionPolicyRaw resolves raw against the settings' current canonical policy under the profile write lock
// and persists it together with the derived legacy fields older builds read.
func (s *Settings) ApplyPermissionPolicyRaw(raw json.RawMessage, confirmed bool, watch **bool) error {
	patch, err := parsePermissionPolicyPatch(raw)
	if err != nil {
		return err
	}
	if patch == nil {
		return errors.New("permission_policy value is required")
	}
	return s.applyPermissionPolicyPatch(*patch, confirmed, watch)
}

// PermissionPolicyJSON returns the canonical policy blocks as JSON for settings tool reads.
func PermissionPolicyJSON(p modelwire.Policy) (string, error) {
	raw, err := json.Marshal(p)
	return string(raw), err
}

// applyPermissionPolicyPatch resolves patch against the settings' current canonical policy under the profile
// write lock and persists it together with the derived legacy fields older builds read.
func (s *Settings) applyPermissionPolicyPatch(patch permissionPolicyPatch, confirmed bool, watch **bool) error {
	current := s.CurrentPolicy()
	next, err := resolvePermissionPolicy(patch, current)
	if err != nil {
		return err
	}
	if PermissionPolicyEscalates(current, next) && !confirmed {
		return ErrPermissionPolicyConfirmRequired
	}
	s.SetPermissionPolicy(next, watch)
	return nil
}

// PermissionPolicySummary describes a resolved 3+1 policy for settings tool callers and approval cards.
func PermissionPolicySummary(p modelwire.Policy) string {
	preset := permissionmodel.MatchingPreset(p)
	return PermissionPolicyKey + " is " + string(preset) +
		" (workspace " + string(p.Workspace.Tier) +
		", automation " + string(p.Trigger.AutomationTier) +
		", external " + string(p.Trigger.ExternalTier) +
		", personal " + string(p.Personal.MoneySpending.Tier) + "/" + string(p.Personal.HealthPrivacy.Tier) + "/" + string(p.Personal.SpeakingAsOwner.Tier) +
		", credentials " + string(p.Credentials.PasswordsLogin.Tier) + "/" + string(p.Credentials.SecondFactor.Tier) + "/" + string(p.Credentials.DevicePhysicalLock.Tier) + "/" + string(p.Credentials.PolicySettingsMutation.Tier) + ")"
}

// PermissionPolicyToolChange validates an assistant.permission_policy tool write. It returns the resolved policy,
// summary, unchanged flag, owner-only decision class when authority escalates, and nil card (the summary is the card).
func PermissionPolicyToolChange(raw json.RawMessage, current modelwire.Policy, hasStore bool) (
	policy modelwire.Policy, summary string, unchanged bool, class proto.DecisionClass, err error,
) {
	patch, err := parsePermissionPolicyPatch(raw)
	if err != nil {
		return modelwire.Policy{}, "", false, "", err
	}
	if patch == nil {
		return modelwire.Policy{}, "", false, "", errors.New("permission_policy value is required")
	}
	next, err := resolvePermissionPolicy(*patch, current)
	if err != nil {
		return modelwire.Policy{}, "", false, "", err
	}
	if permissionmodel.EqualPolicy(current, next) {
		return next, PermissionPolicyKey + " is unchanged", true, "", nil
	}
	if !hasStore {
		return modelwire.Policy{}, "", false, "", errNoManagerStore
	}
	if PermissionPolicyEscalates(current, next) {
		class = proto.DecisionInPerson
	}
	return next, PermissionPolicySummary(next), false, class, nil
}

// ProjectLegacyState derives the canonical 3+1 projection and migration state from legacy stored permission fields
// with the canonical migration mapper. It never silently escalates.
func ProjectLegacyState(explicitTier, defaultMode, orchestrationPolicy string, reversible, parkWatch *bool) (modelwire.PolicyProjection, modelwire.PermissionMigrationView) {
	snapshot := modelwire.LegacySnapshot{
		PermissionTier:        explicitTier,
		DefaultPermissionMode: defaultMode,
		OrchestrationPolicy:   orchestrationPolicy,
	}
	if reversible != nil {
		if *reversible {
			snapshot.AutoReversible = modelwire.OptionalBoolTrue
		} else {
			snapshot.AutoReversible = modelwire.OptionalBoolFalse
		}
	}
	result := permissionmodel.MigrateLegacy(snapshot)
	source := modelwire.MigrationSourceLegacyMigration
	if result.LegacyMixed {
		source = modelwire.MigrationSourceLegacyMixed
	}
	return modelwire.PolicyProjection{Preset: permissionmodel.MatchingPreset(result.Policy), Policy: result.Policy},
		modelwire.PermissionMigrationView{
			Source: source, LegacyMixed: result.LegacyMixed,
			ReconciliationRequired: result.ReconciliationRequired, Reasons: result.Reasons, Warnings: result.Warnings,
		}
}

// ProjectStoredPolicy projects an explicitly stored canonical 3+1 policy, falling back to legacy migration with a
// reconciliation warning when the stored document is invalid.
func ProjectStoredPolicy(stored *modelwire.Policy, explicitTier, defaultMode, orchestrationPolicy string, reversible, parkWatch *bool) (modelwire.PolicyProjection, modelwire.PermissionMigrationView) {
	if stored != nil {
		if err := permissionmodel.ValidatePolicy(*stored); err == nil {
			policy := permissionmodel.ClonePolicy(*stored)
			return modelwire.PolicyProjection{Preset: permissionmodel.MatchingPreset(policy), Policy: policy},
				modelwire.PermissionMigrationView{Source: modelwire.MigrationSourceExplicitPolicy}
		}
	}
	projection, migration := ProjectLegacyState(explicitTier, defaultMode, orchestrationPolicy, reversible, parkWatch)
	if stored != nil {
		migration.Source = modelwire.MigrationSourceInvalidStoredPolicy
		migration.LegacyMixed = false
		migration.ReconciliationRequired = true
		migration.Warnings = append(slices.Clone(migration.Warnings), "stored permission_policy is invalid; legacy migration applied")
	}
	return projection, migration
}

func init() {
	describe.Setting("", modapi.Setting{Key: PermissionPolicyKey, Meta: &modapi.SettingMeta{
		Title: "3+1 permission policy",
		About: "Persona's canonical 3+1 permission policy: trigger trust axis, workspace and device track, outward and personal domains, " +
			"and credentials and sovereignty. Writes accept one of the three presets or explicit block updates. Escalating authority " +
			"requires explicit owner confirmation; legacy permission_tier and orchestration_policy stay readable for rolling upgrades.",
		Value: `{"preset":"strict_control|developer_velocity|full_custody"} or {"trigger":{...},"workspace":{...},"personal":{...},"credentials":{...}}`,
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "policy:custom",
	}})
}
