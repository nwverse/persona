package travel

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPreviewMoveAndReverseKeepLocalDays(t *testing.T) {
	f := makeTrip(t, "America/New_York")
	f.add(t, "plan", "Overnight", map[string]any{"date": "2026-03-07", "start_time": "23:00", "end_time": "04:00", "end_date": "2026-03-08"})
	f.add(t, "plan", "Undated", map[string]any{"cost": 12})
	other := f.add(t, "trip", "Other", map[string]any{"start": "2026-03-07"})
	separate := f.add(t, "plan", "Separate", map[string]any{"date": "2026-03-07", "trip": other})
	before := snapshot(t, f)
	trip := f.open(t)
	if trip.Report().Plans[0].Duration != 240 {
		t.Fatal("expected spring DST night of four hours")
	}
	preview, err := trip.Preview("2026-03-14")
	if err != nil || !preview.CanApply || preview.Days != 7 || preview.NewEnd != "2026-03-17" || preview.Moved != 1 || preview.Unchanged != 1 {
		t.Fatalf("preview %+v / %v", preview, err)
	}
	if p := preview.Plans[0]; p.Date != "2026-03-14" || p.EndDate != "2026-03-15" || p.Duration != 300 || p.StartClock != "23:00" || p.EndClock != "04:00" {
		t.Fatal(p)
	}
	if snapshot(t, f) != before {
		t.Fatal("preview changed stored records")
	}
	if _, err := trip.Apply(fixed, "2026-03-16", preview.Token); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if snapshot(t, f) != before {
		t.Fatal("mismatched date changed a record")
	}
	f.edit(t, separate, map[string]any{"date": "2026-03-09"})
	receipt, err := f.open(t).Apply(fixed.Add(time.Hour), preview.To, preview.Token)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Start != preview.To || receipt.UndoStart != preview.From || receipt.UndoToken == "" {
		t.Fatal(receipt)
	}
	moved := snapshot(t, f)
	if _, err := f.open(t).Apply(fixed, preview.To, preview.Token); !errors.Is(err, ErrStale) || snapshot(t, f) != moved {
		t.Fatal("double applied")
	}
	if _, err := f.open(t).Apply(fixed.Add(2*time.Hour), receipt.UndoStart, receipt.UndoToken); err != nil {
		t.Fatal(err)
	}
	restored := f.open(t).Report()
	if restored.Start != "2026-03-07" || restored.End != "2026-03-10" || restored.Plans[0].Duration != 240 || restored.Plans[1].Date != "" {
		t.Fatalf("undo %+v", restored)
	}
	if _, e, err := f.b.Find(separate); err != nil || e.Values["date"] != "2026-03-09" {
		t.Fatal("unrelated plan changed")
	}
}

func TestMoveCannotLoseNewRecordsOrOverwriteEdits(t *testing.T) {
	for _, operation := range []string{"date", "membership", "title", "new stop", "remove stop", "definition", "undo"} {
		t.Run(operation, func(t *testing.T) {
			f := makeTrip(t, "UTC")
			id := f.add(t, "plan", "Ticket", map[string]any{"date": "2026-03-07"})
			preview, err := f.open(t).Preview("2026-04-01")
			if err != nil {
				t.Fatal(err)
			}
			to, token := preview.To, preview.Token
			switch operation {
			case "date":
				f.edit(t, id, map[string]any{"date": "2026-03-09"})
			case "membership":
				f.edit(t, id, map[string]any{"trip": nil})
			case "title":
				f.open(t).record.Title = "Revised trip"
			case "new stop":
				f.add(t, "plan", "New", map[string]any{"date": "2026-03-09"})
			case "remove stop":
				f.sp.Entities = f.sp.Entities[:len(f.sp.Entities)-1]
			case "definition":
				f.open(t).types["trip"].Name = "Travel"
			case "undo":
				receipt, err := f.open(t).Apply(fixed, to, token)
				if err != nil {
					t.Fatal(err)
				}
				to, token = receipt.UndoStart, receipt.UndoToken
				f.edit(t, id, map[string]any{"note": "An edit made after saving"})
			}
			state := snapshot(t, f)
			if _, err := f.open(t).Apply(fixed, to, token); !errors.Is(err, ErrStale) || snapshot(t, f) != state {
				t.Fatalf("stale operation accepted: %v", err)
			}
		})
	}
}

func TestMoveIsBlockedAcrossAClockGapOrOutOfRange(t *testing.T) {
	f := makeTrip(t, "America/New_York")
	id := f.add(t, "plan", "Depart", map[string]any{"date": "2026-03-07", "start_time": "02:30", "end_time": "03:45"})
	trip := f.open(t)
	before := snapshot(t, f)
	preview, err := trip.Preview("2026-03-08")
	if err != nil || preview.CanApply || preview.Token != "" || preview.After.InvalidTimes != 1 || preview.Plans[0].TimeProblem != MissingClock {
		t.Fatalf("preview %+v: %v", preview, err)
	}
	if _, err := trip.Apply(fixed, preview.To, trip.token(preview.To)); !errors.Is(err, ErrUnsafe) {
		t.Fatal(err)
	}
	for _, day := range []string{"", "2026-02-29", "2026-03-07", "0000-01-01", "9999-12-31"} {
		if _, err := trip.Preview(day); !errors.Is(err, ErrDates) {
			t.Errorf("date %q: %v", day, err)
		}
	}
	if before != snapshot(t, f) {
		t.Fatal("invalid dates changed a record")
	}
	f.edit(t, id, map[string]any{"date": "0001-01-01", "start_time": nil, "end_time": nil})
	if _, err := f.open(t).Preview("2026-03-06"); !errors.Is(err, ErrDates) {
		t.Fatal("underflow", err)
	}
}

func TestPackingRejectsForeignAndReplayedActions(t *testing.T) {
	f := makeTrip(t, "UTC")
	id := f.add(t, "pack", "Wallet", map[string]any{})
	item := f.open(t).Report().Bags[0]
	if err := f.open(t).SetPacked(fixed, id, item.Revision, true); err != nil {
		t.Fatal(err)
	}
	if err := f.open(t).SetPacked(fixed, id, item.Revision, false); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	updated := f.open(t).Report().Bags[0]
	if !updated.Packed {
		t.Fatal(updated)
	}
	other := f.add(t, "trip", "Another", map[string]any{})
	f.edit(t, id, map[string]any{"trip": other})
	if err := f.open(t).SetPacked(fixed, id, updated.Revision, false); !errors.Is(err, ErrItem) {
		t.Fatal(err)
	}
	if !strings.Contains(snapshot(t, f), `"packed":true`) {
		t.Fatal("reassigned bag changed")
	}
}
