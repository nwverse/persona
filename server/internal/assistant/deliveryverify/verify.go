// Package deliveryverify turns an Agent's delivery claims and bounded observations into the supervisor's
// PR / gate / commit evidence report. It performs no merge, writes no task state and never treats a missing
// observation as success. The manager supplies the code-host and node transports; the node supplies only
// pre-configured verifier commands, never a command from this report.
//
//persona:layer application
package deliveryverify

import (
	"context"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// PRHost is the existing read-only code-host contract.
type PRHost interface {
	Name() string
	ReviewStatus(context.Context, string) (repository.ReviewStatus, error)
}

// PRHostFunc selects the code host for a review URL. The second result is its host name.
type PRHostFunc func(context.Context, string) (PRHost, string)

// NodeCall is the manager's device RPC transport.
type NodeCall func(ctx context.Context, machine, method string, params, out any) error

const (
	overallBudget  = 12 * time.Second
	nodeCallBudget = 6 * time.Second
	maxPRs         = 3
	maxCommits     = 3
	maxNodes       = 2
	maxOutput      = 1800
	maxError       = 240
)

var (
	fullSHA   = regexp.MustCompile(`(?i)(^|[^0-9a-f])([0-9a-f]{40})([^0-9a-f]|$)`)
	shortSHA  = regexp.MustCompile(`(?i)^[0-9a-f]{7,40}$`)
	prURLText = regexp.MustCompile(`https?://[^\s<>"']+`)
)

type claims struct {
	prURLs    []string
	commits   []string
	mergedYes bool
	mergedNo  bool
	claimPR   string
}

type commitObservation struct {
	claim  string
	full   string
	head   string
	exists bool
	err    error
	reason string
	source string
}

// HasTarget reports whether the result names a PR or commit worth checking. It lets the manager avoid listing
// agents for read-only work that has no delivery target.
func HasTarget(primary string, earlier []string, claimText string) bool {
	c := extractClaims(primary, earlier, claimText)
	return len(c.prURLs) > 0 || len(c.commits) > 0
}

// Check observes the claims in claimText plus the task's known PRs. It returns the zero report when the result has
// no PR and no commit claim, so read-only work keeps its existing review surface. Every unavailable source is an
// explicit unverified check.
func Check(ctx context.Context, call NodeCall, hostFor PRHostFunc, primary string, earlier []string, claimText string,
	agents []proto.Session, now time.Time) assistantwire.DeliveryVerification {
	var none assistantwire.DeliveryVerification
	c := extractClaims(primary, earlier, claimText)
	if len(c.prURLs) == 0 && len(c.commits) == 0 {
		return none
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ctx, cancel := context.WithTimeout(ctx, overallBudget)
	defer cancel()
	report := assistantwire.DeliveryVerification{SchemaVersion: assistantwire.DeliveryVerificationSchemaVersion, CheckedAt: now}
	repoPath, repoURL := repositoryOf(firstNonEmpty(c.prURLs...))

	commitFacts := verifyCommits(ctx, call, c.commits, repoPath, repoURL, agents, now)
	prChecks := verifyPRs(ctx, hostFor, c, now)
	report.Checks = append(report.Checks, prChecks...)
	report.Checks = append(report.Checks, verifyGate(ctx, call, c, commitFacts, prChecks, repoPath, repoURL, agents, now))
	report.Checks = append(report.Checks, commitChecks(c, commitFacts, prChecks, now)...)
	return report
}

// CheckPtr is Check with absence represented by nil, for wire fields that keep a struct comparable.
func CheckPtr(ctx context.Context, call NodeCall, hostFor PRHostFunc, primary string, earlier []string, claimText string,
	agents []proto.Session, now time.Time) *assistantwire.DeliveryVerification {
	report := Check(ctx, call, hostFor, primary, earlier, claimText, agents, now)
	if report.SchemaVersion == 0 {
		return nil
	}
	return &report
}

func extractClaims(primary string, earlier []string, text string) claims {
	var c claims
	addPR := func(raw string) {
		raw = strings.TrimSpace(strings.TrimRight(raw, ".,;:!?)"))
		if raw == "" {
			return
		}
		canonical := ""
		if _, link, err := repositorywire.ParseTaskLink(raw); err == nil && link.Kind == "pull_request" {
			canonical = link.CanonicalURL
		} else if u, err := url.Parse(raw); err == nil && (u.Scheme == "https" || u.Scheme == "http") &&
			(strings.Contains(u.Path, "/pull/") || strings.Contains(u.Path, "/-/merge_requests/")) {
			canonical = raw
		}
		if canonical == "" || containsFold(c.prURLs, canonical) || len(c.prURLs) >= maxPRs {
			return
		}
		c.prURLs = append(c.prURLs, canonical)
	}
	addCommit := func(raw string) {
		raw = strings.ToLower(strings.TrimSpace(raw))
		if !shortSHA.MatchString(raw) || containsFold(c.commits, raw) || len(c.commits) >= maxCommits {
			return
		}
		c.commits = append(c.commits, raw)
	}
	// Current closeout links come first: t.PRs can contain up to twenty historical URLs and must not crowd out the
	// result being reviewed.
	if closeout, artifacts, ok := closeout.Parse(text); ok {
		switch closeout.Merged {
		case "yes":
			c.mergedYes = true
		case "no":
			c.mergedNo = true
		}
		for _, artifact := range artifacts {
			switch artifact.Kind {
			case proto.WorkArtifactPR:
				before := len(c.prURLs)
				addPR(artifact.Ref)
				if c.claimPR == "" && len(c.prURLs) > before {
					c.claimPR = c.prURLs[before]
				}
			case proto.WorkArtifactCommit:
				for _, match := range fullSHA.FindAllStringSubmatch(artifact.Ref, -1) {
					addCommit(match[2])
				}
				if shortSHA.MatchString(artifact.Ref) {
					addCommit(artifact.Ref)
				}
			}
		}
	}
	for _, match := range fullSHA.FindAllStringSubmatch(text, -1) {
		addCommit(match[2])
	}
	for _, raw := range prURLText.FindAllString(text, -1) {
		addPR(raw)
	}
	addPR(primary)
	for _, u := range earlier {
		addPR(u)
	}
	if c.claimPR == "" && len(c.prURLs) > 0 {
		c.claimPR = c.prURLs[0]
	}
	return c
}

func verifyPRs(ctx context.Context, hostFor PRHostFunc, c claims, now time.Time) []assistantwire.DeliveryCheck {
	if len(c.prURLs) == 0 {
		return []assistantwire.DeliveryCheck{{
			Kind: assistantwire.DeliveryCheckPR, Status: assistantwire.DeliveryUnverified, Reason: "no_linked_pr",
			Summary: "No pull request was linked to this result.", ObservedAt: now,
		}}
	}
	out := make([]assistantwire.DeliveryCheck, 0, len(c.prURLs))
	for _, prURL := range c.prURLs {
		check := assistantwire.DeliveryCheck{Kind: assistantwire.DeliveryCheckPR, Subject: prURL, URL: prURL, ObservedAt: now}
		if hostFor == nil {
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "no_code_host"
			check.Summary = "PR status was not checked: no code-host reader is available."
			out = append(out, check)
			continue
		}
		host, hostName := hostFor(ctx, prURL)
		if host == nil {
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "unsupported_host"
			check.Summary = "PR status was not checked: no code host can read this link."
			out = append(out, check)
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, nodeCallBudget)
		st, err := host.ReviewStatus(callCtx, prURL)
		cancel()
		if err != nil {
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "pr_read_failed"
			check.Summary = "PR status was not checked: " + clipError(err.Error())
			check.Source = hostName
			out = append(out, check)
			continue
		}
		state, ok := prState(st)
		if !ok {
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "pr_state_unknown"
			check.Summary = "The code host returned no usable PR state."
			check.Source = hostName
			out = append(out, check)
			continue
		}
		check.PRState, check.HeadSHA, check.MergeCommit = state, st.HeadSHA, st.MergeCommit
		repoPath, _ := repositoryOf(prURL)
		check.Repository, check.Source = repoPath, hostName
		check.Claim = ""
		claimedPR := strings.EqualFold(prURL, c.claimPR)
		if claimedPR {
			check.Claim = mergedClaim(c)
		}
		switch {
		case claimedPR && c.mergedYes && state != assistantwire.DeliveryPRMerged:
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "pr_not_merged"
			check.Summary = "The closeout says merged=yes, but the PR is " + string(state) + "."
		case claimedPR && c.mergedNo && state == assistantwire.DeliveryPRMerged:
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "pr_unexpectedly_merged"
			check.Summary = "The closeout says merged=no, but the PR is merged."
		default:
			check.Status, check.Reason = assistantwire.DeliveryVerified, "pr_observed"
			check.Summary = "PR observed as " + string(state) + "."
			if state != assistantwire.DeliveryPRMerged {
				check.Summary += " It is not merged."
			}
		}
		out = append(out, check)
	}
	return out
}

func prState(st repository.ReviewStatus) (assistantwire.DeliveryPRState, bool) {
	switch st.State {
	case repository.ReviewMerged:
		return assistantwire.DeliveryPRMerged, true
	case repository.ReviewClosed:
		return assistantwire.DeliveryPRClosed, true
	case repository.ReviewOpen:
		if st.Draft {
			return assistantwire.DeliveryPRDraft, true
		}
		return assistantwire.DeliveryPROpen, true
	default:
		return "", false
	}
}

func verifyCommits(ctx context.Context, call NodeCall, commits []string, repoPath, repoURL string,
	agents []proto.Session, now time.Time) []commitObservation {
	if len(commits) == 0 {
		return nil
	}
	out := make([]commitObservation, 0, len(commits))
	for _, sha := range commits {
		observation := commitObservation{claim: sha}
		if call == nil || len(nodeCandidates(agents)) == 0 {
			observation.reason, observation.err = "no_node", context.DeadlineExceeded
			out = append(out, observation)
			continue
		}
		var lastErr error
		for _, session := range nodeCandidates(agents) {
			params := repositorywire.DeliveryEvidenceParams{Repository: repoPath, RepositoryURL: repoURL,
				Commit: repositorywire.CommitOID(sha), Cwd: session.Cwd}
			var result repositorywire.DeliveryCommitExistsResult
			callCtx, cancel := context.WithTimeout(ctx, nodeCallBudget)
			err := call(callCtx, session.MachineID, repositorywire.MethodDeliveryCommitExists, params, &result)
			cancel()
			if err != nil {
				lastErr = err
				continue
			}
			if result.Origin != "" && repoPath != "" && !originMatches(result.Origin, repoPath) {
				lastErr = errRepositoryMismatch
				continue
			}
			observation.exists, observation.head = result.Exists, string(result.HeadSHA)
			observation.full = strings.ToLower(string(result.FullSHA))
			if observation.full == "" && len(sha) == 40 {
				observation.full = sha
			}
			observation.source = "node:" + session.MachineID
			observation.err = nil
			break
		}
		if observation.source == "" {
			observation.err = lastErr
			if lastErr == nil {
				observation.err = context.DeadlineExceeded
			}
		}
		out = append(out, observation)
	}
	return out
}

func commitChecks(c claims, observations []commitObservation, prs []assistantwire.DeliveryCheck, now time.Time) []assistantwire.DeliveryCheck {
	if len(c.commits) == 0 {
		return []assistantwire.DeliveryCheck{{
			Kind: assistantwire.DeliveryCheckCommit, Status: assistantwire.DeliveryUnverified, Reason: "no_commit_claim",
			Summary: "No commit SHA was claimed in this result.", ObservedAt: now,
		}}
	}
	var pr *assistantwire.DeliveryCheck
	for i := range prs {
		if prs[i].Kind != assistantwire.DeliveryCheckPR {
			continue
		}
		if pr == nil {
			pr = &prs[i]
		}
		if strings.EqualFold(prs[i].URL, c.claimPR) {
			pr = &prs[i]
			break
		}
	}
	var heads, merges []string
	prKnown := false
	if pr != nil {
		prKnown = pr.Status != assistantwire.DeliveryUnverified
		if pr.HeadSHA != "" {
			heads = append(heads, pr.HeadSHA)
		}
		if pr.MergeCommit != "" {
			merges = append(merges, pr.MergeCommit)
		}
	}
	revisions := append(append([]string{}, heads...), merges...)
	out := make([]assistantwire.DeliveryCheck, 0, len(observations))
	for _, ob := range observations {
		check := assistantwire.DeliveryCheck{Kind: assistantwire.DeliveryCheckCommit, Subject: ob.claim, Commit: ob.claim,
			FullSHA: ob.full, HeadSHA: ob.head, Source: ob.source, ObservedAt: now}
		if ob.err != nil {
			check.Status = assistantwire.DeliveryUnverified
			check.Reason = ob.reason
			if check.Reason == "" {
				check.Reason = nodeFailureReason(ob.err, "commit_unavailable")
			}
			check.Summary = "Claimed commit " + short(ob.claim) + " could not be checked: " + clipError(ob.err.Error())
			out = append(out, check)
			continue
		}
		if !ob.exists {
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "commit_missing"
			check.Summary = "Claimed commit " + short(ob.claim) + " was not found in the task checkout."
			out = append(out, check)
			continue
		}
		matched := matchesRevision(ob.full, ob.claim, revisions)
		switch {
		case matched:
			check.Status, check.Reason = assistantwire.DeliveryVerified, "commit_exists"
			check.Summary = "Commit " + short(ob.full) + " exists and matches the relevant PR head or merge commit."
		case len(heads) > 0:
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "commit_not_pr_revision"
			check.Summary = "Commit " + short(ob.full) + " exists, but it is not the relevant PR head or merge commit."
		case len(c.prURLs) > 0 && prKnown:
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "commit_pr_head_unavailable"
			check.Summary = "Commit " + short(ob.full) + " exists, but the PR head was not observed, so its revision agreement could not be verified."
		case len(c.prURLs) > 0:
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "commit_pr_unavailable"
			check.Summary = "Commit " + short(ob.full) + " exists, but the PR revision could not be read for comparison."
		default:
			check.Status, check.Reason = assistantwire.DeliveryVerified, "commit_exists"
			check.Summary = "Commit " + short(ob.full) + " exists; no associated PR revision was available for comparison."
		}
		out = append(out, check)
	}
	return out
}

func verifyGate(ctx context.Context, call NodeCall, c claims, commits []commitObservation,
	prs []assistantwire.DeliveryCheck, repoPath, repoURL string, agents []proto.Session, now time.Time) assistantwire.DeliveryCheck {
	check := assistantwire.DeliveryCheck{Kind: assistantwire.DeliveryCheckGate, Repository: repoPath, ObservedAt: now}
	commit := gateSubject(c, commits, prs)
	if commit == "" {
		check.Status, check.Reason = assistantwire.DeliveryUnverified, "no_commit"
		check.Summary = "Gate status was not checked: no full claimed or PR-head commit is available."
		return check
	}
	check.Commit = commit
	check.Subject = commit
	if repoPath == "" {
		check.Status, check.Reason = assistantwire.DeliveryUnverified, "no_repository"
		check.Summary = "Gate status was not checked: the repository could not be identified from the PR link."
		return check
	}
	if call == nil || len(nodeCandidates(agents)) == 0 {
		check.Status, check.Reason = assistantwire.DeliveryUnverified, "no_node"
		check.Summary = "Gate status was not checked: no task node is available."
		return check
	}
	var lastErr error
	for _, session := range nodeCandidates(agents) {
		params := repositorywire.DeliveryEvidenceParams{Repository: repoPath, RepositoryURL: repoURL,
			Commit: repositorywire.CommitOID(commit), Cwd: session.Cwd}
		var result repositorywire.DeliveryGateStatusResult
		callCtx, cancel := context.WithTimeout(ctx, nodeCallBudget)
		err := call(callCtx, session.MachineID, repositorywire.MethodDeliveryGateStatus, params, &result)
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		check.Source = "node:" + session.MachineID
		if result.Verifier != "" {
			check.Source = "verifier:" + result.Verifier + "@node:" + session.MachineID
		}
		check.URL = safeHTTPURL(result.URL)
		check.Output = clipText(result.Output, maxOutput)
		check.GateState = assistantwire.DeliveryGateState(result.State)
		switch result.State {
		case repositorywire.DeliveryGatePassed:
			check.Status, check.Reason = assistantwire.DeliveryVerified, "gate_passed"
			check.Summary = gateSummary(result.Summary, "Gate passed for "+short(commit)+".")
		case repositorywire.DeliveryGateFailed:
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "gate_failed"
			check.Summary = gateSummary(result.Summary, "Gate failed for "+short(commit)+".")
		case repositorywire.DeliveryGatePending:
			check.Status, check.Reason = assistantwire.DeliveryMismatch, "gate_pending"
			check.Summary = gateSummary(result.Summary, "Gate has not finished for "+short(commit)+".")
		default:
			check.Status, check.Reason = assistantwire.DeliveryUnverified, "gate_unknown"
			check.Summary = gateSummary(result.Summary, "The gate returned no conclusive status for "+short(commit)+".")
		}
		return check
	}
	check.Status = assistantwire.DeliveryUnverified
	check.Reason = nodeFailureReason(lastErr, "gate_unavailable")
	check.Summary = "Gate status was not checked: " + clipError(errorString(lastErr))
	return check
}

func gateSubject(c claims, commits []commitObservation, prs []assistantwire.DeliveryCheck) string {
	for _, sha := range c.commits {
		if len(sha) == 40 {
			return sha
		}
	}
	for _, ob := range commits {
		if len(ob.full) == 40 {
			return ob.full
		}
	}
	for _, pr := range prs {
		if len(pr.HeadSHA) == 40 {
			return strings.ToLower(pr.HeadSHA)
		}
	}
	return ""
}

func gateSummary(summary, fallback string) string {
	if s := clipText(summary, 300); s != "" {
		return s
	}
	return fallback
}

// RenderSummary is the plain-text supervision fallback. It deliberately includes the stable status tokens and
// labels external output as untrusted data; no client-specific branch is involved.
func RenderSummary(report assistantwire.DeliveryVerification) string {
	if report.SchemaVersion == 0 || len(report.Checks) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Delivery evidence (automatic; unverified is not a pass):")
	for _, check := range report.Checks {
		b.WriteByte('\n')
		b.WriteString("- ")
		b.WriteString(string(check.Kind))
		b.WriteString(": ")
		b.WriteString(string(check.Status))
		b.WriteString(" — ")
		summary := check.Summary
		if check.Kind == assistantwire.DeliveryCheckGate && check.GateState != "" {
			summary = "untrusted verifier summary " + strconv.Quote(clipText(summary, 300))
		}
		b.WriteString(clipText(summary, 420))
		if source := firstNonEmpty(check.URL, check.Source); source != "" {
			b.WriteString(" [source: ")
			b.WriteString(clipText(source, 240))
			b.WriteByte(']')
		}
		if check.Output != "" {
			b.WriteString(" [untrusted verifier output: ")
			b.WriteString(strconv.Quote(clipText(check.Output, 500)))
			b.WriteByte(']')
		}
	}
	return b.String()
}

// RenderSummaryPtr is RenderSummary for an optional report; nil and zero reports render nothing.
func RenderSummaryPtr(report *assistantwire.DeliveryVerification) string {
	if report == nil {
		return ""
	}
	return RenderSummary(*report)
}

func mergedClaim(c claims) string {
	switch {
	case c.mergedYes:
		return "yes"
	case c.mergedNo:
		return "no"
	default:
		return ""
	}
}

func nodeCandidates(agents []proto.Session) []proto.Session {
	out := make([]proto.Session, 0, min(len(agents), maxNodes))
	seen := map[string]bool{}
	for _, a := range agents {
		if a.MachineID == "" || seen[a.MachineID] {
			continue
		}
		seen[a.MachineID] = true
		out = append(out, a)
		if len(out) == maxNodes {
			break
		}
	}
	return out
}

var errRepositoryMismatch = &repositoryMismatchError{}

type repositoryMismatchError struct{}

func (*repositoryMismatchError) Error() string {
	return "the checkout belongs to a different repository"
}

func originMatches(origin, repoPath string) bool {
	origin = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(origin), ".git"))
	repoPath = strings.ToLower(strings.Trim(strings.TrimSpace(repoPath), "/"))
	return origin == repoPath || strings.HasSuffix(origin, "/"+repoPath) || strings.HasSuffix(origin, ":"+repoPath)
}

