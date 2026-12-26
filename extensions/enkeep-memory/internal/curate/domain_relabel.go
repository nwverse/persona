package curate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	CurrentDomainRelabelVersion = 1
	domainRelabelMappingVersion = 1
	defaultRelabelBatchSize     = 20
)

// DomainRelabelChange records one reversible domain/category update for a single entry.
type DomainRelabelChange struct {
	ID             string           `json:"id"`
	Stage          string           `json:"stage"` // rule | model
	Reason         string           `json:"reason"`
	PrevDomain     string           `json:"prev_domain"`
	NewDomain      string           `json:"new_domain"`
	PrevSensitive  string           `json:"prev_sensitive,omitempty"`
	NewSensitive   string           `json:"new_sensitive,omitempty"`
	PrevCategories []entry.Category `json:"prev_categories,omitempty"`
	NewCategories  []entry.Category `json:"new_categories,omitempty"`
}

// DomainRelabelMapping is the reversible pre-mutation snapshot written before applying changes.
type DomainRelabelMapping struct {
	Version            int                   `json:"version"`
	CreatedAt          string                `json:"created_at"`
	PrevRelabelVersion int                   `json:"prev_relabel_version"`
	NewRelabelVersion  int                   `json:"new_relabel_version"`
	Changes            []DomainRelabelChange `json:"changes"`
}

// DomainRelabelOptions configures an offline stock relabel pass.
type DomainRelabelOptions struct {
	DryRun       bool
	BatchSize    int
	Limit        int
	Effort       string
	MarkComplete bool
	MappingPath  string
	CachePath    string
	Model        model.Model
	Now          func() time.Time
}

// DomainRelabelReport is the content-free summary returned by RelabelDomains.
type DomainRelabelReport struct {
	DryRun             bool   `json:"dry_run"`
	Scanned            int    `json:"scanned"`
	RuleChanges        int    `json:"rule_changes"`
	ModelCandidates    int    `json:"model_candidates"`
	ModelBatches       int    `json:"model_batches"`
	ModelCacheHits     int    `json:"model_cache_hits"`
	ModelChanges       int    `json:"model_changes"`
	TotalChanges       int    `json:"total_changes"`
	ToLife             int    `json:"to_life"`
	ToHealth           int    `json:"to_health"`
	PrevRelabelVersion int    `json:"prev_relabel_version"`
	NewRelabelVersion  int    `json:"new_relabel_version"`
	MappingPath        string `json:"mapping_path,omitempty"`
	Applied            bool   `json:"applied"`
}

type relabelDecision struct {
	Domain   string `json:"domain"`
	Category string `json:"category,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

const domainRelabelSystemPrompt = `Classify each memory item strictly by its own content (never by channel or coding session):
- "health": body metrics/wearables (heart rate, HRV, SpO2, blood pressure, sleep), symptoms, diagnoses, medication, medical visits/exams.
- "life": personal non-work matters (visas/passports/legal IDs, family/partner/home/real estate, personal car/dining/travel/finance, personal creative writing/fiction/cultural hobbies).
- "work": engineering, software projects, company business, team collaboration, tools, workflows.
Return JSON {"results":[{"id":"...","domain":"work|life|health","category":""|"health"|"legal_id"|"relationships"|"finance"|"emotion","reason":"short tag"}]}.`

var domainRelabelSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["results"],"properties":{"results":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["id","domain"],"properties":{"id":{"type":"string"},"domain":{"type":"string","enum":["work","life","health"]},"category":{"type":"string","enum":["","health","legal_id","relationships","finance","emotion"]},"reason":{"type":"string"}}}}}}`)

