//go:build unix

package tuisubmit

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestQueueNoticeReportScanAfterRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "conversation.json")
	line := json.RawMessage(`{"client_msg_id":"original","uuid":"runtime","sent_at":"2020-01-01T00:00:00Z","text":"ordinary"}`)
	finish, err := StageQueueChange(t.Context(), QueuePath(path), []json.RawMessage{line})
	if err != nil {
		t.Fatal(err)
	}
	row := proto.Session{Status: proto.StatusWorking}
	DecorateQueueNotice(path, &row)
	if row.TurnError != "" {
		t.Fatal("published a tentative queue change")
	}
	if err := finish([]string{"original"}, true); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	sent := 0
	RunInputReports(ctx, dir, func(_ context.Context, r devicewire.ModelInputReport) error {
		if r.ClientMsgID != "original" || r.State != devicewire.ModelInputUnconfirmed {
			t.Fatalf("report %+v", r)
		}
		sent++
		cancel()
		return nil
	}, func(id string, notice bool, err error) {
		t.Fatalf("unexpected generic exit notice %q %v %v", id, notice, err)
	})
	if sent != 1 {
		t.Fatalf("scan sent %d reports", sent)
	}
	// A subsequent successful change must not prune an acknowledged but
	// unhandled notice even when the late transcript window has elapsed.
	finish, err = StageQueueChange(t.Context(), QueuePath(path), []json.RawMessage{line})
	if err != nil {
		t.Fatal(err)
	}
	if err := finish(nil, false); err != nil {
		t.Fatal(err)
	}
	inputs, err := readTUIInputs(QueuePath(path))
	if err != nil || len(inputs) != 1 {
		t.Fatalf("unresolved count %d: %v", len(inputs), err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		msg := queueNotice(inputs, lang)
		if !strings.Contains(msg, "Claude") || !strings.Contains(msg, "1. ordinary") || strings.Contains(msg, "{items}") {
			t.Fatalf("%s: %q", lang, msg)
		}
	}
	if msg := queueNotice(inputs, i18n.En); !strings.Contains(msg, "urgent message reached Claude") || !strings.Contains(msg, "Do not resend") {
		t.Fatal(msg)
	}
	if _, err := FlushInputReports(t.Context(), path, func(context.Context, devicewire.ModelInputReport) error {
		t.Fatal("duplicate after restart")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ResolveQueueNotice(path, "original", "edited", nil)
	DecorateQueueNotice(path, &row)
	if row.TurnError != "" {
		t.Fatalf("resolved input still shown: %q", row.TurnError)
	}
}
