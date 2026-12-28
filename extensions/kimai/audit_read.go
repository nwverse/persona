package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
)

const (
	auditPageSize   = 50
	maxStoppedPages = 6
)

type auditPagination struct {
	page, size, total, pages int
}

func (p *auditPagination) read(h http.Header) bool {
	number := func(key string) int {
		values := h.Values(key)
		if len(values) != 1 || len(values[0]) > 10 {
			return -1
		}
		n, err := strconv.ParseUint(values[0], 10, 31)
		if err != nil {
			return -1
		}
		return int(n)
	}
	p.page = number("X-Page")
	p.size = number("X-Per-Page")
	p.total = number("X-Total-Count")
	p.pages = number("X-Total-Pages")
	if p.page < 1 || p.total < 0 || p.size != auditPageSize {
		return false
	}
	if p.total == 0 {
		return p.page == 1 && (p.pages == 0 || p.pages == 1)
	}
	return p.page <= p.pages && p.pages == 1+(p.total-1)/p.size
}

type auditUser struct {
	ID   int64  `json:"id"`
	Zone string `json:"timezone"`
}

type auditReader struct {
	*client
	owner *app
}

// A review spans several HTTP calls. Do not start the next request
// with a client that has since been removed from this installation.
func (c auditReader) current(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if live, _, _ := c.owner.snapshot(); live != c.client {
		return errAuditChanged
	}
	return nil
}

func (c auditReader) auditUser(ctx context.Context) (auditUser, error) {
	if err := c.current(ctx); err != nil {
		return auditUser{}, err
	}
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, "/users/me", nil, nil, &raw, false); err != nil {
		return auditUser{}, err
	}
	var me auditUser
	if decodeStrictObject(raw, 256<<10, &me, false, "id", "timezone") != nil || me.ID < 1 || me.Zone == "" {
		return auditUser{}, errAuditData
	}
	return me, nil
}

type auditRecord struct {
	ID       int64   `json:"id"`
	User     int64   `json:"user"`
	Begin    string  `json:"begin"`
	End      *string `json:"end"`
	Duration *int64  `json:"duration"`
}

type auditRows []auditRecord

// Read only identity, timing and duration. Full objects can carry private
// descriptions and rates. Do not hold them while reading another page.
func (rows *auditRows) UnmarshalJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('[') {
		return errAuditData
	}
	var result auditRows
	for d.More() {
		if len(result) >= auditPageSize {
			return errAuditData
		}
		var item json.RawMessage
		var record auditRecord
		if d.Decode(&item) != nil || decodeStrictObject(item, 256<<10, &record, false, "id", "user", "begin", "end", "duration") != nil ||
			len(record.Begin) > 40 || record.End != nil && len(*record.End) > 40 {
			return errAuditData
		}
		result = append(result, record)
	}
	if token, err := d.Token(); err != nil || token != json.Delim(']') {
		return errAuditData
	}
	*rows = result
	return nil
}

func auditTimestamp(text string) (int64, bool) {
	// Kimai can serialize ISO 8601 offsets as +0200 or +02:00.
	if len(text) == 24 && (text[19] == '+' || text[19] == '-') {
		text = text[:22] + ":" + text[22:]
	}
	stamp, err := time.Parse(time.RFC3339, text)
	_, offset := stamp.Zone()
	if err != nil || stamp.Nanosecond() != 0 || stamp.Year() < 1 || offset < -14*3600 || offset > 14*3600 {
		return 0, false
	}
	// time.Parse can accept out-of-range offset minutes after normalizing
	// them. Only accept the service's whole-second ISO spellings.
	if stamp.Format(time.RFC3339) != text && stamp.Format("2006-01-02T15:04:05-07:00") != text {
		return 0, false
	}
	return stamp.Unix(), true
}

func (r auditRecord) checked(owner int64, running bool) (auditEntry, error) {
	start, ok := auditTimestamp(r.Begin)
	if r.User != owner || r.ID <= 0 || !ok || (r.End == nil) != running {
		return auditEntry{}, errAuditData
	}
	entry := auditEntry{id: r.ID, start: start, running: running}
	if !running {
		end, ok := auditTimestamp(*r.End)
		if !ok || end < start {
			return auditEntry{}, errAuditData
		}
		entry.stop = end
		if r.Duration != nil {
			if *r.Duration < 0 || *r.Duration > 1<<31-1 || end == start && *r.Duration != 0 {
				return auditEntry{}, errAuditData
			}
			entry.saved, entry.known = *r.Duration, true
		}
	}
	return entry, nil
}

func (c auditReader) auditScan(ctx context.Context, span auditSpan, owner int64, running bool) ([]auditEntry, error) {
	query := url.Values{"size": {strconv.Itoa(auditPageSize)}, "active": {"0"}, "orderBy": {"end"}, "order": {"DESC"},
		"end": {span.upper}, "full": {"false"}}
	if running {
		query.Set("active", "1")
		query.Set("orderBy", "begin")
	}
	var result []auditEntry
	seen := map[int64]bool{}
	total := -1
	var last int64
	for page := 1; page <= maxStoppedPages; page++ {
		if err := c.current(ctx); err != nil {
			return nil, err
		}
		query.Set("page", strconv.Itoa(page))
		var meta auditPagination
		var rows auditRows
		if err := c.request(ctx, http.MethodGet, "/timesheets", query, nil, &rows, false, &meta); err != nil {
			return nil, err
		}
		if meta.page != page || len(rows) != min(meta.size, meta.total-(page-1)*meta.size) {
			return nil, errAuditData
		}
		if total >= 0 && meta.total != total {
			return nil, errAuditChanged
		}
		total = meta.total
		if running && meta.pages > 1 {
			return nil, errAuditLimit
		}
		for _, row := range rows {
			entry, err := row.checked(owner, running)
			if err != nil {
				return nil, err
			}
			stamp := entry.stop
			if running {
				stamp = entry.start
			}
			if seen[entry.id] || len(seen) > 0 && stamp > last {
				return nil, errAuditData
			}
			seen[entry.id] = true
			last = stamp
			if entry.start < span.end && (running || entry.stop > span.begin) {
				result = append(result, entry)
			}
		}
		// The API's date filters both apply to begin. Stopped records
		// are ordered by end instead, so older starts are included and
		// the scan can stop once no later page can reach this interval.
		if page >= meta.pages || !running && last <= span.begin {
			return result, nil
		}
	}
	return nil, errAuditLimit
}

func (c auditReader) auditSnapshot(ctx context.Context, span auditSpan, owner int64) ([]auditEntry, error) {
	entries, err := c.auditScan(ctx, span, owner, true)
	if err != nil {
		return nil, err
	}
	past, err := c.auditScan(ctx, span, owner, false)
	if err != nil {
		return nil, err
	}
	entries = append(entries, past...)
	slices.SortFunc(entries, func(a, b auditEntry) int {
		return cmp.Compare(a.id, b.id)
	})
	for i := 1; i < len(entries); i++ {
		if entries[i].id == entries[i-1].id {
			return nil, errAuditChanged
		}
	}
	return entries, nil
}
