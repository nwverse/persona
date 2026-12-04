package modelbulk

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// forbiddenProfileFields are credential, secret, and endpoint keys that model profile and bulk endpoints never accept.
var forbiddenProfileFields = map[string]bool{
	"api_key":        true,
	"key":            true,
	"key_sealed":     true,
	"headers":        true,
	"headers_sealed": true,
	"env":            true,
	"env_sealed":     true,
	"base_url":       true,
	"token":          true,
	"secret":         true,
	"password":       true,
	"auth":           true,
	"proxy":          true,
	"no_proxy":       true,
}

// CheckForbiddenObjectKeys rejects credential or endpoint keys inside a JSON object.
func CheckForbiddenObjectKeys(obj map[string]json.RawMessage) error {
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		if forbiddenProfileFields[strings.ToLower(k)] {
			return i18n.Err("assistant-model_profiles.err_forbidden_field", i18n.Args{"field": k})
		}
	}
	return nil
}

// CheckForbiddenProfilePayload rejects credential or endpoint keys at top level or inside purposes/launchers/tiers.
func CheckForbiddenProfilePayload(top map[string]json.RawMessage) error {
	if err := CheckForbiddenObjectKeys(top); err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(top)) {
		if !strings.EqualFold(key, "purposes") && !strings.EqualFold(key, "launchers") && !strings.EqualFold(key, "tiers") {
			continue
		}
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(top[key], &entries); err != nil || entries == nil {
			continue // non-object shapes fail type decoding cleanly in json.Unmarshal
		}
		for _, entryKey := range slices.Sorted(maps.Keys(entries)) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(entries[entryKey], &fields); err != nil || fields == nil {
				continue
			}
			if err := CheckForbiddenObjectKeys(fields); err != nil {
				return err
			}
		}
	}
	return nil
}

// DecodeSingleJSONObject reads at most limit bytes and decodes exactly one JSON object into dst, rejecting non-object
// values, malformed JSON, and trailing tokens.
func DecodeSingleJSONObject(w http.ResponseWriter, r *http.Request, dst any, limit int64, optional bool, checkObject func(map[string]json.RawMessage) error) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return err
	}
	if optional && len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var top map[string]json.RawMessage
	if err := dec.Decode(&top); err != nil {
		return err
	}
	if top == nil {
		return errors.New("request body must be a JSON object")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("unexpected trailing data after JSON body")
	}
	if checkObject != nil {
		if err := checkObject(top); err != nil {
			return err
		}
	}
	return json.Unmarshal(raw, dst)
}

// DeleteRevision parses the optional ?revision= query parameter of model profile delete endpoints.
func DeleteRevision(r *http.Request) (*int64, error) {
	q := r.URL.Query().Get("revision")
	if q == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(q, 10, 64)
	if err != nil || n < 0 {
		return nil, i18n.Err("assistant-models.err_revision_required")
	}
	return &n, nil
}

// RequestActor identifies who triggered a model bulk/profile change from hub-set headers.
func RequestActor(r *http.Request) (kind, name string) {
	if name := strings.TrimSpace(r.Header.Get(assistantwire.DeviceNameHeader)); name != "" {
		return "device", name
	}
	return "hub", ""
}

// ValidProfileValue reports whether v is trimmed, single-line, NUL-free, and within maxBytes.
func ValidProfileValue(v string, maxBytes int) bool {
	return v == strings.TrimSpace(v) && !strings.ContainsAny(v, "\r\n\t\x00") && len(v) <= maxBytes
}

// CanonicalCandidatePolicy normalizes a tier candidate policy ("pace" and "" normalize to "").
func CanonicalCandidatePolicy(v string) (string, bool) {
	switch strings.TrimSpace(v) {
	case "", "pace":
		return "", true
	case "ordered":
		return "ordered", true
	default:
		return "", false
	}
}

// SeededTierAliases returns legacy aliases for seeded core/dev tiers.
func SeededTierAliases(name string) []string {
	switch name {
	case "core":
		return []string{"strong"}
	case "dev":
		return []string{"standard"}
	default:
		return nil
	}
}

// CandidateWhere formats the validation location for a tier candidate.
func CandidateWhere(name string, index int) string {
	if index == 0 {
		return name
	}
	return name + " #" + strconv.Itoa(index+1)
}

// ProfileEffortErr formats an invalid effort error for model profiles.
func ProfileEffortErr(where, effort string, levels []string) error {
	return i18n.Err("assistant-model_profiles.err_effort", i18n.Args{"where": where, "effort": effort, "levels": strings.Join(levels, " / ")})
}

// ProfilePermissionModeErr formats an invalid permission mode error for model profiles.
func ProfilePermissionModeErr(where, mode string, modes []string) error {
	return i18n.Err("assistant-model_profiles.err_permission_mode", i18n.Args{"where": where, "mode": mode, "modes": strings.Join(modes, " / ")})
}

// ParseCandidatePolicyFields returns which tiers in a profile JSON payload explicitly carried candidate_policy.
func ParseCandidatePolicyFields(data []byte) (map[string]bool, error) {
	var raw struct {
		Tiers map[string]map[string]json.RawMessage `json:"tiers"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for name, fields := range raw.Tiers {
		if _, ok := fields["candidate_policy"]; ok {
			out[name] = true
		}
	}
	return out, nil
}
