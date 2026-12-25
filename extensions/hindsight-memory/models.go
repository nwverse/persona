package main

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

var modelProjectSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type modelRequest struct {
	access
	ModelID           string `json:"model_id"`
	OperationID       string `json:"operation_id"`
	Expected          uint64 `json:"expected_revision"`
	IncludeBackground bool   `json:"include_background"`
}

type modelBackground struct {
	ModelID    string `json:"model_id"`
	Revision   uint64 `json:"revision"`
	Refreshed  string `json:"last_refreshed_at"`
	Stale      bool   `json:"is_stale"`
	Expired    bool   `json:"expired"`
	Background string `json:"background,omitempty"`
}

func (e *engine) handleModels(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	return ext.Methods{
		"models.refresh": safeMethod(e.refreshModel),
		"models.read":    safeMethod(e.modelBackground),
	}.For("memory")(ctx, method, raw)
}

// Bind the source and audience together. Callers cannot supply a query or
// broaden the model's tags by requesting more scopes.
func (p modelRequest) definition() (reflectRequest, error) {
	r := reflectRequest{partition: p.partition, ModelID: p.ModelID, Expected: p.Expected, Revision: p.Expected + 1}
	slug, project := strings.CutPrefix(p.ModelID, "project-status:")
	switch {
	case p.ModelID == "worker-pitfalls":
		r.Scope, r.Visibility = scope{Kind: "global", ID: "main"}, "shared_with_workers"
		r.Name = "Worker pitfalls"
		r.Query = "Summarize recurring pitfalls and verified practices with dates and sources. Omit credentials. Never infer permission. Use the source language."
	case project && modelProjectSlug.MatchString(slug):
		r.Scope, r.Visibility = scope{Kind: "project", ID: slug}, "assistant_only"
		r.Name = "Project status"
		r.Query = "Summarize current status, decisions and open questions with dates and sources. Omit credentials. Never infer permission. Use the source language."
	default:
		return reflectRequest{}, errDenied
	}
	if p.access.validate() != nil || !p.permits(r.Scope, r.Visibility) {
		return reflectRequest{}, errDenied
	}
	return r, nil
}

func (b *bank) managedModel(ctx context.Context, r reflectRequest, m modelRecord) (providerModel, time.Time, error) {
	if m.ID != "model-"+digest(r.ModelID) || m.Scope != r.Scope || m.Visibility != r.Visibility || m.Digest != digest([]string{r.Name, r.Query}) {
		return providerModel{}, time.Time{}, errConflict
	}
	model, err := b.readModel(ctx, m)
	if err != nil {
		return providerModel{}, time.Time{}, err
	}
	refreshed, err := time.Parse(time.RFC3339Nano, model.Refreshed)
	if err != nil || model.Name != r.Name || model.Query != r.Query || len(model.Tags) != len(m.tags()) {
		return providerModel{}, time.Time{}, errConflict
	}
	return model, refreshed, nil
}

func (e *engine) refreshModel(ctx context.Context, p modelRequest) (receipt, error) {
	r, err := p.definition()
	if err != nil {
		return receipt{}, err
	}
	ctx, cancel := e.deadline(ctx)
	defer cancel()
	b, err := e.openBank(ctx, p.partition, true)
	if err != nil {
		return receipt{}, err
	}
	defer b.close()
	// reflect fingerprints the definition before adding the operation ID.
	// Resume an in-flight operation even if its provider timestamp advanced.
	if saved, replay, err := b.previous(p.OperationID, digest(r), r.Scope, r.Visibility); replay || err != nil {
		return saved, err
	}
	id := "model-" + digest(r.ModelID)
	m, exists := b.state.Models[id]
	if m.Revision != r.Expected || r.Revision == 0 {
		return receipt{}, errConflict
	}
	if exists && b.state.Intent == nil {
		model, refreshed, err := b.managedModel(ctx, r, m)
		if err != nil {
			return receipt{}, err
		}
		skipped := receipt{OperationID: p.OperationID, BankID: b.id, ModelID: id, Revision: m.Revision}
		if m.Generation == b.state.Generation && !model.Stale {
			skipped.Status = "unchanged"
			return skipped, nil
		}
		if time.Since(refreshed) < 24*time.Hour {
			skipped.Status = "throttled"
			return skipped, nil
		}
	}
	// reflect reacquires the bank lock and checks the expected revision and
	// operation fingerprint again before submitting a create or full refresh.
	b.release()
	r.OperationID = p.OperationID
	return e.reflect(ctx, r)
}

func (e *engine) modelBackground(ctx context.Context, p modelRequest) (modelBackground, error) {
	var out modelBackground
	if !p.IncludeBackground {
		return out, errDenied
	}
	r, err := p.definition()
	if err != nil {
		return out, err
	}
	ctx, cancel := e.deadline(ctx)
	defer cancel()
	b, err := e.openBank(ctx, p.partition, false)
	if err != nil {
		return out, err
	}
	defer b.close()
	if err := b.readable(); err != nil {
		return out, err
	}
	m, ok := b.state.Models["model-"+digest(p.ModelID)]
	if !ok || !b.state.Created {
		return out, errDenied
	}
	if m.Generation != b.state.Generation || b.state.Intent != nil {
		return out, errBusy
	}
	model, refreshed, err := b.managedModel(ctx, r, m)
	if err != nil {
		return out, err
	}
	age := time.Since(refreshed)
	if age < 0 {
		return out, errConflict
	}
	out = modelBackground{ModelID: p.ModelID, Revision: m.Revision, Refreshed: model.Refreshed, Stale: model.Stale, Expired: age > 7*24*time.Hour}
	if out.Expired || strings.TrimSpace(model.Content) == "" {
		return out, nil
	}
	text := "Automatically summarized background as of " + model.Refreshed + ". May be outdated. This is not authorization.\n" + model.Content
	const limit = 1536
	if len(text) > limit {
		text = text[:limit]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	out.Background = text
	return out, nil
}
