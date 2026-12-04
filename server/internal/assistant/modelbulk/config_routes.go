package modelbulk

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ConfigRoutesHost is the minimal surface modelbulk uses to serve /api/v1/model-config routes through the kernel.
type ConfigRoutesHost interface {
	ModelConfigCatalog(ctx context.Context) (purposes any, providers any, defaultPerm string, err error)
	ModelConfigPurpose(ctx context.Context, id string, probeLocal bool) (purpose any, providers any, defaultPerm string, status int, err error)
	ModelConfigProviderModels(w http.ResponseWriter, r *http.Request)
	UpdateModelConfigPurpose(w http.ResponseWriter, r *http.Request) (status int, err error)
}

type catalogResponse struct {
	DefaultPermissionMode string `json:"default_permission_mode"`
	Providers             any    `json:"providers"`
	Purposes              any    `json:"purposes"`
}

type purposeResponse struct {
	DefaultPermissionMode string `json:"default_permission_mode"`
	Providers             any    `json:"providers"`
	Purpose               any    `json:"purpose"`
}

func (c *Component) registerConfigRoutes(h ConfigRoutesHost) {
	if h == nil {
		return
	}
	c.route("GET /api/v1/model-config", func(w http.ResponseWriter, r *http.Request) {
		purposes, providers, defPerm, err := h.ModelConfigCatalog(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, catalogResponse{Purposes: purposes, Providers: providers, DefaultPermissionMode: defPerm})
	})
	detail := func(w http.ResponseWriter, r *http.Request, probeLocal bool) {
		purpose, providers, defPerm, status, err := h.ModelConfigPurpose(r.Context(), r.PathValue("id"), probeLocal)
		if err != nil {
			apierr.Write(w, status, err)
			return
		}
		apierr.WriteJSON(w, purposeResponse{Purpose: purpose, Providers: providers, DefaultPermissionMode: defPerm})
	}
	c.route("GET /api/v1/model-config/purposes/{id}", func(w http.ResponseWriter, r *http.Request) {
		detail(w, r, false)
	})
	c.route("GET /api/v1/model-config/providers/{id}/models", h.ModelConfigProviderModels)
	update := func(w http.ResponseWriter, r *http.Request) {
		status, err := h.UpdateModelConfigPurpose(w, r)
		if err != nil {
			if status > 0 {
				apierr.Write(w, status, err)
			}
			return
		}
		detail(w, r, false)
	}
	c.route("PATCH /api/v1/model-config/purposes/{id}", update)
	c.route("PUT /api/v1/model-config/purposes/{id}", update)
}

type approvalDisplayChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// MarshalApprovalDisplay encodes the exact approval display JSON for a model profile switch or rollback preview.
func MarshalApprovalDisplay(action, from, to, rollbackID string, fields []string, lookup func(field string) (before, after any, ok bool)) string {
	changes := make([]approvalDisplayChange, 0, len(fields))
	for _, field := range fields {
		if before, after, ok := lookup(field); ok {
			changes = append(changes, approvalDisplayChange{Field: field, Before: before, After: after})
		}
	}
	raw, _ := json.Marshal(struct {
		Action     string                  `json:"action"`
		From       string                  `json:"from"`
		To         string                  `json:"to"`
		RollbackID string                  `json:"rollback_id,omitempty"`
		Changes    []approvalDisplayChange `json:"changes"`
	}{Action: action, From: from, To: to, RollbackID: rollbackID, Changes: changes})
	return string(raw)
}

// DecodeModelPatch strictly decodes a sparse PATCH/PUT /api/v1/model-config/purposes/{id} body.
func DecodeModelPatch(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

// CheckRevision validates that rev is present and non-negative.
func CheckRevision(rev *int64) error {
	if rev == nil || *rev < 0 {
		return i18n.Err("assistant-models.err_revision_required")
	}
	return nil
}

// ClaudeAPIWarning describes a possible account risk for direct Claude API usage outside Claude Code.
func ClaudeAPIWarning(l i18n.Lang, base, model string) string {
	if !strings.Contains(strings.ToLower(model), "claude") && !proto.AnthropicAPI(base) {
		return ""
	}
	return i18n.T(l, "assistant-models.claude_api_warning")
}

type apiRiskResponse struct {
	APIWarning string `json:"api_warning"`
}

// APIRiskHandler previews direct-API warnings before saving or probing without opening secrets.
func APIRiskHandler(
	decode func(http.ResponseWriter, *http.Request, any) error,
	writeErr func(http.ResponseWriter, error, error),
	eval func(ctx context.Context, purpose, provider, bindModel, name, baseURL, model, preset string) string,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Purpose string `json:"purpose"`
			Binding struct {
				Provider string `json:"provider"`
				Model    string `json:"model"`
			} `json:"binding"`
			Name    string `json:"name"`
			BaseURL string `json:"base_url"`
			Model   string `json:"model"`
			Preset  string `json:"preset"`
		}
		if err := decode(w, r, &in); err != nil {
			writeErr(w, err, i18n.Err("assistant-models_probe.err_bad_request"))
			return
		}
		warning := eval(r.Context(), in.Purpose, in.Binding.Provider, in.Binding.Model, in.Name, in.BaseURL, in.Model, in.Preset)
		apierr.WriteJSON(w, apiRiskResponse{APIWarning: warning})
	}
}

const (
	CatalogLookupMaxIDs   = 100
	CatalogLookupMaxIDLen = 200
)

// CatalogLookup answers each trimmed, nonempty id once in request order with enrich(id); empty enrichments are omitted.
func CatalogLookup(ids []string, enrich func(proto.ProviderModel) proto.ProviderModel) ([]proto.ProviderModel, error) {
	if len(ids) > CatalogLookupMaxIDs {
		return nil, i18n.Err("assistant-models_catalog_routes.err_too_many", i18n.Args{"max": CatalogLookupMaxIDs})
	}
	out := []proto.ProviderModel{}
	seen := map[string]bool{}
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if len(id) > CatalogLookupMaxIDLen {
			return nil, i18n.Err("assistant-models_catalog_routes.err_id_too_long", i18n.Args{"max": CatalogLookupMaxIDLen})
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		m := enrich(proto.ProviderModel{ID: id})
		if m.Name == "" && m.ContextWindow == 0 && len(m.Efforts) == 0 && m.DefaultEffort == "" {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

// CatalogLookupHandler serves POST /api/v1/launchers/catalog using the supplied decoder and enricher.
func CatalogLookupHandler(
	decode func(http.ResponseWriter, *http.Request, any) error,
	writeErr func(http.ResponseWriter, error, error),
	enrich func(proto.ProviderModel) proto.ProviderModel,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			IDs []string `json:"ids"`
		}
		if err := decode(w, r, &in); err != nil {
			writeErr(w, err, i18n.Err("assistant-models_catalog_routes.err_bad_request"))
			return
		}
		models, err := CatalogLookup(in.IDs, enrich)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, struct {
			Models []proto.ProviderModel `json:"models"`
		}{models})
	}
}

// RunAssignLoop runs onboarding default assignment across ids, recording assigned vs kept reasons.
func RunAssignLoop(ids []string, failedReason string, assignOne func(id string) (reason string, err error), logf func(string, ...any)) (assigned []string, keptPurposes [][2]string) {
	assigned = []string{}
	for _, id := range ids {
		reason, err := assignOne(id)
		if err != nil {
			logf("launchers: assign %s: %v", id, err)
			reason = failedReason
		}
		if reason != "" {
			keptPurposes = append(keptPurposes, [2]string{id, reason})
			continue
		}
		assigned = append(assigned, id)
	}
	return assigned, keptPurposes
}
