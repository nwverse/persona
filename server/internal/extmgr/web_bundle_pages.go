package extmgr

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// PublishWebBundleSnapshot is the server-only handoff from the package verifier.
// Publish at activation with the replaced activation ID. Changed pages and
// rollback use a new activation. An unaffected page needs no publication.
func (h *Manager) PublishWebBundleSnapshot(ctx context.Context, p extwire.WebBundlePublish) (extwire.PageSnapshotActivation, error) {
	if h.opts.Hub == nil || p.Snapshot.Identity.Manager != cmp.Or(h.opts.ManagerID, assistantwire.AssistantID) {
		return extwire.PageSnapshotActivation{}, i18n.Err("web-bundle.unavailable")
	}
	return buswire.Call(ctx, h.opts.Hub, extwire.WebBundlePublishMethod, p)
}

// RetireWebBundleSnapshot withdraws a page on removal or uninstall. The expected
// activation prevents a delayed removal from touching a replacement install.
func (h *Manager) RetireWebBundleSnapshot(ctx context.Context, p extwire.WebBundleRetire) error {
	if h.opts.Hub == nil || p.Ref.Manager != cmp.Or(h.opts.ManagerID, assistantwire.AssistantID) {
		return i18n.Err("web-bundle.unavailable")
	}
	_, err := buswire.Call(ctx, h.opts.Hub, extwire.WebBundleRetireMethod, p)
	return err
}

func (h *Manager) webBundleRoutes(api *http.ServeMux) {
	for _, pattern := range extwire.Routes {
		if op := extwire.WebBundleRoute(pattern); op != "" {
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { h.webBundleOwner(w, r, op) })
		}
	}
}

func (h *Manager) webBundleOwner(w http.ResponseWriter, r *http.Request, op extwire.WebBundleOperation) {
	w.Header().Set("Cache-Control", "no-store")
	p := extwire.WebBundleOwnerCommand{Proof: r.Header.Get(extwire.HeaderWebBundleOwnerProof)}
	if p.Proof == "" {
		writeExtensionResponseError(w, r, http.StatusForbidden, extwire.CodeWebBundleOwner, i18n.Err("web-bundle.owner_required"))
		return
	}
	if h.opts.Hub == nil {
		writeWebBundleError(w, r, errBusOffline)
		return
	}
	var run func(context.Context, extwire.WebBundleReviewRun) extwire.WebBundleReviewResult
	if op == extwire.WebBundleReview {
		var err error
		if h.opts.WebBundleReviewer != nil {
			var machine string
			machine, run, err = h.opts.WebBundleReviewer(r.Context())
			p.MachineID = wireids.MachineID(machine)
		}
		if err != nil || run == nil {
			writeExtensionResponseError(w, r, http.StatusServiceUnavailable, string(extwire.ReviewUnavailable), i18n.Err("web-bundle.review_unavailable"))
			return
		}
	}
	out, err := buswire.Call(r.Context(), h.opts.Hub, extwire.WebBundleOwnerMethod, p)
	if err != nil {
		writeWebBundleError(w, r, err)
		return
	}
	if out.RevokedGrant != "" {
		h.webBundleUses.cancel(out.RevokedGrant)
	}
	if out.Run != nil && run != nil {
		go h.runWebBundleReview(*out.Run, run)
	}
	out.Status.RiskReport = webBundleRiskReport(out.Status, h.requestLang(r))
	if op == extwire.WebBundleReview && out.Status.ReviewJobID != "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
	}
	writeJSON(w, out.Status)
}

func writeWebBundleError(w http.ResponseWriter, r *http.Request, err error) {
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case extwire.CodeWebBundleOwner:
			writeExtensionResponseError(w, r, http.StatusForbidden, re.Code, i18n.Err("web-bundle.owner_required"))
			return
		case extwire.CodeWebBundleNotFound:
			writeExtensionResponseError(w, r, http.StatusNotFound, re.Code, i18n.Err("web-bundle.not_found"))
			return
		case extwire.CodeWebBundleStale:
			writeExtensionResponseError(w, r, http.StatusConflict, re.Code, i18n.Err("web-bundle.stale"))
			return
		case extwire.CodeWebBundleNeedsPass:
			writeExtensionResponseError(w, r, http.StatusConflict, re.Code, i18n.Err("web-bundle.needs_pass"))
			return
		}
	}
	writeExtensionResponseError(w, r, http.StatusServiceUnavailable, "web_bundle_unavailable", i18n.Err("web-bundle.unavailable"))
}

func webBundleRiskReport(status extwire.WebBundleStatus, l i18n.Lang) string {
	if status.ReviewJobID != "" {
		return i18n.T(l, "web-bundle.reviewing")
	}
	if status.Receipt == nil {
		return i18n.T(l, "web-bundle.unreviewed")
	}
	if status.Receipt.Failure != "" {
		return i18n.T(l, "web-bundle."+string(status.Receipt.Failure))
	}
	return status.Receipt.Summary
}

func (h *Manager) runWebBundleReview(run extwire.WebBundleReviewRun, review func(context.Context, extwire.WebBundleReviewRun) extwire.WebBundleReviewResult) {
	// Leave time to persist the timeout outcome before the job expires.
	ctx, cancel := context.WithDeadline(h.ctx, run.Job.ExpiresAt.Add(-5*time.Second))
	result := review(ctx, run)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		result = extwire.IncompleteWebBundleReview(extwire.ReviewTimeout)
	}
	cancel()
	finishCtx, finish := context.WithTimeout(context.WithoutCancel(h.ctx), 5*time.Second)
	defer finish()
	_, err := buswire.Call(finishCtx, h.opts.Hub, extwire.WebBundleFinishMethod, extwire.WebBundleReviewCompletion{
		Binding: run.Job.Binding, Result: result,
	})
	var re *rpc.Error
	if err != nil && (!errors.As(err, &re) || re.Code != extwire.CodeWebBundleStale && re.Code != extwire.CodeWebBundleNotFound) {
		h.logf("custom Web review %s could not record a receipt: %v", run.Job.Binding.JobID, err)
	}
}
