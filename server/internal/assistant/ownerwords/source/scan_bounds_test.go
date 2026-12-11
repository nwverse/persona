package source

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOwnerEveryPageIsReadWithReturnedPermits(t *testing.T) {
	from, until := ownerT0, ownerT0.Add(24*time.Hour)
	pages := &ownerPages{items: map[string][]proto.Item{}}
	var targets []ownerTarget
	const messages = 20
	for _, m := range []string{"one", "two"} {
		var items []proto.Item
		for i := 1; i <= messages; i++ {
			items = append(items, ownerText(i, from.Add(time.Duration(i)*time.Minute),
				fmt.Sprintf("Owner message %02d %s", i, strings.Repeat("about the release plan ", 20))))
		}
		pages.items[m+"/a"] = items
		targets = append(targets, ownerTarget{machine: m, machineName: m, session: "a", title: "A"})
	}
	probe := ownerPage{Items: pages.items["one/a"][:2], HasMore: true}
	inFlight := ownerSize(probe, ownerReadPageBytes)

	sc := ownerScanBounded(context.Background(), targets, from, until, pages.read, nil, 100, 2, inFlight, ownerReadMaxItemBytes)
	if sc.limited || len(sc.lines) != 2*messages {
		t.Fatalf("lines=%d want %d; limited=%v gaps=%v/%v", len(sc.lines), 2*messages, sc.limited, sc.unread, sc.incomplete)
	}
	if len(sc.unread)+len(sc.incomplete) != 0 {
		t.Fatalf("complete reads marked partial: %v / %v", sc.unread, sc.incomplete)
	}
	if sc.readPeak <= 0 || sc.readPeak > inFlight {
		t.Fatalf("in-flight peak %d over the %d share", sc.readPeak, inFlight)
	}
}

func TestOwnerOversizedItemIsSkippedOnlyForItsSession(t *testing.T) {
	from, until := ownerT0, ownerT0.Add(24*time.Hour)
	pages := &ownerPages{items: map[string][]proto.Item{
		"big/a": {
			ownerText(1, from.Add(time.Minute), "First ordinary message in the big session."),
			ownerText(2, from.Add(2*time.Minute), strings.Repeat("x", 16<<10)),
			ownerText(3, from.Add(3*time.Minute), "Third ordinary message after the oversized one."),
		},
		"quiet/b": {ownerText(1, from.Add(time.Minute), "Quiet computer still read completely.")},
	}}
	targets := []ownerTarget{
		{machine: "big", machineName: "Big", session: "a", title: "A"},
		{machine: "quiet", machineName: "Quiet", session: "b", title: "B"},
	}
	sc := ownerScanBounded(context.Background(), targets, from, until, pages.read, nil, 100, 1,
		ownerReadInFlightBytes, 4096)
	var big, quiet int
	for _, l := range sc.lines {
		if l.line.machine == "big" {
			big++
		} else {
			quiet++
		}
	}
	if big != 2 || quiet != 1 {
		t.Fatalf("big lines=%d quiet lines=%d; the skip stopped other reads", big, quiet)
	}
	var reported, quietGap bool
	for _, g := range sc.incomplete {
		if g.machine == "big" && strings.Contains(g.text, "1 item(s) larger than the read limit were skipped") {
			reported = true
		}
		if g.machine == "quiet" {
			quietGap = true
		}
	}
	if !reported || quietGap || len(sc.unread) != 0 {
		t.Fatalf("gaps do not isolate the skipped item: unread=%v incomplete=%v", sc.unread, sc.incomplete)
	}
}

func TestOwnerOversizedPageStopsOnlyItsSession(t *testing.T) {
	from, until := ownerT0, ownerT0.Add(time.Hour)
	targets := []ownerTarget{
		{machine: "big", machineName: "Big", session: "a", title: "A"},
		{machine: "quiet", machineName: "Quiet", session: "b", title: "B"},
	}
	read := func(_ context.Context, machine, _ string, _ int) (ownerPage, error) {
		if machine == "big" {
			return ownerPage{}, errOwnerPageBytes
		}
		return ownerPage{Items: []proto.Item{ownerText(1, from.Add(time.Minute), "Quiet line.")}}, nil
	}
	sc := ownerScanBounded(context.Background(), targets, from, until, read, nil, 20, 1,
		ownerReadInFlightBytes, ownerReadMaxItemBytes)
	if len(sc.lines) != 1 || sc.lines[0].line.machine != "quiet" {
		t.Fatalf("other computer did not finish: %+v", sc.lines)
	}
	if len(sc.unread) != 1 || !strings.Contains(sc.unread[0].text, "page larger than the read limit") {
		t.Fatalf("oversized page gap: %v", sc.unread)
	}
}

