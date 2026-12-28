package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

const (
	auditTool        = "kimai_time_review"
	auditPageEntries = 20
)

func timeReviewTool() tool {
	text := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	return tool{Name: auditTool,
		Description: "Review one to 31 dates in the current Kimai account's time zone. Use days first. Distinguish the sum of elapsed intervals, unique coverage, overlapping seconds and excess time. Compare saved duration only for fully contained stopped entries. Explain running timers and any difference without assuming an error or inferring pay. Use separate details only when requested and reply in the owner's language. Never changes a timer.",
		InputSchema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"from", "through"},
			"properties": map[string]any{
				"from":     text("First account date, YYYY-MM-DD."),
				"through":  text("Last account date inclusive, YYYY-MM-DD. Today or earlier."),
				"section":  map[string]any{"type": "string", "enum": []string{"days", "overlaps", "entries"}, "description": "Daily totals by default. Overlaps and entries include personal IDs and local timestamps."},
				"as_of":    text("Copy the review timestamp exactly together with revision to inspect the same period or continue."),
				"revision": text("Copy the revision with as_of to verify the original records and time boundary."),
				"offset":   map[string]any{"type": "integer", "minimum": 0, "description": "Start at zero or follow next_offset with the same section, dates, as_of and revision."},
			}},
	}
}

type auditArgs struct {
	From     string `json:"from"`
	Through  string `json:"through"`
	Section  string `json:"section"`
	AsOf     string `json:"as_of"`
	Revision string `json:"revision"`
	Offset   int    `json:"offset"`
}

type auditPage struct {
	auditReport
	Section  string `json:"section"`
	Revision string `json:"revision"`
	Matches  int    `json:"matches"`
	Next     int    `json:"next_offset,omitempty"`
}

func parseAudit(raw json.RawMessage, now time.Time) (auditArgs, time.Time, error) {
	var q auditArgs
	if len(raw) > 4096 || decodeStrictObject(raw, 4096, &q, true, "from", "through", "section", "offset", "as_of", "revision") != nil {
		return q, now, errAuditRange
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return q, now, errAuditRange
	}
	for _, v := range fields {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return q, now, errAuditRange
		}
	}
	if fields["section"] == nil {
		q.Section = "days"
	}
	if q.Section != "days" && q.Section != "overlaps" && q.Section != "entries" {
		return q, now, errAuditRange
	}
	first, err := time.Parse(time.DateOnly, q.From)
	last, other := time.Parse(time.DateOnly, q.Through)
	if err != nil || other != nil || last.Before(first) || !last.Before(first.AddDate(0, 0, maxAuditDays)) {
		return q, now, errAuditRange
	}
	if q.Offset < 0 || q.Offset%auditPageEntries != 0 || q.Section == "days" && q.Offset != 0 {
		return q, now, errAuditChanged
	}
	if fields["as_of"] != nil || fields["revision"] != nil || q.Offset != 0 {
		stamp, err := time.Parse(time.RFC3339, q.AsOf)
		if err != nil || stamp.After(now) || stamp.UTC().Format(time.RFC3339) != q.AsOf || len(q.Revision) != 64 {
			return q, now, errAuditChanged
		}
		if _, err := hex.DecodeString(q.Revision); err != nil {
			return q, now, errAuditChanged
		}
		now = stamp
	}
	return q, now.UTC().Truncate(time.Second), nil
}

func timeRevision(base string, me auditUser, span auditSpan, entries []auditEntry, report auditReport) (string, error) {
	h := sha256.New()
	if err := json.NewEncoder(h).Encode([]any{"kimai-time-review-v1", base, me, span.upper, report}); err != nil {
		return "", errAuditData
	}
	// A carry-in can change its original start without changing the
	// clipped interval. Include the source timing in the revision too.
	for _, e := range entries {
		fmt.Fprintf(h, "%d/%d/%d/%d/%t/%t\n", e.id, e.start, e.stop, e.saved, e.running, e.known)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func reviewPage(q auditArgs, report auditReport, token string) (string, error) {
	if q.Revision != "" && token != q.Revision {
		return "", errAuditChanged
	}
	page := auditPage{auditReport: report, Section: q.Section, Revision: token}
	page.Days, page.Overlaps, page.Entries = nil, nil, nil
	switch q.Section {
	case "days":
		page.Days = report.Days
		page.Matches = len(report.Days)
	case "overlaps", "entries":
		page.Matches = len(report.Overlaps)
		if q.Section == "entries" {
			page.Matches = len(report.Entries)
		}
		if q.Offset > 0 && q.Offset >= page.Matches {
			return "", errAuditChanged
		}
		end := min(page.Matches, q.Offset+auditPageEntries)
		if end < page.Matches {
			page.Next = end
		}
		if q.Section == "entries" {
			page.Entries = report.Entries[q.Offset:end]
		} else {
			page.Overlaps = report.Overlaps[q.Offset:end]
		}
	}
	raw, err := json.Marshal(page)
	if err != nil || len(raw) > 48<<10 {
		return "", errAuditData
	}
	return string(raw), nil
}

func (c auditReader) review(ctx context.Context, q auditArgs, now time.Time) (string, error) {
	me, err := c.auditUser(ctx)
	if err != nil {
		return "", err
	}
	span, err := newAuditSpan(me.Zone, q.From, q.Through, now)
	if err != nil {
		return "", err
	}
	first, err := c.auditSnapshot(ctx, span, me.ID)
	if err != nil {
		return "", err
	}
	again, err := c.auditSnapshot(ctx, span, me.ID)
	if err != nil {
		return "", err
	}
	if !slices.Equal(first, again) {
		return "", errAuditChanged
	}
	current, err := c.auditUser(ctx)
	if err != nil {
		return "", err
	}
	if current != me {
		return "", errAuditChanged
	}
	report, err := measureTime(ctx, span, first)
	if err != nil {
		return "", err
	}
	token, err := timeRevision(c.base, me, span, first, report)
	if err != nil {
		return "", err
	}
	return reviewPage(q, report, token)
}

func (a *app) reviewTime(ctx context.Context, c *client, raw json.RawMessage, now time.Time) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	local := textsFor(c.locale)
	q, at, err := parseAudit(raw, now)
	if err == nil {
		reader := auditReader{client: c, owner: a}
		text, e := reader.review(ctx, q, at)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if current, _, _ := a.snapshot(); current != c {
			return "", errors.New(local.reviewChanged)
		}
		if e == nil {
			a.record(c, nil)
			return text, nil
		}
		err = e
		if err != errAuditLimit && err != errAuditRange && err != errAuditChanged {
			if err == errAuditData {
				a.record(c, errors.New(local.reviewData))
			} else {
				a.record(c, err)
			}
		}
	}
	switch err {
	case errAuditData:
		return "", errors.New(local.reviewData)
	case errAuditLimit:
		return "", errors.New(local.reviewLimit)
	case errAuditChanged:
		return "", errors.New(local.reviewChanged)
	case errAuditRange:
		return "", errors.New(local.reviewRange)
	}
	return "", err
}
