package program

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/sdk/go/textfmt"
	"github.com/nwverse/persona/sdk/go/wire"
	portable "github.com/nwverse/persona/server/extensions/mail"
)

type ArchiveSource interface {
	ListAccounts() ([]MailAccount, error)
	IntakeMailboxes(context.Context, string) ([]string, error)
	OpenArchive(string) mailwire.Archive
}

func (s *Service) changes(ctx context.Context, p wire.ConnectorChangesParams) (mailwire.Changes, error) {
	return CollectArchive(ctx, s, p.Cursor)
}

const archiveSoftBudget = 45 * time.Second

// Scheduling state belongs to the process, never the persisted UID map.
type archiveRotation struct {
	mu             sync.Mutex
	lastArchivedAt map[string]time.Time
}

type accountScan struct {
	account               MailAccount
	code, summaries, gaps string
	discovered, more      bool
	total, done           int
}

type folderScan struct {
	owner    *accountScan
	box, key string
	last     time.Time
}

// CollectArchive returns a private checkpoint for publication after ingestion.
func CollectArchive(ctx context.Context, s ArchiveSource, cursor string) (mailwire.Changes, error) {
	if service, ok := s.(*Service); ok {
		return service.rotation.collect(ctx, s, cursor, service.now)
	}
	return new(archiveRotation).collect(ctx, s, cursor, time.Now)
}