// RelabelDomains runs Stage 1 (deterministic structural rules) then optional Stage 2 (batched model review).
// Writes the reversible 0600 mapping file before mutating st; idempotent on repeat runs; DryRun never mutates st.
func RelabelDomains(ctx context.Context, st *store.State, opts DomainRelabelOptions) (DomainRelabelReport, DomainRelabelMapping, error) {
	var rep DomainRelabelReport
	if st == nil {
		return rep, DomainRelabelMapping{}, errors.New("nil state")
	}
	nowFn, batchSize := opts.Now, opts.BatchSize
	if nowFn == nil {
		nowFn = time.Now
	}
	if batchSize <= 0 {
		batchSize = defaultRelabelBatchSize
	}
	rep.DryRun = opts.DryRun
	rep.PrevRelabelVersion, rep.NewRelabelVersion = st.DomainRelabelVersion, st.DomainRelabelVersion
	if opts.MarkComplete && st.DomainRelabelVersion < CurrentDomainRelabelVersion {
		rep.NewRelabelVersion = CurrentDomainRelabelVersion
	}

	ids := sortedKeys(st.Entries)
	planned := make(map[string]DomainRelabelChange)
	var modelPool []*entry.Entry
	for _, id := range ids {
		e := st.Entries[id]
		if e == nil || !e.Live() {
			continue
		}
		rep.Scanned++
		if entry.IsGuardrailExempt(e) && entry.CanExemptGuardrail(e) {
			continue
		}
		if ch, ok := planStructuralRelabel(e); ok {
			planned[id] = ch
			rep.RuleChanges++
		} else if strings.EqualFold(strings.TrimSpace(e.Domain), entry.Work) &&
			(e.Facet == entry.Persona || e.Facet == entry.World || e.Facet == entry.Workflow) {
			modelPool = append(modelPool, e)
		}
	}

	rep.ModelCandidates = len(modelPool)
	if opts.Model != nil && len(modelPool) > 0 {
		if err := runModelRelabelStage(ctx, modelPool, opts, batchSize, planned, &rep); err != nil {
			return rep, DomainRelabelMapping{}, err
		}
	}

	changes := make([]DomainRelabelChange, 0, len(planned))
	for _, id := range ids {
		if ch, ok := planned[id]; ok {
			changes = append(changes, ch)
			if ch.NewDomain == entry.Life {
				rep.ToLife++
			} else if ch.NewDomain == entry.Health {
				rep.ToHealth++
			}
		}
	}
	rep.TotalChanges = len(changes)
	mapping := DomainRelabelMapping{
		Version: domainRelabelMappingVersion, CreatedAt: nowFn().UTC().Format(time.RFC3339),
		PrevRelabelVersion: rep.PrevRelabelVersion, NewRelabelVersion: rep.NewRelabelVersion,
		Changes: changes,
	}
	if opts.MappingPath != "" {
		if err := writeJSONAtomic0600(opts.MappingPath, mapping); err != nil {
			return rep, mapping, fmt.Errorf("write relabel mapping: %w", err)
		}
		rep.MappingPath = opts.MappingPath
	}
	if opts.DryRun || (len(changes) == 0 && st.DomainRelabelVersion == rep.NewRelabelVersion) {
		return rep, mapping, nil
	}
	for _, ch := range changes {
		if e := st.Entries[ch.ID]; e != nil {
			e.Domain, e.Sensitive, e.Categories = ch.NewDomain, ch.NewSensitive, slices.Clone(ch.NewCategories)
		}
	}
	st.DomainRelabelVersion = rep.NewRelabelVersion
	rep.Applied = true
	return rep, mapping, nil
}

