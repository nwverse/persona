package program

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

// QQ-style IMAP4rev1 accepts plain LIST. The nested and non-ASCII names returned here must work verbatim in SELECT.
func TestIntakeMailboxes(t *testing.T) {
	srv := newTestIMAPCaps(t, imap.CapSet{imap.CapIMAP4rev1: {}})
	srv.ignoreListReturn(t)
	for _, name := range []string{"GitHub", "GitHub/通知", "Important", "草稿箱", " INBOX "} {
		if err := srv.user.Create(name, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, box := range []string{"GitHub/通知", " INBOX "} {
		srv.appendMessage(t, box, rawMessage("CI failed", "ci@example.test", "build result"))
	}
	s := newServiceWithAccount(t, srv)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	boxes, err := s.IntakeMailboxes(ctx, "acc_test")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"INBOX", " INBOX ", "Archive", "GitHub", "GitHub/通知", "Important"}; !slices.Equal(boxes, want) {
		t.Fatalf("folders = %q, want %q", boxes, want)
	}
	for _, box := range []string{"GitHub/通知", " INBOX "} {
		page, err := s.ListMessages(ctx, ListOptions{AccountID: "acc_test", Mailbox: box})
		if err != nil || len(page.Messages) != 1 || page.Messages[0].Mailbox != box || page.Messages[0].Seen {
			t.Fatalf("rule-delivered message in %q = %+v, %v", box, page, err)
		}
	}
}

func TestIntakeCacheInvalidation(t *testing.T) {
	srv := newTestIMAP(t)
	s := newServiceWithAccount(t, srv)
	read := func() []string {
		t.Helper()
		boxes, err := s.IntakeMailboxes(t.Context(), "acc_test")
		if err != nil {
			t.Fatal(err)
		}
		return boxes
	}
	read()[0] = "Changed"
	add := func(name string) {
		t.Helper()
		if err := srv.user.Create(name, nil); err != nil {
			t.Fatal(err)
		}
	}
	add("Projects")
	if boxes := read(); boxes[0] != "INBOX" || slices.Contains(boxes, "Projects") {
		t.Fatalf("cache miss or shared slice: %v", boxes)
	}
	s.mu.Lock()
	s.intake["acc_test"].expires = time.Time{}
	s.mu.Unlock()
	if !slices.Contains(read(), "Projects") {
		t.Fatal("expired list reused")
	}
	add("Notes")
	if _, err := s.Mailboxes(t.Context(), "acc_test"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(read(), "Notes") {
		t.Fatal("manual refresh ignored")
	}
	add("Receipts")
	a, err := s.account("acc_test")
	if err != nil {
		t.Fatal(err)
	}
	a.Name = "Updated"
	if _, err := s.upsertAccount(a); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(read(), "Receipts") {
		t.Fatal("account update ignored")
	}
	if err := s.DeleteAccount("acc_test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IntakeMailboxes(t.Context(), "acc_test"); err == nil {
		t.Fatal("deleted account retained cached folders")
	}
}
