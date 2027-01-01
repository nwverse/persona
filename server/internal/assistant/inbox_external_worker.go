package assistant

import (
	"context"
	"slices"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/directionid/directionidadapt"
)

type externalTarget = w.ExternalInboxTarget
type externalDelivery = w.ExternalInboxDelivery
type externalSelection = taskapp.ExternalSelection
type externalCandidateBrief = w.ExternalCandidateBrief
type externalTriageInput = w.ExternalTriageInput
type externalVerdict = w.ExternalVerdict

type externalInboxTriager func(context.Context, externalTriageInput) ([]externalVerdict, error)

func (s *Service) externalInboxLoop(ctx context.Context) {
	taskapp.RunExternalInbox(ctx, s.inbox.externalWake, s.sweepExternalInbox, s.pruneSystemEventPayloads, s.logf)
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
	return taskapp.SweepExternalInbox(ctx, externalDispatch{s, store}, store, &s.inbox.pace, "external-inbox:"+randomHex(8), now)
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
func (h externalDispatch) WatchesBatch(ctx context.Context, now time.Time, watch w.ExternalWatch, batch []w.ExternalInboxWork) error {
	return h.deliverExternalWatchBatch(ctx, h.store, now, watch, batch)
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
	return taskapp.LoadExternalSelection(ctx, work, h.store, h.Service.store(), h.externalTargetBriefs)
}

func (s *Service) externalTargetBriefs(ctx context.Context, config w.ExternalRoutingConfiguration) (map[externalTarget]externalCandidateBrief, error) {
	ids, err := s.directionIdentities(ctx)
	if err != nil {
		return nil, err
	}
	var records map[string]directionowner.Direction
	loaded := true
	if slices.ContainsFunc(config.Lookup.Matches, func(m w.ExternalBindingMatch) bool {
		return m.TargetKind == w.ExternalTargetDirection
	}) {
		all, ok := s.directions().All(ctx)
		loaded = ok
		if ok {
			// Brief keys are the binding's stable direction id; the book is keyed by the current lead conversation.
			records = make(map[string]directionowner.Direction, len(all))
			for conversation, d := range all {
				if fixed := directionidadapt.Store(ids.Of(conversation)).ID; fixed != "" {
					records[fixed] = d
				}
			}
		}
	}
	return source.ExternalTargetBriefs(config, s.todoNow, records, loaded)
}

func (h externalDispatch) Gate(ctx context.Context, work w.ExternalInboxWork, cfg *w.InboxVisibilityConfig) (string, error) {
	s := h.Service
	s.inbox.SyncRuleVisibility(inboxcontext.WithBulkVisibility(ctx, cfg, s.inboxAccess().Providers(cfg))) // cfg is fresh: no second read
	readable := func(source string) bool { return s.inboxAccess().ProviderAllowed(cfg, source) }
	tier, current, there := s.inbox.sources.Gate(work, cfg, readable)
	if !there {
		raw, err := h.store.LoadExternalInboxItem(ctx, work.InboxID)
		if err != nil || len(raw) == 0 {
			return TierNoise, err
		}
		if err := s.inbox.sources.RestoreExternalItem(raw); err != nil {
			return TierNoise, err
		}
		if tier, current, there = s.inbox.sources.Gate(work, cfg, readable); !there {
			return TierNoise, nil
		}
	}
	if current != nil && s.stalePRWake(ctx, current) {
		return TierNoise, s.inbox.RememberSuppression(ctx, work, current)
	}
	return tier, nil
}

func (s *Service) askExternalInboxTriage(ctx context.Context, input externalTriageInput) ([]externalVerdict, error) {
	system, raw, maxTokens, err := source.ExternalTriageRequest(answerLanguage(s.hello(ctx).Locale), input)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Results []externalVerdict `json:"results"`
	}
	err = s.inboxModelJSON(ctx, w.PurposeInboxTriageRoute, system, raw, maxTokens, &answer)
	return answer.Results, err
}
