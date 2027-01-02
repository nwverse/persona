package inboxreconcile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ToolName is the MCP tool identifier for controlled Inbox reconciliation.
const ToolName = "inbox_reconcile"

const (
	maxReasonRunes      = 500
	maxEvidenceURLBytes = 2048
	maxEvidenceRefRunes = 256
	maxReconcileIDBytes = 64
	maxDetailRunes      = 600
	futureSkewTolerance = 5 * time.Minute
	doneByManager       = "manager"
)

// OwedReplyWarning is the non-blocking result notice for a closure that leaves an apparent reply or
// follow-up obligation outstanding. The assistant must relay it to the owner rather than claim the
// conversation was fully answered.
const OwedReplyWarning = "this item still appears to owe an external reply or a promised follow-up; it was marked done anyway, so tell the owner and make sure that reply or follow-up is handled"

// Sentinel errors returned by EvaluateDoneGuard and UndoMatches.
var (
	ErrAlreadyDone    = errors.New("inbox item is already done")
	ErrAlreadyOpen    = errors.New("inbox item is already open")
	ErrNotFound       = errors.New("inbox item not found")
	errExternalReview = errors.New("item is externally routed and cannot be reconciled directly. The assigned supervisor must use inbox_suggest")
)

// ItemVersion computes the optimistic-lock content version of an Inbox item from its ID and Last marker.
// It changes whenever a new message/event arrives in the item, not when read, triaged, or filed.
func ItemVersion(id, last string) string {
	sum := sha256.Sum256([]byte(id + "\x00" + last))
	return hex.EncodeToString(sum[:8])
}

// DoneByOf returns the done_by label for user filing ("user" or "dismissed").
func DoneByOf(dismiss bool) string {
	if dismiss {
		return "dismissed"
	}
	return "user"
}

// DoneByAction returns the done_by label for a bulk Inbox filing action.
func DoneByAction(action string) string {
	switch action {
	case "todo":
		return "todo"
	case "task":
		return "task"
	}
	return DoneByOf(action == "dismiss")
}

// ParsedRequest holds validated inputs for one inbox_reconcile invocation.
type ParsedRequest struct {
	action      assistantwire.InboxReconcileAction
	itemID      assistantwire.ExternalInboxItemID
	version     string
	reason      string
	evidenceURL string
	evidenceRef string
	resolvedAt  time.Time
	reconcileID string
}

func (r ParsedRequest) Action() assistantwire.InboxReconcileAction { return r.action }
func (r ParsedRequest) ItemID() assistantwire.ExternalInboxItemID  { return r.itemID }
func (r ParsedRequest) Version() string                            { return r.version }
func (r ParsedRequest) Reason() string                             { return r.reason }
func (r ParsedRequest) EvidenceURL() string                        { return r.evidenceURL }
func (r ParsedRequest) EvidenceRef() string                        { return r.evidenceRef }
func (r ParsedRequest) ResolvedAt() time.Time                      { return r.resolvedAt }
func (r ParsedRequest) ReconcileID() string                        { return r.reconcileID }

// PrimaryEvidence returns the canonical primary evidence string for response reporting.
func (r ParsedRequest) PrimaryEvidence() string {
	if r.evidenceURL != "" {
		return r.evidenceURL
	}
	return r.evidenceRef
}

