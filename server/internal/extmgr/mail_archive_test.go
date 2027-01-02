package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/conformance/mailtest"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/mailwire"
)

// pagedMail is one account's inbox, paged by before_uid like the IMAP listing: newest first, NextBeforeUID the
// lowest UID of the page whenever there is more.
type pagedMail struct {
	inboxOnlyMail
	validity uint32
	msgs     []mailwire.MailSummary // ascending UID
	failOld  bool                   // pages below the newest fail, as a slow server's would time out
}

var mailTestBase = time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)

func (m *pagedMail) add(from, to uint32) {
	for uid := from; uid <= to; uid++ {
		m.msgs = append(m.msgs, mailwire.MailSummary{AccountID: "acc", Mailbox: "INBOX", UID: uid, Subject: fmt.Sprint("mail ", uid),
			From: mailwire.Address{Email: "sender@example.com"}, Date: mailTestBase.Add(time.Duration(uid) * time.Minute).Format(time.RFC3339),
			Snippet: "snippet"})
	}
}

func (m *pagedMail) ListAccounts() ([]mailwire.MailAccount, error) {
	return []mailwire.MailAccount{{ID: "acc", Email: "me@example.com"}}, nil
}

func (m *pagedMail) ListMessages(_ context.Context, opts mailwire.ListOptions) (*mailwire.ListResult, error) {
	if m.failOld && opts.BeforeUID != 0 {
		return nil, errors.New("i/o timeout")
	}
	var below []mailwire.MailSummary
	for _, s := range m.msgs {
		if opts.BeforeUID == 0 || s.UID < opts.BeforeUID {
			below = append(below, s)
		}
	}
	res := &mailwire.ListResult{UIDValidity: m.validity}
	if len(below) > opts.Limit {
		below = below[len(below)-opts.Limit:]
		res.HasMore, res.NextBeforeUID = true, below[0].UID
	}
	for i := len(below) - 1; i >= 0; i-- {
		res.Messages = append(res.Messages, below[i])
	}
	return res, nil
}

func (m *pagedMail) GetMessage(context.Context, string, uint32, string) (*mailwire.MailMessage, error) {
	return nil, errors.New("not in this test")
}

func archiveMail(t *testing.T, m *pagedMail, cursor string, calls int, wantPartial ...bool) ([]uint32, string, bool) {
	t.Helper()
	c := mailFixture{h: &Manager{mail: m}}
	var uids []uint32
	more := true
	for i := 0; i < calls && more; i++ {
		batches, next, again, err := c.Changes(context.Background(), cursor, 20)
		var partial mailArchiveReadError
		if (err != nil) != (len(wantPartial) != 0 && wantPartial[0]) || err != nil && !errors.As(err, &partial) {
			t.Fatalf("unexpected archive read error: %v", err)
		}
		for _, b := range batches {
			id := b.Messages[0].ID
			if i := strings.LastIndexByte(id, ':'); i >= 0 {
				id = id[i+1:]
			}
			uid, err := strconv.ParseUint(id, 10, 32)
			if err != nil {
				t.Fatalf("invalid mail message ID %q: %v", b.Messages[0].ID, err)
			}
			uids = append(uids, uint32(uid))
		}
		cursor, more = next, again
	}
	return uids, cursor, more
}

func uidRange(from, to uint32) []uint32 {
	var out []uint32
	for uid := from; uid <= to; uid++ {
		out = append(out, uid)
	}
	return out
}

func sortedCopy(uids []uint32) []uint32 {
	out := slices.Clone(uids)
	slices.Sort(out)
	return out
}

func cursorOf(t *testing.T, raw string) map[string]uint32 {
	t.Helper()
	var c map[string]uint32
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatalf("cursor %q: %v", raw, err)
	}
	return c
}

func TestMailArchiveFillsGapAboveCursor(t *testing.T) {
	m := &pagedMail{validity: 1}
	m.add(1, 220)
	uids, cursor, more := archiveMail(t, m, `{"acc":100,"acc#v":1}`, 1)
	if !slices.Equal(uids, uidRange(101, 220)) || more {
		t.Fatalf("archived %d mails (more %v): %v", len(uids), more, uids)
	}
	if c := cursorOf(t, cursor); c["acc"] != 220 || c["acc#v"] != 1 || c["acc#h"] != 0 || c["acc#f"] != 0 {
		t.Fatalf("cursor = %s", cursor)
	}
}

func TestMailArchiveLargeGapAcrossCalls(t *testing.T) {
	m := &pagedMail{validity: 1}
	m.add(1, 500)
	uids, cursor, more := archiveMail(t, m, `{"acc":100,"acc#v":1}`, 1)
	if len(uids) != mailArchivePages*mailArchivePage || !more {
		t.Fatalf("first call archived %d (more %v)", len(uids), more)
	}
	if c := cursorOf(t, cursor); c["acc"] != 500 || c["acc#f"] != 100 || c["acc#h"] == 0 {
		t.Fatalf("cursor after the first call = %s", cursor)
	}
	m.add(501, 550)
	rest, cursor, more := archiveMail(t, m, cursor, 10)
	all := append(uids, rest...)
	if !slices.Equal(sortedCopy(all), uidRange(101, 550)) || more {
		t.Fatalf("archived %d mails, more %v", len(all), more)
	}
	if c := cursorOf(t, cursor); c["acc"] != 550 || c["acc#h"] != 0 {
		t.Fatalf("final cursor = %s", cursor)
	}
}