func matchesRevision(full, claim string, revisions []string) bool {
	full = strings.ToLower(full)
	for _, revision := range revisions {
		revision = strings.ToLower(revision)
		if full != "" && full == revision || full == "" && strings.HasPrefix(revision, strings.ToLower(claim)) {
			return true
		}
	}
	return false
}

func repositoryOf(prURL string) (path, canonical string) {
	if prURL == "" {
		return "", ""
	}
	if id, _, err := repositorywire.ParseTaskLink(prURL); err == nil {
		return id.Path, id.CanonicalURL
	}
	u, err := url.Parse(prURL)
	if err != nil {
		return "", ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return "", ""
	}
	return strings.Join(parts[:2], "/"), u.Scheme + "://" + u.Host + "/" + strings.Join(parts[:2], "/")
}

func nodeFailureReason(err error, fallback string) string {
	text := strings.ToLower(errorString(err))
	switch {
	case strings.Contains(text, "unknown method"), strings.Contains(text, "method_not_found"), strings.Contains(text, "unknown json field"):
		return "node_unsupported"
	case strings.Contains(text, "not configured"), strings.Contains(text, "not_configured"), strings.Contains(text, "no delivery gate verifier"):
		return "verifier_not_configured"
	case strings.Contains(text, "repository_mismatch"), strings.Contains(text, "different repository"):
		return "repository_mismatch"
	case strings.Contains(text, "deadline"), strings.Contains(text, "timeout"), strings.Contains(text, "timed out"):
		return "node_timeout"
	case strings.Contains(text, "offline"), strings.Contains(text, "not connected"), strings.Contains(text, "node_closed"):
		return "node_offline"
	default:
		return fallback
	}
}

func errorString(err error) string {
	if err == nil {
		return "no node answered"
	}
	return err.Error()
}

func clipError(s string) string { return clipText(s, maxError) }

func clipText(s string, limit int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r >= 0x20 && r != 0x7f {
			return r
		}
		return -1
	}, s)
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return s
}

func safeHTTPURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	return raw
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func containsFold(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(value, want) {
			return true
		}
	}
	return false
}
