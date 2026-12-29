package mail

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

func TestAttachmentRequiresRequestedAccount(t *testing.T) {
	// This host deliberately returns the same authorized login for any key.
	// Reject the mismatch before dialing or creating a temporary file.
	h := newReaderHost(t, &MailAccount{ID: "owner"})
	s := NewIMAP(h, IMAPLimits{})
	_, data, err := s.FetchAttachment(t.Context(), "other", 1, "", "1-"+strings.Repeat("0", 64), 10)
	if !errors.Is(err, errAttachmentNotFound) || data != nil {
		t.Fatal("wrong account snapshot accepted")
	}
}

func TestRawBodyAndPhysicalAttachmentOrder(t *testing.T) {
	for charset, encoded := range map[string]string{
		"UTF-16LE": "UABsAGEAbgAgAD3Yztw=",
		"UTF-16BE": "AFAAbABhAG4AINg93M4=",
		"UTF-16":   "//5QAGwAYQBuACAAPdjO3A==",
	} {
		raw := "References: <root> <parent>\r\nContent-Type: multipart/mixed; boundary=p\r\n\r\n" +
			"--p\r\nContent-Type: text/plain; charset=" + charset + "\r\nContent-Transfer-Encoding: base64\r\n\r\n" + encoded + "\r\n" +
			"--p\r\nContent-Type: image/png\r\nContent-Disposition: inline; filename=image.png\r\n\r\nimage\r\n" +
			"--p\r\nContent-Type: application/pdf\r\nContent-Transfer-Encoding: base64\r\n\r\n!!!!\r\n" +
			"--p\r\nContent-Type: application/pdf\r\nContent-Disposition: inline; filename*=utf-8''Q1%20report.pdf\r\n\r\nabc\r\n" +
			"--p\r\nContent-Type: text/plain\r\n\r\nend\r\n--p--\r\n"
		var msg MailMessage
		ParseMessage([]byte(raw), &msg)
		if msg.Text != "Plan 📎\nend" || TextFromRaw([]byte(raw)) != "Plan 📎" || strings.Join(msg.References, ",") != "root,parent" {
			t.Errorf("%s body %q, headers %q", charset, msg.Text, msg.References)
		}
		if len(msg.Attachments) != 1 || msg.Attachments[0].Filename != "Q1 report.pdf" || !strings.HasPrefix(msg.Attachments[0].ID.String(), "2-") {
			t.Fatalf("unexpected parts: %+v", msg.Attachments)
		}
		var out strings.Builder
		got, err := spoolPart(strings.NewReader(raw), 2, &out)
		if err != nil || got != msg.Attachments[0] || out.String() != "abc" {
			t.Fatalf("part 2 differs from listing: %+v, %v", got, err)
		}
	}
}

// Lose authorization or cancel after FETCH has started. Neither path may
// release decoded bytes or leave the temporary file behind.
func TestAttachmentInterruptedFetch(t *testing.T) {
	for _, retire := range []bool{false, true} {
		name, want := "cancel", context.Canceled
		if retire {
			name, want = "retire", ErrRetired
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("TMPDIR", dir)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			h := newReaderHost(t, &MailAccount{ID: "a"})
			client, peer := net.Pipe()
			defer client.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer peer.Close()
				fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
				sc := bufio.NewScanner(peer)
				for sc.Scan() {
					tag, cmd, _ := strings.Cut(sc.Text(), " ")
					switch {
					case strings.HasPrefix(cmd, "EXAMINE "):
						fmt.Fprint(peer, "* 1 EXISTS\r\n")
					case strings.HasPrefix(cmd, "UID FETCH 1 ") && strings.Contains(cmd, "BODY.PEEK"):
						const raw = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=test.pdf\r\n\r\nabc"
						fmt.Fprintf(peer, "* 1 FETCH (UID 1 BODY[] {%d}\r\n%s", len(raw), raw)
						if !retire {
							cancel()
							io.Copy(io.Discard, peer)
							return
						}
						h.grant.Retire()
						fmt.Fprint(peer, ")\r\n")
					default:
						t.Errorf("unexpected command %s", cmd)
						return
					}
					fmt.Fprintf(peer, "%s OK done\r\n", tag)
				}
			}()
			h.dial = func(context.Context, *MailAccount) (*imapclient.Client, error) {
				c := imapclient.New(client, nil)
				return c, c.WaitGreeting()
			}
			s := NewIMAP(h, IMAPLimits{})
			const id = "1-3bd1aca0ade7ef3d43d756d7297b1c7e47490af7a19959ac72b4cd74b4689d4d"
			_, data, err := s.FetchAttachment(ctx, "a", 1, "", id, 3)
			if !errors.Is(err, want) || data != nil {
				t.Fatalf("read %d bytes, error %v", len(data), err)
			}
			<-done
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatal("spool was not removed")
			}
		})
	}
}