func TestMailArchiveRestartsOnUIDValidityChange(t *testing.T) {
	m := &pagedMail{validity: 2}
	m.add(1, 15)
	newest := mailTestBase.Add(5 * time.Minute).Unix()
	uids, cursor, _ := archiveMail(t, m, fmt.Sprintf(`{"acc":500,"acc#v":1,"acc#t":%d}`, newest), 1)
	if !slices.Equal(uids, uidRange(6, 15)) {
		t.Fatalf("archived %v", uids)
	}
	c := cursorOf(t, cursor)
	if c["acc"] != 15 || c["acc#v"] != 2 || int64(c["acc#t"]) != mailTestBase.Add(15*time.Minute).Unix() {
		t.Fatalf("cursor = %s", cursor)
	}
	if again, _, _ := archiveMail(t, m, cursor, 1); len(again) != 0 {
		t.Fatalf("archived again: %v", again)
	}
}

func TestMailArchiveLegacyCursor(t *testing.T) {
	m := &pagedMail{validity: 7}
	m.add(1, 8)
	uids, cursor, more := archiveMail(t, m, `{"acc":5}`, 1)
	if !slices.Equal(uids, uidRange(6, 8)) || more {
		t.Fatalf("archived %v (more %v)", uids, more)
	}
	if c := cursorOf(t, cursor); c["acc"] != 8 || c["acc#v"] != 7 {
		t.Fatalf("cursor = %s", cursor)
	}
}

func TestMailArchiveFirstRunNewestPage(t *testing.T) {
	m := &pagedMail{validity: 1}
	m.add(1, 100)
	uids, cursor, more := archiveMail(t, m, "", 3)
	if !slices.Equal(uids, uidRange(61, 100)) || more {
		t.Fatalf("archived %v (more %v)", uids, more)
	}
	if c := cursorOf(t, cursor); c["acc"] != 100 || c["acc#h"] != 0 {
		t.Fatalf("cursor = %s", cursor)
	}
}

func TestMailArchiveHolePageFails(t *testing.T) {
	m := &pagedMail{validity: 1, failOld: true}
	m.add(1, 220)
	uids, cursor, more := archiveMail(t, m, `{"acc":100,"acc#v":1}`, 1, true)
	if !slices.Equal(uids, uidRange(181, 220)) || !more {
		t.Fatalf("archived %v (more %v)", uids, more)
	}
	if c := cursorOf(t, cursor); c["acc"] != 220 || c["acc#f"] != 100 || c["acc#h"] != 181 {
		t.Fatalf("cursor = %s", cursor)
	}
	m.failOld = false
	rest, cursor, more := archiveMail(t, m, cursor, 3)
	if !slices.Equal(rest, uidRange(101, 180)) || more {
		t.Fatalf("then archived %v (more %v)", rest, more)
	}
	if c := cursorOf(t, cursor); c["acc"] != 220 || c["acc#h"] != 0 || c["acc#f"] != 0 {
		t.Fatalf("final cursor = %s", cursor)
	}
}

func TestMailArchiveUnreadableInbox(t *testing.T) {
	m := &pagedMail{validity: 1}
	m.add(1, 10)
	c := mailFixture{h: &Manager{mail: failingMail{m}}}
	batches, next, more, err := c.Changes(context.Background(), `{"acc":5,"acc#v":1}`, 20)
	var partial mailArchiveReadError
	if !errors.As(err, &partial) || len(batches) != 0 || more || next != `{"acc":5,"acc#v":1}` {
		t.Fatalf("batches %d, cursor %s, more %v, err %v", len(batches), next, more, err)
	}
}

type failingMail struct{ *pagedMail }

func (failingMail) ListMessages(context.Context, mailwire.ListOptions) (*mailwire.ListResult, error) {
	return nil, errors.New("login failed")
}

const (
	mailArchivePage  = mailtest.ArchivePageSize
	mailArchivePages = mailtest.ArchivePageLimit
)

func (c mailFixture) Changes(ctx context.Context, cursor string, _ int) ([]connector.ChatBatch, string, bool, error) {
	round := c.h.startMailSync(kbMailPoll)
	var (
		out sdk.Changes
		err error
	)
	if pf, ok := c.h.mail.(*programFixture); ok {
		out, err = pf.Changes(ctx, cursor)
	} else {
		out, err = mailtest.CollectMockArchive(ctx, c.h.mail, cursor)
	}
	if err != nil {
		return nil, cursor, false, err
	}
	data, err := json.Marshal(out.ConnectorChangesResult)
	if err != nil {
		return nil, cursor, false, err
	}
	var decoded serve.ChangesResult
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, cursor, false, err
	}
	err = c.h.recordArchive(ctx, round, out.Accounts, out.Notes, connectorwire.SyncReadCode(out.Failure))
	return decoded.Batches, out.Next, out.More, err
}