// ParseAndValidateRequest decodes and strictly validates an inbox_reconcile JSON payload against now.
func ParseAndValidateRequest(raw json.RawMessage, now time.Time) (ParsedRequest, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ParsedRequest{}, errors.New("arguments are required")
	}
	var in assistantwire.InboxReconcileRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return ParsedRequest{}, fmt.Errorf("invalid arguments: %w", err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return ParsedRequest{}, errors.New("expected a single JSON object")
	}

	action := assistantwire.InboxReconcileAction(strings.ToLower(strings.TrimSpace(string(in.Action))))
	if action == "" {
		action = assistantwire.InboxReconcileDone
	}
	if !action.Valid() {
		return ParsedRequest{}, fmt.Errorf("action %q must be \"done\" or \"undo\"", in.Action)
	}

	itemID := strings.TrimSpace(string(in.ItemID))
	if itemID == "" || hasControlOrWhitespace(itemID) {
		return ParsedRequest{}, errors.New("item_id is required and must not contain whitespace or control characters")
	}

	req := ParsedRequest{
		action: action,
		itemID: assistantwire.ExternalInboxItemID(itemID),
	}

	if action == assistantwire.InboxReconcileUndo {
		recID := strings.TrimSpace(string(in.ReconcileID))
		if recID != "" {
			if len(recID) > maxReconcileIDBytes || hasControlOrWhitespace(recID) {
				return ParsedRequest{}, errors.New("reconcile_id must be a bounded identifier without whitespace or control characters")
			}
			req.reconcileID = recID
		}
		return req, nil
	}

	version := strings.TrimSpace(in.Version)
	if version == "" || hasControlOrWhitespace(version) {
		return ParsedRequest{}, errors.New("version is required for action \"done\" (optimistic lock)")
	}
	req.version = version

	reason := strings.TrimSpace(in.Reason)
	if reason == "" || hasControl(reason) || utf8.RuneCountInString(reason) > maxReasonRunes {
		return ParsedRequest{}, fmt.Errorf("reason is required, must be single-line without control characters, and at most %d characters", maxReasonRunes)
	}
	req.reason = reason

	evURL := strings.TrimSpace(in.EvidenceURL)
	evRef := strings.TrimSpace(in.EvidenceRef)
	if evURL != "" {
		if !validEvidenceURL(evURL) {
			return ParsedRequest{}, errors.New("evidence_url must be a valid http(s) URL without userinfo or control characters")
		}
		req.evidenceURL = evURL
	}
	if evRef != "" {
		if hasControl(evRef) || utf8.RuneCountInString(evRef) > maxEvidenceRefRunes {
			return ParsedRequest{}, fmt.Errorf("evidence_ref must be single-line without control characters and at most %d characters", maxEvidenceRefRunes)
		}
		req.evidenceRef = evRef
	}

	rawResolved := strings.TrimSpace(in.ResolvedAt)
	if rawResolved == "" {
		// The closure is stamped at the current time; an omitted resolution time needs no client clock.
		req.resolvedAt = now.UTC()
	} else {
		resolvedAt, err := time.Parse(time.RFC3339Nano, rawResolved)
		if err != nil {
			return ParsedRequest{}, fmt.Errorf("resolved_at %q must be a valid RFC 3339 timestamp", rawResolved)
		}
		resolvedUTC := resolvedAt.UTC()
		if !now.IsZero() && resolvedUTC.After(now.UTC().Add(futureSkewTolerance)) {
			return ParsedRequest{}, errors.New("resolved_at cannot be in the future")
		}
		req.resolvedAt = resolvedUTC
	}
	return req, nil
}

// ItemSnapshot captures the safety-critical state of one Inbox item under lock for reconciliation guards.
type ItemSnapshot struct {
	exists             bool
	open               bool
	visExcluded        bool
	mergedInto         bool
	externallyRouted   bool
	hasPendingFiling   bool
	version            string
	updatedAt          time.Time
	doneBy             string
	inFlight           bool
	allowOverride      bool
	hasSuggestion      bool
	hasOwnerResponse   bool
	canReply           bool
	itemKind           string
	itemSource         string
	tier               string
	atMe               bool
	alreadyReplied     bool
	hasTwinSession     bool
	explicitTaskFollow bool
	followNext         string
	latestDoneID       string
	latestDoneBy       string
	latestDoneMatches  bool
}

// NewItemSnapshot constructs a base ItemSnapshot for an existing Inbox item.
func NewItemSnapshot(open, visExcluded, mergedInto, externallyRouted, hasPendingFiling bool, version string, updatedAt time.Time, doneBy string) ItemSnapshot {
	return ItemSnapshot{
		exists:           true,
		open:             open,
		visExcluded:      visExcluded,
		mergedInto:       mergedInto,
		externallyRouted: externallyRouted,
		hasPendingFiling: hasPendingFiling,
		version:          version,
		updatedAt:        updatedAt.UTC(),
		doneBy:           doneBy,
	}
}

