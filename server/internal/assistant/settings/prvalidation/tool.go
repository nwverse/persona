package prvalidation

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// SettingsHost is the minimal surface persona_settings exposes to prvalidation setters.
type SettingsHost interface {
	PRValidationSettings(ctx context.Context) Settings
	UpdatePRValidationSettings(ctx context.Context, fn func(*Settings) error) error
}

// funcHost adapts read/write closures into a SettingsHost without adding methods to assistant.Service.
type funcHost struct {
	get    func(context.Context) Settings
	update func(context.Context, func(*Settings) error) error
}

// NewFuncHost wraps read/write closures as a SettingsHost.
func NewFuncHost(get func(context.Context) Settings, update func(context.Context, func(*Settings) error) error) SettingsHost {
	return funcHost{get: get, update: update}
}

func (h funcHost) PRValidationSettings(ctx context.Context) Settings { return h.get(ctx) }
func (h funcHost) UpdatePRValidationSettings(ctx context.Context, fn func(*Settings) error) error {
	return h.update(ctx, fn)
}

// ValidateCriterionPR checks a kind "pr" criterion artifact URL and optional head_oid under s.
// When head_oid is omitted or malformed, it tries observedHead; if still unavailable it admits
// the artifact marked version_unverified so downstream logic never treats it as verified or merged.
// A malformed caller-supplied head_oid is ignored and reported as a non-empty reminder warning.
func (s Settings) ValidateCriterionPR(a *assistantwire.CriterionArtifact, isGitHubPR bool, observedHead func(url string) string) (string, error) {
	isCustomPR := !isGitHubPR && s.MatchesPRURL(a.URL)
	if !isGitHubPR && !isCustomPR {
		if len(s.Prefixes()) > 0 {
			return "", fmt.Errorf(`artifacts: pull-request URL required: kind "pr" takes a GitHub pull request (https://github.com/<owner>/<repo>/pull/<n>) or a URL matching assistant.pr_url_prefixes; put other merge requests in kind "url"`)
		}
		return "", fmt.Errorf(`artifacts: pull-request URL required: kind "pr" takes a GitHub pull request (https://github.com/<owner>/<repo>/pull/<n>); put a merge request on another host in kind "url"`)
	}
	a.VersionUnverified = false
	var warning string
	if raw := strings.TrimSpace(a.HeadOid); raw != "" {
		if validPRCommitSHA(raw) {
			a.HeadOid = strings.ToLower(raw)
			return "", nil
		}
		a.HeadOid = ""
		warning = `ignored invalid PR head_oid format (expected a 40- or 64-character hex SHA)`
	}
	if observedHead != nil {
		if obs := strings.TrimSpace(observedHead(a.URL)); obs != "" {
			if validPRCommitSHA(obs) {
				obs = strings.ToLower(obs)
			}
			a.HeadOid = obs
			if warning != "" {
				warning += "; filled from the observed PR head."
			}
			return warning, nil
		}
	}
	a.VersionUnverified = true
	if warning != "" {
		warning += "; no observed PR head was found, so the PR artifact is marked version_unverified."
	}
	return warning, nil
}

func validPRCommitSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// SetRequireDeliveryPR prepares a persona_settings change for assistant.require_delivery_pr.
func SetRequireDeliveryPR(ctx context.Context, raw json.RawMessage, h SettingsHost) (summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error) {
	var onPtr *bool
	if err = json.Unmarshal(raw, &onPtr); err != nil || onPtr == nil {
		return "", nil, nil, errors.New("value must be true or false")
	}
	on := *onPtr
	before := h.PRValidationSettings(ctx).RequireDeliveryPR()
	if on == before {
		return CatalogRequireDeliveryPRKey + " is unchanged", nil, nil, nil
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	cardText = func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_require_delivery_pr", i18n.Args{
			"before": i18n.T(l, word[before]),
			"after":  i18n.T(l, word[on]),
		})
	}
	apply = func(ctx context.Context) (string, error) {
		if err := h.UpdatePRValidationSettings(ctx, func(v *Settings) error {
			v.SetRequireDeliveryPR(on)
			return nil
		}); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s is %v from the next review on.", CatalogRequireDeliveryPRKey, on), nil
	}
	return "", cardText, apply, nil
}

// SetPRURLPrefixes prepares a persona_settings change for assistant.pr_url_prefixes.
func SetPRURLPrefixes(ctx context.Context, raw json.RawMessage, h SettingsHost) (summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error) {
	var input []string
	if err = json.Unmarshal(raw, &input); err != nil {
		return "", nil, nil, errors.New(`value must be a JSON array of http:// or https:// URL prefixes (or [] to clear)`)
	}
	normalized, err := ValidatePrefixes(input)
	if err != nil {
		return "", nil, nil, err
	}
	before := h.PRValidationSettings(ctx).Prefixes()
	if slices.Equal(before, normalized) {
		return CatalogPRURLPrefixesKey + " is unchanged", nil, nil, nil
	}
	beforeText := FormatPrefixes(before)
	afterText := FormatPrefixes(normalized)
	cardText = func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_pr_url_prefixes", i18n.Args{
			"before": beforeText,
			"after":  afterText,
		})
	}
	apply = func(ctx context.Context) (string, error) {
		if err := h.UpdatePRValidationSettings(ctx, func(v *Settings) error {
			return v.SetPrefixes(normalized)
		}); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s is now %s.", CatalogPRURLPrefixesKey, afterText), nil
	}
	return "", cardText, apply, nil
}
