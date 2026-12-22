package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

const externalInboxSweepInterval = 15 * time.Second

func (s *Service) externalInboxLoop(ctx context.Context) {
	s.inbox.init()
	tick := time.NewTicker(externalInboxSweepInterval)
	defer tick.Stop()
	eventExpiry := time.NewTicker(time.Hour)
	defer eventExpiry.Stop()
	s.pruneSystemEventPayloads(ctx)
	for {
		cctx, stop := context.WithTimeout(ctx, 90*time.Second)
		if err := s.sweepExternalInbox(cctx, triagepace.Now()); err != nil && cctx.Err() == nil {
			s.logf("inbox: external routing: %v", err)
		}
		stop()
		select {
		case <-ctx.Done():
			return
		case <-s.inbox.externalWake:
		case <-tick.C:
		case <-eventExpiry.C:
			s.pruneSystemEventPayloads(ctx)
		}
	}
}

func (s *Service) sweepExternalInbox(ctx context.Context, now time.Time) error {
	ctx = db.Background(ctx)
	store := s.externalInboxDB()
	if store == nil {
		return nil
	}
	if err := s.inboxReady(ctx); err != nil {
		return err
	}
	if err := s.expireExternalReviews(ctx, now); err != nil {
		return err
	}
	work, err := store.ReadyExternalInboxEvents(ctx, now, 1)
	if err != nil || len(work) == 0 {
		return err
	}
	lease, err := store.AcquireExternalInboxSweepLease(ctx, "external-inbox:"+randomHex(8), taskapp.ExternalInboxSweepLeaseTTL)
	if err != nil || lease == nil {
		return err
	}
	defer func() {
		relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = store.ReleaseExternalInboxSweepLease(relCtx, lease)
	}()
	return taskapp.DispatchExternalInbox(ctx, externalDispatch{s, store}, store, &s.inbox.pace, lease, now)
}

type externalDispatch struct {
	*Service
	store externalInboxStore
}

func (h externalDispatch) Visibility(ctx context.Context) (*w.InboxVisibilityConfig, error) {
	cfg, err := h.inboxConfigFresh(ctx)
	return cfg.Visibility, err
}
func (h externalDispatch) LoadTodos(ctx context.Context) error { return h.ensureTodosLoaded(ctx) }

func (h externalDispatch) Watches(ctx context.Context, now time.Time, work w.ExternalInboxWork, watches []w.ExternalWatch) error {
	return h.deliverExternalWatches(ctx, h.store, now, work, watches)
}
func (h externalDispatch) Triage(ctx context.Context, input externalTriageInput) ([]externalVerdict, error) {
	if triage := h.inbox.externalTriage; triage != nil {
		return triage(ctx, input)
	}
	return h.askExternalInboxTriage(ctx, input)
}
func (h externalDispatch) TodoExists(id w.ExternalTargetID) bool {
	_, ok := h.todoNow(string(id))
	return ok
}
func (h externalDispatch) RecordFYI(ctx context.Context, work w.ExternalInboxWork, dest externalDelivery) error {
	return h.recordExternalDelivery(ctx, work, dest, false, false)
}

func (h externalDispatch) Select(ctx context.Context, work w.ExternalInboxWork) (externalSelection, error) {
	s, store := h.Service, h.store
	if work.ManualTask != "" {
		links, ok := taskapp.TaskLinkStore(s.store())
		if !ok {
			return externalSelection{}, taskapp.ErrInboxUnavailable
		}
		row, found, err := links.GetInboxTaskLinkState(ctx, string(work.ManualTask), taskapp.InboxLinkID(work.ManualTask, work.InboxID), string(work.InboxID))
		if err != nil {
			return externalSelection{}, err
		}
		if !found || !taskapp.TaskLinkAllowsAutomation(row) {
			return externalSelection{}, nil
		}
		target := externalTarget{ID: w.ExternalTargetID(work.ManualTask), Kind: w.ExternalTargetTodo}
		var policy w.ExternalPolicy
		if len(work.Path) > 0 {
			config, err := store.ExternalRoutingConfiguration(ctx, work.Path)
			if err != nil {
				return externalSelection{}, err
			}
			binding := taskapp.InboxTaskBinding(work.Path, config.Bindings, work.ManualTask)
			effective, err := externalbindingadapt.Resolve(work.Path[0], config.Policies, binding)
			if err != nil {
				return externalSelection{}, err
			}
			policy = effective.Policy
		}
		cand := taskapp.NewExternalCandidate(target, "", "", "", policy, true, false, work.ReceivedAt)
		return taskapp.NewExternalSelection(w.ExternalRef{}, []taskapp.ExternalCandidate{cand}, nil, work.ReceivedAt, false), nil
	}
	config, err := store.ExternalRoutingConfiguration(ctx, work.Path)
	if err != nil {
		return externalSelection{}, err
	}
	if len(config.Bindings) == 0 && len(config.Policies) == 0 && len(config.Watches) == 0 {
		return externalSelection{}, nil
	}
	if work.WatchOnly {
		return selectExternalCandidates(work, config, nil)
	}
	briefs, err := s.externalTargetBriefs(ctx, config)
	if err != nil {
		return externalSelection{}, err
	}
	return selectExternalCandidates(work, config, func(key externalTarget) (externalCandidateBrief, bool) {
		brief, ok := briefs[key]
		return brief, ok
	})
}