// WithWorkflow records in-flight handling, pending suggestions, and unjudged owner-response state.
func (s ItemSnapshot) WithWorkflow(inFlight, hasSuggestion, hasOwnerResponse bool) ItemSnapshot {
	s.inFlight = inFlight
	s.hasSuggestion = hasSuggestion
	s.hasOwnerResponse = hasOwnerResponse
	return s
}

// WithReply records reply-obligation inputs matching inboxfollow's reply-obligation guard.
func (s ItemSnapshot) WithReply(canReply bool, itemKind, itemSource, tier string, atMe, alreadyReplied, hasTwinSession, explicitTaskFollow bool, followNext string) ItemSnapshot {
	s.canReply = canReply
	s.itemKind = itemKind
	s.itemSource = itemSource
	s.tier = tier
	s.atMe = atMe
	s.alreadyReplied = alreadyReplied
	s.hasTwinSession = hasTwinSession
	s.explicitTaskFollow = explicitTaskFollow
	s.followNext = strings.TrimSpace(followNext)
	return s
}

// WithLatestDone records the latest ChainDone entry metadata for exact undo verification.
func (s ItemSnapshot) WithLatestDone(chainID, by string, matchesDoneAt bool) ItemSnapshot {
	s.latestDoneID = strings.TrimSpace(chainID)
	s.latestDoneBy = strings.TrimSpace(by)
	s.latestDoneMatches = matchesDoneAt
	return s
}

// WithOwnerOverride attaches the manager's setting, never a tool argument.
func (s ItemSnapshot) WithOwnerOverride(allowed bool) ItemSnapshot {
	s.allowOverride = allowed
	return s
}

// DoneDetail records actual use only. Keep the markers even when the evidence is long. A still-owed
// external reply is recorded as a reminder, never as a refusal.
func (s ItemSnapshot) DoneDetail(detail string) string {
	prefix := ""
	if s.allowOverride && s.pendingWork() != nil {
		prefix = "override=true · "
	}
	suffix := ""
	if OwesExternalReply(s) {
		suffix = " · reply_owed=true"
	}
	if prefix == "" && suffix == "" {
		return clipRunes(detail, maxDetailRunes)
	}
	budget := maxDetailRunes - utf8.RuneCountInString(prefix) - utf8.RuneCountInString(suffix)
	if budget < 0 {
		budget = 0
	}
	body := clipRunes(detail, budget)
	if budget == 0 {
		body = ""
	}
	return prefix + body + suffix
}

// EvaluateGuard dispatches EvaluateDoneGuard or EvaluateUndoGuard based on req.Action().
func EvaluateGuard(req ParsedRequest, snap ItemSnapshot) error {
	if req.action == assistantwire.InboxReconcileUndo {
		return EvaluateUndoGuard(req, snap)
	}
	return EvaluateDoneGuard(req, snap)
}

// EvaluateDoneGuard applies all fail-closed safety guards before marking an Inbox item done.
// Returns ErrAlreadyDone when the item is already closed so callers can answer idempotently.
func EvaluateDoneGuard(req ParsedRequest, snap ItemSnapshot) error {
	if !snap.exists || snap.visExcluded {
		return ErrNotFound
	}
	if snap.mergedInto {
		return errors.New("item is merged into another row; reconcile the surviving row instead")
	}
	if snap.externallyRouted {
		return errExternalReview
	}
	if snap.hasPendingFiling {
		return errors.New("item has a pending filing write; retry after it settles")
	}
	if !snap.open {
		return ErrAlreadyDone
	}
	if req.version != snap.version {
		return fmt.Errorf("version mismatch: expected %q, current is %q; re-read the item before reconciling", req.version, snap.version)
	}
	if !snap.updatedAt.IsZero() && req.resolvedAt.Before(snap.updatedAt) {
		return fmt.Errorf("watermark guard: resolved_at (%s) predates the item's latest update (%s); newer follow-up arrived after resolution",
			req.resolvedAt.Format(time.RFC3339), snap.updatedAt.Format(time.RFC3339))
	}
	if snap.inFlight {
		return errors.New("item has an active handling turn in flight; wait until it settles before reconciling")
	}
	if snap.allowOverride {
		return nil
	}
	return snap.pendingWork()
}

