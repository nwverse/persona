package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/modelbulk"
	"github.com/nwverse/persona/server/internal/i18n"
)

var assignablePurposes = []string{"assistant", "agent.new"}

const (
	keptCustomized   = "customized"
	keptIncompatible = "incompatible"
	keptFailed       = "failed"
)

type keptPurpose struct {
	Purpose string `json:"purpose"`
	Reason  string `json:"reason"`
}

func (s *Service) assignIfDefault(ctx context.Context, provider string, ids []string) ([]string, []keptPurpose) {
	kept := []keptPurpose{}
	s.models.mu.Lock()
	defer s.models.mu.Unlock()
	stored, err := s.readStoredLaunchers(ctx)
	if err != nil {
		s.logf("launchers: read providers before assignment: %v", err)
		for _, id := range ids {
			kept = append(kept, keptPurpose{Purpose: id, Reason: keptFailed})
		}
		return []string{}, kept
	}
	ctx = withManagedSnapshot(ctx, stored)
	providers := s.modelProviders(ctx)
	assigned, rawKept := modelbulk.RunAssignLoop(ids, keptFailed, func(id string) (string, error) {
		return s.assignOne(ctx, id, provider, providers)
	}, s.logf)
	for _, k := range rawKept {
		kept = append(kept, keptPurpose{Purpose: k[0], Reason: k[1]})
	}
	return assigned, kept
}

func (s *Service) assignOne(ctx context.Context, id, provider string, providers []ModelProvider) (string, error) {
	p, err := s.modelPurpose(ctx, id, providers)
	if err != nil {
		return "", err
	}
	if p.Override.Provider != "" || p.Override.Model != "" {
		return keptCustomized, nil
	}
	base, _, err := s.modelBaseline(ctx, p)
	if err != nil {
		return "", err
	}
	if base.Provider != launcherProvider("claude") {
		return keptCustomized, nil
	}
	b := p.Override
	b.Provider, b.Effort = provider, ""
	if err := s.validateModel(ctx, p, mergeModel(base, b), providers); err != nil {
		s.logf("launchers: assign %s to %s: %s", id, provider, i18n.Localize(err, i18n.En))
		return keptIncompatible, nil
	}
	if err := s.saveModelRecord(ctx, id, p.Revision, b); err != nil {
		return "", err
	}
	return "", nil
}