func runModelRelabelStage(ctx context.Context, pool []*entry.Entry, opts DomainRelabelOptions, batchSize int, planned map[string]DomainRelabelChange, rep *DomainRelabelReport) error {
	if opts.Limit > 0 && len(pool) > opts.Limit {
		pool = pool[:opts.Limit]
	}
	cache := map[string]relabelDecision{}
	if opts.CachePath != "" {
		if raw, err := os.ReadFile(opts.CachePath); err == nil {
			_ = json.Unmarshal(raw, &cache)
		}
	}
	var pending []*entry.Entry
	hashes := make(map[string]string, len(pool))
	cacheDirty := false
	for _, e := range pool {
		h := relabelContentHash(e)
		hashes[e.ID] = h
		if dec, ok := cache[h]; ok {
			rep.ModelCacheHits++
			if ch, ok := planModelRelabel(e, dec); ok {
				planned[e.ID] = ch
				rep.ModelChanges++
			}
		} else {
			pending = append(pending, e)
		}
	}
	for i := 0; i < len(pending); i += batchSize {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		batch := pending[i:min(i+batchSize, len(pending))]
		decs, err := callDomainRelabelBatch(ctx, opts.Model, batch, opts.Effort)
		if err != nil {
			return err
		}
		rep.ModelBatches++
		for _, e := range batch {
			dec, ok := decs[e.ID]
			if !ok {
				dec = relabelDecision{Domain: entry.Work, Reason: "unchanged"}
			}
			cache[hashes[e.ID]] = dec
			cacheDirty = true
			if ch, ok := planModelRelabel(e, dec); ok {
				planned[e.ID] = ch
				rep.ModelChanges++
			}
		}
	}
	if !opts.DryRun && cacheDirty && opts.CachePath != "" {
		if err := writeJSONAtomic0600(opts.CachePath, cache); err != nil {
			return fmt.Errorf("write relabel cache: %w", err)
		}
	}
	return nil
}

// RollbackDomainRelabel restores exact entry domains, categories, sensitive labels, and DomainRelabelVersion.
func RollbackDomainRelabel(st *store.State, mapping DomainRelabelMapping) (restored int, changed bool, err error) {
	if st == nil {
		return 0, false, errors.New("nil state")
	}
	if mapping.Version != domainRelabelMappingVersion {
		return 0, false, fmt.Errorf("unsupported relabel mapping version %d", mapping.Version)
	}
	for _, ch := range mapping.Changes {
		e := st.Entries[ch.ID]
		if e != nil && (e.Domain != ch.PrevDomain || e.Sensitive != ch.PrevSensitive || !slices.Equal(e.Categories, ch.PrevCategories)) {
			e.Domain, e.Sensitive, e.Categories = ch.PrevDomain, ch.PrevSensitive, slices.Clone(ch.PrevCategories)
			restored++
			changed = true
		}
	}
	if st.DomainRelabelVersion != mapping.PrevRelabelVersion {
		st.DomainRelabelVersion = mapping.PrevRelabelVersion
		changed = true
	}
	return restored, changed, nil
}

// planStructuralRelabel applies Stage 1 deterministic structural rules ONLY
// (existing domain, existing categories, origin/evidence space tags, and facet/type — zero text regexes).
// Entries whose only life/health cue is free-text content are left for Stage 2 model review.
func planStructuralRelabel(e *entry.Entry) (DomainRelabelChange, bool) {
	curDom, cats := strings.ToLower(strings.TrimSpace(e.Domain)), e.Cats()
	var healthSpace, lifeSpace bool
	checkSpace := func(sp string) {
		if sp == "" {
			return
		}
		if entry.IsHealthTag(sp) {
			healthSpace = true
		}
		if entry.IsPersonalSpaceTag(sp) {
			lifeSpace = true
		}
	}
	checkSpace(e.OriginSpace)
	for _, ev := range e.Evidence {
		checkSpace(ev.Space)
	}
	switch {
	case curDom == entry.Health || slices.Contains(cats, entry.CatHealth) ||
		(!entry.IsWorkMethodFacet(e.Facet) && healthSpace):
		return buildRelabelChange(e, "rule", "rule_health", entry.Health, []string{entry.CatHealth})
	case !entry.IsWorkMethodFacet(e.Facet):
		switch {
		case len(cats) > 0:
			return buildRelabelChange(e, "rule", "rule_existing_category", entry.Life, nil)
		case lifeSpace:
			return buildRelabelChange(e, "rule", "rule_personal_space", entry.Life, nil)
		case isLifePersonaType(e.Facet, e.Type):
			return buildRelabelChange(e, "rule", "rule_life_persona_type", entry.Life, nil)
		}
	}
	return DomainRelabelChange{}, false
}