// pendingWork is the complete set of checks the owner may lift. An owed external reply is not one of
// them: closing is allowed and the closure carries a reminder instead.
func (snap ItemSnapshot) pendingWork() error {
	if snap.hasSuggestion {
		return errors.New("item holds a pending suggestion awaiting owner confirmation; cannot bypass it")
	}
	if snap.hasOwnerResponse {
		return errors.New("item has an unjudged owner response pending settlement; cannot bypass it")
	}
	return nil
}

// EvaluateUndoGuard checks whether an item can safely be reopened by action="undo".
// Returns ErrAlreadyOpen when the item is already open so callers can answer idempotently.
func EvaluateUndoGuard(req ParsedRequest, snap ItemSnapshot) error {
	if !snap.exists || snap.visExcluded {
		return ErrNotFound
	}
	if snap.mergedInto {
		return errors.New("item is merged into another row; unmerge or undo the surviving row instead")
	}
	if snap.externallyRouted {
		return errExternalReview
	}
	if snap.hasPendingFiling {
		return errors.New("item has a pending filing write; retry after it settles")
	}
	if snap.open {
		return ErrAlreadyOpen
	}
	if req.reconcileID != "" {
		if !snap.latestDoneMatches || snap.latestDoneID != req.reconcileID || snap.latestDoneBy != doneByManager {
			return fmt.Errorf("reconcile_id %q does not match the item's current closure; refusing to undo an unrelated state change", req.reconcileID)
		}
	}
	return nil
}

// OwesExternalReply reports whether the item still owes a human reply or promised follow-up step. It no
// longer blocks closure: callers record the reminder in the audit detail and result warning. It mirrors
// inboxfollow's strict reply-obligation boundary.
func OwesExternalReply(snap ItemSnapshot) bool {
	if snap.followNext != "" {
		return true
	}
	switch {
	case !snap.canReply:
		return false
	case snap.itemKind == "bot" || snap.itemKind == "post" || snap.itemKind == "assistant_post" || snap.itemSource == "assistant":
		return false
	case snap.tier == "fyi" || snap.tier == "noise":
		return false
	case snap.alreadyReplied:
		return false
	case snap.itemKind == "group" && snap.tier == "" && !snap.atMe && !snap.hasTwinSession && !snap.explicitTaskFollow:
		return false
	default:
		return true
	}
}

// FormatAuditDetail renders a bounded, single-line audit string stored on the Inbox item's ChainDone entry.
func FormatAuditDetail(req ParsedRequest) string {
	parts := []string{req.reason}
	if req.evidenceURL != "" {
		parts = append(parts, "evidence="+req.evidenceURL)
	}
	if req.evidenceRef != "" {
		parts = append(parts, "ref="+req.evidenceRef)
	}
	parts = append(parts, "resolved_at="+req.resolvedAt.UTC().Format(time.RFC3339))
	return clipRunes(strings.Join(parts, " · "), maxDetailRunes)
}

// Host supplies the Inbox read/write hooks required to run inbox_reconcile.
type Host interface {
	Prepare(ctx context.Context) error
	Apply(ctx context.Context, req ParsedRequest, detail string, now time.Time) (assistantwire.InboxReconcileResult, error)
}

// Run validates permissions and arguments, applies the guarded reconciliation or undo via host,
// and encodes the structured JSON response.
func Run(ctx context.Context, host Host, raw json.RawMessage) (string, error) {
	if host == nil {
		return "", errors.New("inbox reconciliation is unavailable")
	}
	if err := host.Prepare(ctx); err != nil {
		return "", err
	}
	now := time.Now().UTC()
	req, err := ParseAndValidateRequest(raw, now)
	if err != nil {
		return "", err
	}
	detail := ""
	if req.Action() == assistantwire.InboxReconcileDone {
		detail = FormatAuditDetail(req)
	}
	res, err := host.Apply(ctx, req, detail, now)
	if err != nil {
		return "", err
	}
	out, err := json.Marshal(res)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func validEvidenceURL(raw string) bool {
	if len(raw) > maxEvidenceURLBytes || hasControlOrWhitespace(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Host == "" || u.User != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme == "https" || scheme == "http"
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	})
}

func hasControlOrWhitespace(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	})
}

func clipRunes(s string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	n := 0
	for i := range s {
		if n == limit {
			return strings.TrimSpace(s[:i])
		}
		n++
	}
	return s
}