func TestAttachmentFetchPartUnsolicitedResponses(t *testing.T) {
	const (
		targetRaw = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=test.pdf\r\n\r\nabc"
		targetID  = "1-3bd1aca0ade7ef3d43d756d7297b1c7e47490af7a19959ac72b4cd74b4689d4d"
		otherRaw  = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=other.pdf\r\n\r\nZZZZZZ"
		plainRaw  = "From: other@example.com\r\nSubject: Plain\r\n\r\nno attachment here"
	)

	tests := []struct {
		name      string
		responses func(w io.Writer)
		wantErr   error
		wantData  string
	}{
		{
			name: "unsolicited flags and body around target",
			responses: func(w io.Writer) {
				fmt.Fprint(w, "* 5 FETCH (FLAGS (\\Seen))\r\n")
				fmt.Fprint(w, "* 6 FETCH (UID 6 FLAGS (\\Flagged))\r\n")
				fmt.Fprintf(w, "* 1 FETCH (UID 1 BODY[] {%d}\r\n%s)\r\n", len(targetRaw), targetRaw)
				fmt.Fprint(w, "* 7 FETCH (FLAGS (\\Seen \\Flagged))\r\n")
				fmt.Fprintf(w, "* 8 FETCH (UID 8 BODY[] {%d}\r\n%s)\r\n", len(otherRaw), otherRaw)
			},
			wantData: "abc",
		},
		{
			name: "non-target body before uid resets spool and budget",
			responses: func(w io.Writer) {
				// Non-target response delivers BODY[] before UID and exceeds limit=3,
				// exhausting cappedSpool unless reset restores both file and byte budget.
				fmt.Fprintf(w, "* 2 FETCH (BODY[] {%d}\r\n%s UID 2)\r\n", len(otherRaw), otherRaw)
				// Non-target plain message has no attachment; its missing part must not fail the target fetch.
				fmt.Fprintf(w, "* 3 FETCH (BODY[] {%d}\r\n%s UID 3)\r\n", len(plainRaw), plainRaw)
				// Target attachment response.
				fmt.Fprintf(w, "* 1 FETCH (UID 1 BODY[] {%d}\r\n%s)\r\n", len(targetRaw), targetRaw)
			},
			wantData: "abc",
		},
		{
			name: "only unsolicited responses returns not found",
			responses: func(w io.Writer) {
				fmt.Fprint(w, "* 5 FETCH (FLAGS (\\Seen))\r\n")
				fmt.Fprintf(w, "* 2 FETCH (BODY[] {%d}\r\n%s UID 2)\r\n", len(otherRaw), otherRaw)
			},
			wantErr: errAttachmentNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			h := newReaderHost(t, &MailAccount{ID: "a"})
			client, peer := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer peer.Close()
				fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
				sc := bufio.NewScanner(peer)
				for sc.Scan() {
					tag, cmd, _ := strings.Cut(sc.Text(), " ")
					switch {
					case strings.HasPrefix(cmd, "EXAMINE "):
						fmt.Fprint(peer, "* 8 EXISTS\r\n")
					case strings.HasPrefix(cmd, "UID FETCH 1 ") && strings.Contains(cmd, "BODY.PEEK"):
						tc.responses(peer)
					default:
						t.Errorf("unexpected command %s", cmd)
						return
					}
					fmt.Fprintf(peer, "%s OK done\r\n", tag)
				}
			}()
			h.dial = func(context.Context, *MailAccount) (*imapclient.Client, error) {
				c := imapclient.New(client, nil)
				return c, c.WaitGreeting()
			}
			s := NewIMAP(h, IMAPLimits{})
			got, data, err := s.FetchAttachment(ctx, "a", 1, "", targetID, 3)
			client.Close()
			<-done

			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || data != nil {
					t.Fatalf("FetchAttachment() = (%+v, %q, %v), want error %v", got, data, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("FetchAttachment() unexpected error: %v", err)
			}
			if got.ID.String() != targetID || got.Size != int64(len(tc.wantData)) || string(data) != tc.wantData {
				t.Fatalf("FetchAttachment() = (%+v, %q), want ID=%s Size=%d Data=%q", got, data, targetID, len(tc.wantData), tc.wantData)
			}
		})
	}
}

type fakeFetchStream struct {
	messages []*fakeFetchMessage
	idx      int
	closed   bool
}

func (s *fakeFetchStream) nextMessage() fetchPartMessage {
	if s.idx >= len(s.messages) {
		return nil
	}
	msg := s.messages[s.idx]
	s.idx++
	return msg
}

func (s *fakeFetchStream) Close() error {
	s.closed = true
	return nil
}

type fakeFetchMessage struct {
	items []imapclient.FetchItemData
	idx   int
}

func (m *fakeFetchMessage) Next() imapclient.FetchItemData {
	if m.idx >= len(m.items) {
		return nil
	}
	item := m.items[m.idx]
	m.idx++
	return item
}

type stringLiteralReader struct {
	*strings.Reader
	size int64
}