func (s *Service) externalTargetBriefs(ctx context.Context, config w.ExternalRoutingConfiguration) (map[externalTarget]externalCandidateBrief, error) {
	out := map[externalTarget]externalCandidateBrief{}
	needDirections := slices.ContainsFunc(config.Lookup.Matches, func(m w.ExternalBindingMatch) bool {
		return m.TargetKind == w.ExternalTargetDirection
	})
	for _, m := range config.Lookup.Matches {
		if m.TargetKind != w.ExternalTargetTodo {
			continue
		}
		key := externalTarget{ID: m.TargetID, Kind: m.TargetKind}
		if t, ok := s.todoNow(string(m.TargetID)); ok && taskOpen(t) && !isAskTodo(t.ID) {
			out[key] = externalCandidateBrief{ExternalInboxTarget: key, Title: cleanExternalText(t.Title, 120),
				Scope: cleanExternalText(t.Notes, 180), Status: w.ExternalCandidateOpen}
		}
	}
	if !needDirections {
		return out, nil
	}
	b := &s.directions
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.directionsLocked(ctx) {
		return nil, errors.New("could not read external routing directions")
	}
	for _, m := range config.Lookup.Matches {
		if m.TargetKind != w.ExternalTargetDirection {
			continue
		}
		key := externalTarget{ID: m.TargetID, Kind: m.TargetKind}
		if d := b.m[string(m.TargetID)]; d != nil && d.EndedAt == nil {
			title := directionName(d, "", d.Project)
			if title == "" && d.Told != nil {
				title = d.Told.Title
			}
			out[key] = externalCandidateBrief{ExternalInboxTarget: key, Title: cleanExternalText(title, 120),
				Scope: cleanExternalText(d.Notes, 180), Status: w.ExternalCandidateActive}
		}
	}
	return out, nil
}

func (h externalDispatch) Gate(ctx context.Context, work w.ExternalInboxWork, cfg *w.InboxVisibilityConfig) (string, error) {
	s, store := h.Service, h.store
	b := &s.inbox
	id := string(work.InboxID)
	syncExtRuleVis(inboxcontext.WithBulkVisibility(ctx, cfg, s.inboxVisibilityProviders(cfg)), s) // cfg is fresh: no second read
	b.mu.Lock()
	it := b.items[id]
	if it == nil {
		b.mu.Unlock()
		raw, err := store.LoadExternalInboxItem(ctx, work.InboxID)
		if err != nil || len(raw) == 0 {
			return TierNoise, err
		}
		var row InboxItem
		if err := json.Unmarshal(raw, &row); err != nil {
			return TierNoise, err
		}
		b.mu.Lock()
		it = b.items[id]
		if it == nil {
			b.stored(&row)
			b.publishItem(id, &row)
			it = &row
		}
	}
	defer b.mu.Unlock()
	manual := work.ManualTask != ""
	if it.VisibilityExcluded ||
		!s.inboxVisibilityProviderAllowed(cfg, it.Source) || inboxVisibilityWithMembersExcludedLocked(b, it, cfg) {
		return TierNoise, nil
	}
	if manual { // The owner explicitly asked to forward the selected snapshot.
		return TierAction, nil
	}
	if !slices.Equal(it.ExternalPath, work.Path) || b.mutedBy(it) != nil {
		return TierNoise, nil
	}
	if !it.open() {
		if work.EntityState.IsTerminal() {
			return taskapp.TerminalWatchOnly, nil
		}
		return TierNoise, nil
	}
	if work.Key != "" && it.ExternalAsked == work.Key && it.ExternalReview == nil && !work.WatchOnly && !taskapp.ResumeExternalPlan(work.Plan) {
		return TierNoise, nil
	}
	if work.WatchOnly { // Standalone watches apply the owner's own filter, with no task follow-up.
		return "", nil
	}
	if it.Last == work.Cursor && it.Urgent {
		return taskapp.ImmediateAction, nil
	}
	if it.Last == work.Cursor && it.ownerOK() {
		return TierAction, nil
	}
	// A configured noise/FYI policy holds even before the worker's model pass.
	if p := b.policyOf(it); p != nil && (p.Tier == TierNoise || p.Tier == TierFYI) {
		if p.Tier == TierNoise && work.EntityState.IsTerminal() {
			return taskapp.TerminalWatchOnly, nil
		}
		return p.Tier, nil
	}
	if it.Last == work.Cursor && it.TriagedAt == work.Cursor && it.Tier == TierNoise {
		if work.EntityState.IsTerminal() {
			return taskapp.TerminalWatchOnly, nil
		}
		return TierNoise, nil
	}
	// The legacy reservation stamped the cursor with no triage revision. Grouping fallbacks
	// also stamp it, but their structural tier does not authorize a human update.
	if it.Last == work.Cursor && it.TriagedAt == work.Cursor && it.TriageRev > 0 && (it.Group == nil || it.TriagedBy == "model") {
		if it.Tier == TierFYI && it.ExternalReview == nil || it.Tier == TierAction && !taskapp.HumanConversationRef(work.Ref, it.Kind) {
			return it.Tier, nil
		}
	}
	if work.Signal == w.ExternalInboxSignalAction {
		return TierAction, nil
	}
	return "", nil
}

func (s *Service) askExternalInboxTriage(ctx context.Context, input externalTriageInput) ([]externalVerdict, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Results []externalVerdict `json:"results"`
	}
	system := prompts.RenderExternalInboxTriage(answerLanguage(s.hello(ctx).Locale))
	err = s.inboxModelJSON(ctx, w.PurposeInboxTriageRoute, system, string(raw), 400+len(input.Summaries)*250, &answer)
	return answer.Results, err
}