func planModelRelabel(e *entry.Entry, dec relabelDecision) (DomainRelabelChange, bool) {
	dom := strings.ToLower(strings.TrimSpace(dec.Domain))
	if dom != entry.Life && dom != entry.Health {
		return DomainRelabelChange{}, false
	}
	var addCats []string
	if dom == entry.Health {
		addCats = append(addCats, entry.CatHealth)
	}
	if cat := entry.CategoryOf(dec.Category); cat != "" && !slices.Contains(addCats, cat) {
		addCats = append(addCats, cat)
	}
	reason := strings.TrimSpace(dec.Reason)
	if reason == "" {
		reason = "model_review"
	}
	return buildRelabelChange(e, "model", reason, dom, addCats)
}

func buildRelabelChange(e *entry.Entry, stage, reason, targetDom string, addCats []string) (DomainRelabelChange, bool) {
	clone := *e
	clone.Categories, clone.CatsRemoved = slices.Clone(e.Categories), slices.Clone(e.CatsRemoved)
	for _, c := range addCats {
		clone.AddCategory(c, entry.ByModel)
	}
	if targetDom != "" {
		clone.Domain = targetDom
	}
	if clone.Domain == e.Domain && clone.Sensitive == e.Sensitive && slices.Equal(clone.Categories, e.Categories) {
		return DomainRelabelChange{}, false
	}
	return DomainRelabelChange{
		ID: e.ID, Stage: stage, Reason: reason,
		PrevDomain: e.Domain, NewDomain: clone.Domain,
		PrevSensitive: e.Sensitive, NewSensitive: clone.Sensitive,
		PrevCategories: slices.Clone(e.Categories), NewCategories: slices.Clone(clone.Categories),
	}, true
}

func relabelContentHash(e *entry.Entry) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%s", e.ID, e.Facet, e.Type, e.Subject, e.Domain, e.Text)
	return hex.EncodeToString(h.Sum(nil)[:12])
}

func callDomainRelabelBatch(ctx context.Context, caller model.Model, batch []*entry.Entry, effort string) (map[string]relabelDecision, error) {
	type item struct {
		ID      string `json:"id"`
		Facet   string `json:"facet"`
		Type    string `json:"type,omitempty"`
		Subject string `json:"subject,omitempty"`
		Text    string `json:"text"`
	}
	items := make([]item, 0, len(batch))
	validIDs := make(map[string]bool, len(batch))
	for _, e := range batch {
		validIDs[e.ID] = true
		items = append(items, item{ID: e.ID, Facet: string(e.Facet), Type: e.Type, Subject: e.Subject, Text: e.Text})
	}
	payload, err := json.Marshal(struct{ Items []item `json:"items"` }{Items: items})
	if err != nil {
		return nil, err
	}
	ans, err := caller.Complete(ctx, model.Request{
		Step: "triage", Tier: model.Small, System: domainRelabelSystemPrompt,
		User: string(payload), MaxTokens: 2048, Schema: domainRelabelSchema, Effort: strings.TrimSpace(effort),
	})
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Results []struct {
			ID       string `json:"id"`
			Domain   string `json:"domain"`
			Category string `json:"category"`
			Reason   string `json:"reason"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(ans.Text), &parsed); err != nil {
		return nil, fmt.Errorf("parse domain relabel model response: %w", err)
	}
	out := make(map[string]relabelDecision, len(parsed.Results))
	for _, r := range parsed.Results {
		dom := strings.ToLower(strings.TrimSpace(r.Domain))
		if validIDs[r.ID] && (dom == entry.Work || dom == entry.Life || dom == entry.Health) {
			out[r.ID] = relabelDecision{Domain: dom, Category: entry.CategoryOf(r.Category), Reason: strings.TrimSpace(r.Reason)}
		}
	}
	return out, nil
}

func writeJSONAtomic0600(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// ReadDomainRelabelMapping loads a saved mapping file for rollback.
func ReadDomainRelabelMapping(path string) (DomainRelabelMapping, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return DomainRelabelMapping{}, err
	}
	var m DomainRelabelMapping
	if err := json.Unmarshal(raw, &m); err != nil {
		return DomainRelabelMapping{}, err
	}
	sort.Slice(m.Changes, func(i, j int) bool { return m.Changes[i].ID < m.Changes[j].ID })
	return m, nil
}