func newStringLiteral(s string) imap.LiteralReader {
	return &stringLiteralReader{Reader: strings.NewReader(s), size: int64(len(s))}
}

func (r *stringLiteralReader) Size() int64 { return r.size }

// TestAttachmentReadFetchPartUnsolicitedAndReset exercises readFetchPart directly so
// unsolicited messages and BODY[]-before-UID spool resets are verified regardless of
// upstream go-imap client-side FETCH routing.
func TestAttachmentReadFetchPartUnsolicitedAndReset(t *testing.T) {
	const (
		targetRaw = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=test.pdf\r\n\r\nabc"
		targetID  = "1-3bd1aca0ade7ef3d43d756d7297b1c7e47490af7a19959ac72b4cd74b4689d4d"
		otherRaw  = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=other.pdf\r\n\r\nZZZZZZ"
		plainRaw  = "From: other@example.com\r\nSubject: Plain\r\n\r\nno attachment here"
	)

	t.Run("unsolicited flags and body around target", func(t *testing.T) {
		file, err := os.CreateTemp(t.TempDir(), "spool-*")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		const limit = int64(3)
		dst := &cappedSpool{file: file, left: limit}
		resets := 0
		reset := func() error {
			resets++
			if err := file.Truncate(0); err != nil {
				return err
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			dst.left = limit
			return nil
		}
		stream := &fakeFetchStream{
			messages: []*fakeFetchMessage{
				{items: []imapclient.FetchItemData{imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagSeen}}}},
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataUID{UID: 1},
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(targetRaw)},
				}},
				{items: []imapclient.FetchItemData{imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagFlagged}}}},
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataUID{UID: 9},
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(otherRaw)},
				}},
			},
		}

		got, err := readFetchPart(stream, 1, 1, dst, reset)
		if err != nil {
			t.Fatalf("readFetchPart() error = %v", err)
		}
		if !stream.closed {
			t.Fatal("fetch stream was not closed")
		}
		if resets != 0 {
			t.Fatalf("reset called %d times, want 0", resets)
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID.String() != targetID || got.Size != 3 || string(data) != "abc" || dst.left != 0 {
			t.Fatalf("got (%+v, %q, left=%d), want ID=%s Size=3 Data=\"abc\" left=0", got, data, dst.left, targetID)
		}
	})

	t.Run("non-target body before uid resets file and cappedSpool budget", func(t *testing.T) {
		file, err := os.CreateTemp(t.TempDir(), "spool-*")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		const limit = int64(3)
		dst := &cappedSpool{file: file, left: limit}
		resets := 0
		reset := func() error {
			resets++
			if err := file.Truncate(0); err != nil {
				return err
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			dst.left = limit
			return nil
		}
		stream := &fakeFetchStream{
			messages: []*fakeFetchMessage{
				// BODY[] arrives before non-target UID 2 and exhausts cappedSpool.left (6 > 3).
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(otherRaw)},
					imapclient.FetchItemDataUID{UID: 2},
				}},
				// BODY[] arrives before non-target UID 3 with no attachment part.
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(plainRaw)},
					imapclient.FetchItemDataUID{UID: 3},
				}},
				// Real target arrives with BODY[] before matching UID 1.
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(targetRaw)},
					imapclient.FetchItemDataUID{UID: 1},
				}},
			},
		}

		got, err := readFetchPart(stream, 1, 1, dst, reset)
		if err != nil {
			t.Fatalf("readFetchPart() error = %v", err)
		}
		if resets != 2 {
			t.Fatalf("reset called %d times, want 2", resets)
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID.String() != targetID || got.Size != 3 || string(data) != "abc" || dst.left != 0 {
			t.Fatalf("got (%+v, %q, left=%d), want ID=%s Size=3 Data=\"abc\" left=0", got, data, dst.left, targetID)
		}
	})

	t.Run("missing target uid still returns errAttachmentNotFound", func(t *testing.T) {
		file, err := os.CreateTemp(t.TempDir(), "spool-*")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		dst := &cappedSpool{file: file, left: 3}
		resets := 0
		reset := func() error {
			resets++
			if err := file.Truncate(0); err != nil {
				return err
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			dst.left = 3
			return nil
		}
		stream := &fakeFetchStream{
			messages: []*fakeFetchMessage{
				{items: []imapclient.FetchItemData{imapclient.FetchItemDataFlags{Flags: []imap.Flag{imap.FlagSeen}}}},
				{items: []imapclient.FetchItemData{
					imapclient.FetchItemDataBodySection{Literal: newStringLiteral(otherRaw)},
					imapclient.FetchItemDataUID{UID: 2},
				}},
			},
		}

		if _, err := readFetchPart(stream, 1, 1, dst, reset); !errors.Is(err, errAttachmentNotFound) {
			t.Fatalf("readFetchPart() error = %v, want %v", err, errAttachmentNotFound)
		}
		if resets != 1 || dst.left != 3 {
			t.Fatalf("resets=%d left=%d, want resets=1 left=3", resets, dst.left)
		}
	})
}
