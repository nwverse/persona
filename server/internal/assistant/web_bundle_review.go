package assistant

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func webBundleSessionReserved(id string) bool { return extwire.IsWebBundleReviewSession(id) }

func (s *Service) webBundleReviewer(ctx context.Context) (string, func(context.Context, extwire.WebBundleReviewRun) extwire.WebBundleReviewResult, error) {
	m, ok := s.fleetMachine(s.mainMachine(ctx))
	if !ok || !s.webBundleReviewMachineTrusted(ctx, m.ID) {
		return "", nil, i18n.Err("web-bundle.review_unavailable")
	}
	model, err := s.resolveModel(ctx, "assistant")
	launcher, isLauncher := strings.CutPrefix(model.Provider, "launcher.")
	if err != nil || !isLauncher || launcher == "" {
		return "", nil, i18n.Err("web-bundle.review_unavailable")
	}
	lang := s.requestCtxLang(ctx)
	return m.ID, func(ctx context.Context, run extwire.WebBundleReviewRun) extwire.WebBundleReviewResult {
		b := run.Job.Binding
		if string(b.MachineID) != m.ID || b.Identity.Manager != s.id || !s.webBundleReviewMachineTrusted(ctx, m.ID) {
			return extwire.IncompleteWebBundleReview(extwire.ReviewUnavailable)
		}
		var done extwire.WebBundleReviewCompletion
		err := s.nodeCall(ctx, m.ID, extwire.DeviceWebBundleReview, extwire.WebBundleNodeReview{
			Run: run, Launcher: launcher, Model: model.Model, Effort: model.Effort, Lang: string(lang),
		}, &done)
		if err != nil || done.Binding != b || !done.Result.Valid() || !s.webBundleReviewMachineTrusted(ctx, m.ID) {
			return extwire.IncompleteWebBundleReview(extwire.ReviewUnavailable)
		}
		return done.Result
	}, nil
}

func (s *Service) webBundleReviewMachineTrusted(ctx context.Context, machine string) bool {
	if s.trustSrc == nil {
		return false
	}
	if _, owned := s.fleetMachine(machine); !owned {
		return false
	}
	pending, err := s.trustSrc.PendingMachineIDs(ctx)
	return err == nil && !slices.Contains(pending, machine)
}
