package assistantwire

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// ValidateReportKind checks the normalized report kind and returns an actionable error when invalid.
func ValidateReportKind(kind string) error {
	if WorkerReportKind(kind).Valid() {
		return nil
	}
	if kind == "" {
		return fmt.Errorf(`kind must be progress, question, blocked or done; required fields: "kind" and "text"; example: %s`, WorkerReportMinimalExample)
	}
	return fmt.Errorf(`kind must be progress, question, blocked or done (got %q); example: %s`, kind, WorkerReportMinimalExample)
}

// ValidateReportText trims the report body and returns an actionable error when empty.
func ValidateReportText(raw string) (string, error) {
	full := strings.TrimSpace(raw)
	if full == "" {
		return "", fmt.Errorf(`text is empty; required fields: "kind" and non-empty "text"; example: %s`, WorkerReportMinimalExample)
	}
	return full, nil
}

// ReadTaskRuntimeReport validates a structured task runtime phase and optional wait state at admission.
func ReadTaskRuntimeReport(phase *TaskPhase, wait *TaskWaitState) (TaskPhase, error) {
	const waitExample = `{"waiting_on":"external","wait_target":{"ref":"https://example.com/checks","kind":"url"},"reason":"Awaiting checks"}`
	var p TaskPhase
	if phase != nil {
		p = TaskPhase(strings.ToLower(strings.TrimSpace(string(*phase))))
		if !p.Valid() {
			return "", fmt.Errorf(`phase must be preparing, working, waiting, reviewing or done (got %q)`, p)
		}
	}
	if wait == nil {
		return p, nil
	}
	wait.WaitingOn = WaitKind(strings.ToLower(strings.TrimSpace(string(wait.WaitingOn))))
	if !wait.WaitingOn.Valid() {
		return "", fmt.Errorf(`wait_state.waiting_on must be user, external, dependency or date (got %q); expected wait_state: %s`, wait.WaitingOn, waitExample)
	}
	if p != "" && p != TaskPhaseWaiting {
		return "", errors.New(`wait_state requires phase waiting (set "phase":"waiting", or omit "wait_state" for a non-waiting phase)`)
	}
	target := &wait.Target
	target.Kind = WaitTargetKind(strings.ToLower(strings.TrimSpace(string(target.Kind))))
	if target.Kind != "" && !target.Kind.Valid() {
		return "", fmt.Errorf(`wait_target.kind must be todo, pr, issue, chat, url or time (got %q); expected wait_state: %s`, target.Kind, waitExample)
	}
	target.Ref = strings.TrimSpace(target.Ref)
	if target.Ref == "" && !wait.Until.IsZero() {
		target.Kind, target.Ref = WaitTargetTime, wait.Until.UTC().Format(time.RFC3339Nano)
	}
	wait.Reason = strings.TrimSpace(wait.Reason)
	if target.Ref == "" || len(target.Ref) > 600 || wait.Reason == "" || len(wait.Reason) > 600 {
		return "", fmt.Errorf(`wait_target.ref and wait_state.reason are required and can hold up to 600 bytes; expected wait_state: %s`, waitExample)
	}
	wait.Until = wait.Until.UTC()
	return TaskPhaseWaiting, nil
}

// AdmitReportEnvelope checks the common envelope after resolving the effective report kind.
func AdmitReportEnvelope(a *WorkerReportArgs) (string, error) {
	if err := ValidateReportKind(string(a.Kind)); err != nil {
		return "", err
	}
	text, err := ValidateReportText(a.Text)
	if err != nil {
		return "", err
	}
	if a.Watch != nil && a.Kind != WorkerReportBlocked {
		return "", errors.New("watch is allowed only on a blocked report; omit watch here")
	}
	return text, nil
}

// PreflightWorkerReport checks a decoded report before durable admission. Task scope,
// assignment, observed heads and workspace-relative paths still require the hub.
func PreflightWorkerReport(a WorkerReportArgs) error {
	if _, err := AdmitReportEnvelope(&a); err != nil {
		return err
	}
	if _, err := ReadTaskRuntimeReport(a.Phase, a.Wait); err != nil {
		return err
	}
	if h := a.Handoff; h != nil {
		if a.Kind != WorkerReportDone && a.Kind != WorkerReportBlocked || strings.TrimSpace(string(h.TodoID)) == "" || strings.TrimSpace(string(h.ID)) == "" {
			return fmt.Errorf("handoff_receipt requires kind done or blocked and the original receipt; example: %s", workerReportHandoffExample)
		}
		if a.Phase != nil || a.Wait != nil || strings.TrimSpace(a.PR) != "" {
			return errors.New("omit phase, wait_state and delivery_pr on a handoff_receipt; send task updates separately")
		}
		return nil
	}
	seen := make(map[int]bool)
	for i, r := range a.Criteria {
		if r.Number < 1 || seen[r.Number] {
			return fmt.Errorf("criteria[%d].number must be a unique one-based done_when position; example: %s", i+1, workerReportCriteriaExample)
		}
		seen[r.Number] = true
		switch r.State {
		case "pending":
		case "met", "not_met":
			if strings.TrimSpace(r.Evidence) == "" && len(r.Artifacts) == 0 {
				return fmt.Errorf("criteria[%d].evidence needs a non-empty string or supply artifacts; example: %s", i+1, workerReportCriteriaExample)
			}
		default:
			return fmt.Errorf("criteria[%d].state must be pending, met or not_met; example: %s", i+1, workerReportCriteriaExample)
		}
		if len(r.Artifacts) > 8 {
			return fmt.Errorf("criteria[%d].artifacts accepts at most 8 entries", i+1)
		}
		for j, artifact := range r.Artifacts {
			if err := preflightArtifact(artifact); err != nil {
				return fmt.Errorf("criteria[%d].artifacts[%d].%w", i+1, j+1, err)
			}
		}
	}
	return nil
}

func preflightArtifact(a CriterionArtifact) error {
	if !a.Kind.Valid() {
		return errors.New("kind must be pr, file, image, url or deploy")
	}
	if a.URL != "" || a.Kind == CriterionArtifactKindURL || a.Kind == CriterionArtifactKindPr {
		u, err := url.Parse(a.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
			return errors.New(`url requires a full HTTP(S) URL without credentials; for a reference use {"kind":"url","url":"https://example.com"}`)
		}
	}
	if (a.Kind == CriterionArtifactKindFile || a.Kind == CriterionArtifactKindImage) && strings.TrimSpace(a.Path) == "" {
		return fmt.Errorf("path is required; example: %s", workerReportFileArtifactExample)
	}
	if a.Kind == CriterionArtifactKindDeploy && strings.TrimSpace(a.Build) == "" {
		return errors.New("build must identify the checked deployment version")
	}
	return nil
}