func TestOwnerParallelScanMatchesSerial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		from, until := ownerT0, ownerT0.Add(time.Hour)
		words := "Please check the exact message that this other session has sent."
		at := from.Add(5 * time.Minute)
		targets := []ownerTarget{
			{machine: "receiver", machineName: "Receiver", session: "r"},
			{machine: "first", machineName: "First", session: "a"},
			{machine: "last", machineName: "Last", session: "b"},
		}
		pages := map[string]ownerPage{
			"receiver": {Items: []proto.Item{ownerText(1, at, words), ownerText(2, at.Add(time.Second), "A second distinct message for the next cursor."), ownerText(3, at.Add(2*time.Second), "A third distinct message for the last page.")}},
			"first":    {Items: []proto.Item{ownerToolUse(1, at.Add(-time.Minute), "send", map[string]any{"text": words})}},
			"last":     {Items: []proto.Item{ownerToolUse(1, at.Add(-time.Minute), "send", map[string]any{"text": words})}},
		}
		read := func(_ context.Context, m, _ string, _ int) (ownerPage, error) {
			if m == "first" {
				time.Sleep(3 * time.Millisecond) // sleep-ok: advances only the synctest clock, never wall time
			}
			return pages[m], nil
		}
		for _, inFlight := range []int{ownerReadInFlightBytes, ownerSize(pages["receiver"], ownerReadPageBytes)} {
			serial := ownerScanBounded(context.Background(), targets, from, until, read, nil, 10, 1, inFlight, ownerReadMaxItemBytes)
			parallel := ownerScanBounded(context.Background(), targets, from, until, read, nil, 10, ownerReaders, inFlight, ownerReadMaxItemBytes)
			if !reflect.DeepEqual(serial, parallel) {
				t.Fatalf("parallel scan differs from serial: %+v / %+v", serial, parallel)
			}
			a, b := ownerRowsOf(serial, nil, nil, time.UTC), ownerRowsOf(parallel, nil, nil, time.UTC)
			aj, _ := json.Marshal(a)
			bj, _ := json.Marshal(b)
			if string(aj) != string(bj) {
				t.Fatalf("row JSON differs: %s / %s", aj, bj)
			}
			_, ac := ownerPageOf(a, 0, 1, ownerPageBytes)
			_, bc := ownerPageOf(b, 0, 1, ownerPageBytes)
			if ac != bc {
				t.Fatalf("cursors differ: %q / %q", ac, bc)
			}
		}
	})
}

func TestOwnerScanCompactsRowsAndProofs(t *testing.T) {
	from, until := ownerT0, ownerT0.Add(time.Hour)
	words := "These are enough words to establish a sender from another computer."
	at := from.Add(5 * time.Minute)
	line := ownerText(1, at, words)
	line.ToolInput = json.RawMessage(`{"unused":"payload"}`)
	line.ToolName = "not used by a user row"
	pages := map[string]ownerPage{
		"receiver": {Items: []proto.Item{line, ownerText(2, at, "/skip-command"), {ID: "image", Seq: 3, TS: at, Role: "user", Kind: proto.KindImage}}},
		"sender": {Items: []proto.Item{
			ownerToolUse(1, at.Add(-2*time.Minute), "old", map[string]any{"text": words}),
			ownerToolUse(2, at.Add(-time.Minute), "latest", map[string]any{"text": words}),
			ownerToolUse(3, at.Add(-time.Minute), "unrelated", map[string]any{"text": "not evidence for any line"}),
		}},
	}
	read := func(_ context.Context, m, _ string, _ int) (ownerPage, error) { return pages[m], nil }
	sc := ownerScanTargets(context.Background(), []ownerTarget{{machine: "receiver", session: "r"}, {machine: "sender", session: "s"}}, from, until, read, nil, 10)
	if len(sc.lines) != 1 || len(sc.evidence.calls) != 0 || len(sc.evidence.proofs) != 1 {
		t.Fatalf("not compact: %+v", sc)
	}
	if len(sc.lines[0].line.item.ToolInput) != 0 || sc.lines[0].line.item.ToolName != "" {
		t.Fatal("retained unused item fields")
	}
	for _, c := range sc.evidence.proofs {
		if c.name != "latest" || c.words != "" {
			t.Fatalf("wrong proof: %+v", c)
		}
	}
	rows := ownerRowsOf(sc, nil, nil, time.UTC)
	if len(rows) != 1 || rows[0].Source != ownerSourceAgent || !strings.Contains(rows[0].Why, "latest") {
		t.Fatalf("source changed: %+v", rows)
	}
}

func TestOwnerByteAccountingIncludesOmittedFields(t *testing.T) {
	it := ownerText(1, ownerT0, "small")
	small := ownerSize(it, ownerReadPageBytes)
	it.RawTextSHA256 = strings.Repeat("x", 4096)
	if got := ownerSize(it, ownerReadPageBytes); got < small+4096 {
		t.Fatalf("JSON-omitted storage escaped accounting: %d", got)
	}
}

func TestOwnerPageRejectsOversizedResponseBeforeDecoding(t *testing.T) {
	var page ownerPage
	err := json.Unmarshal([]byte(`{"items":[],"ignored":"`+strings.Repeat("x", ownerReadPageBytes)+`"}`), &page)
	if err != errOwnerPageBytes || page.Items != nil {
		t.Fatalf("oversized response decoded: %v", err)
	}
}