func (r *archiveRotation) collect(parent context.Context, s ArchiveSource, cursor string, now func() time.Time) (mailwire.Changes, error) {
	var out mailwire.Changes
	out.Next = cursor
	budget := archiveSoftBudget
	if d, ok := parent.Deadline(); ok {
		budget = min(budget, time.Until(d)-10*time.Second)
	}
	deadline := now().Add(budget)
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	stopped := func() bool { return ctx.Err() != nil || !now().Before(deadline) }
	if stopped() {
		out.More = true
		return out, parent.Err()
	}
	accounts, err := s.ListAccounts()
	note := func(stage string, id MailAccountID, code string) {
		out.Notes = append(out.Notes, mailwire.SyncNote{Stage: "archive_" + stage, Account: id, Code: code})
	}
	note("accounts", "", readCode(err))
	if err != nil {
		out.Failure = readCode(err)
		return out, parent.Err()
	}
	archive := s.OpenArchive(cursor)
	for _, a := range accounts {
		out.Accounts = append(out.Accounts, a.ID)
	}
	var scans []*accountScan
	var folders []folderScan
	read := func(f folderScan) error {
		scan := f.owner
		a := scan.account
		if scan.code == "login_refused" {
			return nil
		}
		// Rotate slow attempts too, so one stalled folder cannot monopolize every page.
		r.mu.Lock()
		if r.lastArchivedAt == nil {
			r.lastArchivedAt = make(map[string]time.Time)
		}
		r.lastArchivedAt[f.key] = now()
		r.mu.Unlock()
		page, err := archive.ReadFolder(ctx, a.ID, f.box)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		scan.done++
		first, gap := readCode(page.FirstErr), readCode(page.GapErr)
		scan.summaries, scan.gaps = prefer(scan.summaries, first), prefer(scan.gaps, gap)
		scan.more = scan.more || page.More
		out.More = out.More || page.More
		if first == "login_refused" || gap == "login_refused" {
			scan.code = "login_refused"
		}
		// ReadFolder already advanced the checkpoint. Finish all receipts with
		// snippets if the budget expires while fetching optional bodies.
		for _, item := range page.Messages {
			m := item.Summary
			text := m.Snippet
			if len(out.Batches) < 10 && scan.code != "login_refused" && !stopped() {
				full, err := archive.GetMessage(ctx, a.ID.String(), m.UID, f.box)
				if full != nil && strings.TrimSpace(full.Text) != "" {
					text = full.Text
				}
				if errors.Is(err, mailwire.ErrLoginRefused) {
					scan.code = "login_refused"
				}
				code := ""
				if err != nil || full == nil || full.BodyDegraded {
					code = "body_unavailable"
				}
				note("body", a.ID, code)
			}
			out.Batches = append(out.Batches, archiveMessage(a, m, item.Receipt, text))
		}
		return nil
	}
	for _, a := range accounts {
		if stopped() {
			break
		}
		// Include the wait for the account lock in discovery's allowance.
		// The IMAP command timeout alone starts only after the lock is held.
		discovery, done := context.WithTimeout(ctx, networkTimeout)
		boxes, err := s.IntakeMailboxes(discovery, a.ID.String())
		done()
		if stopped() {
			break
		}
		scan := &accountScan{account: a, code: readCode(err), discovered: err == nil}
		scans = append(scans, scan)
		note("folders", a.ID, scan.code)
		if scan.code == "login_refused" || scan.code == "timeout" {
			continue
		}
		if err != nil {
			boxes = []string{"INBOX"}
		}
		scan.total = len(boxes)
		for _, box := range boxes {
			if stopped() {
				break
			}
			key := portable.FolderKey(a.ID, box)
			r.mu.Lock()
			last := r.lastArchivedAt[key]
			r.mu.Unlock()
			f := folderScan{scan, box, key, last}
			// Start cold inboxes during discovery so slow LIST calls cannot
			// discard an entire page of opportunities to make progress.
			if last.IsZero() && strings.EqualFold(box, "INBOX") {
				if err := read(f); err != nil {
					return mailwire.Changes{}, err
				}
			} else {
				folders = append(folders, f)
			}
		}
	}
	slices.SortStableFunc(folders, func(a, b folderScan) int { return a.last.Compare(b.last) })
	for _, f := range folders {
		if stopped() {
			break
		}
		if err := read(f); err != nil {
			return mailwire.Changes{}, err
		}
	}
	for _, scan := range scans {
		id := scan.account.ID
		complete := scan.done == scan.total && !scan.more && scan.summaries == ""
		if scan.summaries != "" || scan.discovered && scan.done == scan.total && scan.done > 0 {
			note("summaries", id, scan.summaries)
		}
		if scan.gaps != "" || scan.discovered && complete {
			note("gap", id, scan.gaps)
		}
		code := prefer(prefer(scan.code, scan.summaries), scan.gaps)
		if code != "" || complete {
			note("account", id, code)
		}
		out.Failure = prefer(out.Failure, code)
	}
	truncated := stopped()
	out.More = out.More || truncated
	out.Next = archive.Cursor(out.Failure == "" && !truncated)
	return out, parent.Err()
}

func prefer(current, next string) string {
	if current == "" || next == "login_refused" {
		return next
	}
	return current
}

func readCode(err error) string {
	var ne net.Error
	switch {
	case err == nil:
		return ""
	case errors.Is(err, mailwire.ErrLoginRefused):
		return "login_refused"
	case errors.Is(err, ErrTimedOut) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	}
	return "failed"
}

func archiveMessage(a MailAccount, m MailSummary, receipt, text string) wire.ConnectorChatBatch {
	at, _ := time.Parse(time.RFC3339, m.Date)
	addr, name := strings.ToLower(m.From.Email), m.From.Name
	if name == "" {
		name = addr
	}
	return wire.ConnectorChatBatch{
		Chat: &wire.ConnectorArchiveChat{ID: a.ID.String() + "-" + addr, Name: name + " · 邮件", Kind: "mail"},
		Messages: []wire.ConnectorArchiveMessage{{ID: receipt, SenderID: addr, SenderName: name, At: at, Type: "TEXT",
			SenderHandles: []wire.KBHandle{{Kind: "email", Value: addr}},
			Mine:          strings.EqualFold(addr, a.Email),
			Text:          "【" + m.Subject + "】" + textfmt.Clip(strings.TrimSpace(text), 4000)}},
	}
}
