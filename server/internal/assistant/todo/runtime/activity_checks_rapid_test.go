package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"pgregory.net/rapid"
)

// SettingsPrefix lets the ledger read what earlier versions left.
func (s *settingRows) SettingsPrefix(_ context.Context, prefix string) (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	for k, v := range s.rows {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}

// The checks of one commit fail, run again and pass in any order, several tasks look at them, and any step can fail and
// be done again later. Nothing is announced whose checks all were since the last pass, and once a task that can hear it
// looks undisturbed, everything that fails has been.
func TestRapidChecksAreAnnouncedOncePerPass(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx, start := t.Context(), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		store := &settingRows{rows: map[string]json.RawMessage{}}
		names := []string{"a", "b", "c"}
		checks := map[string]string{"a": "runs", "b": "runs", "c": "runs"}
		var passed time.Time
		filed, sent := map[string]time.Time{}, map[string]time.Time{} // check: its last item, its last message
		seen := map[string]bool{}                                     // messages, by task and notice
		busy := map[string]bool{}                                     // tasks with a message to finish: the others leave it alone for a while
		fresh := func(what string, last map[string]time.Time, n runtime.Notice) {
			var failing []string
			if err := json.Unmarshal(n.Detail(), &failing); err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(failing, func(c string) bool { return !last[c].After(passed) }) {
				t.Fatalf("%s for %v again, with no pass since", what, failing)
			}
			for _, c := range failing {
				last[c] = n.At()
			}
		}
		look := func(task string, able bool, at time.Time, failing []string, faults int) error {
			step := func() error {
				if faults--; faults == 0 {
					return errors.New("interrupted")
				}
				return nil
			}
			detail, _ := json.Marshal(failing)
			owner := ""
			if able {
				owner = task
			}
			return runtime.NewOutbox(store).RouteActivity(ctx, runtime.NewFailure("commit", at, failing).Row("", detail), owner, true, nil, nil,
				func(n runtime.Notice) (bool, error) {
					if err := step(); err != nil {
						return false, err
					}
					fresh("an item", filed, n)
					return false, nil
				},
				func(n runtime.Notice) error {
					if id := task + n.At().String(); !seen[id] { // the outbox drops a message it has
						fresh("a message", sent, n)
						seen[id] = true
					}
					return step() // it went out, and the answer was lost
				})
		}
		for i := range rapid.IntRange(1, 40).Draw(t, "moves") {
			at := start.Add(time.Duration(i+1) * time.Second)
			if rapid.Bool().Draw(t, "a check changes") {
				c := rapid.SampledFrom(names).Draw(t, "check")
				checks[c] = rapid.SampledFrom([]string{"runs", "fails", "passes"}).Draw(t, "to")
				continue
			}
			var failing []string
			runs := false
			for _, c := range names {
				if checks[c] == "fails" {
					failing = append(failing, c)
				}
				runs = runs || checks[c] == "runs"
			}
			switch {
			case failing != nil:
				task := rapid.SampledFrom([]string{"one", "two", "asks its owner"}).Draw(t, "task")
				able := task != "asks its owner"
				faults := rapid.IntRange(0, 2).Draw(t, "failed step")
				store.fail = rapid.Bool().Draw(t, "lost write")
				err := look(task, able, at, failing, faults)
				store.fail = false
				if err != nil && rapid.Bool().Draw(t, "left to the next look") {
					if able {
						busy[task] = true
					}
					continue
				}
				delete(busy, task)
				if err != nil && look(task, able, at, failing, 0) != nil {
					t.Fatal("the replay failed too")
				}
				if len(busy) == 0 && slices.ContainsFunc(failing, func(c string) bool { return !filed[c].After(passed) || able && !sent[c].After(passed) }) {
					t.Fatalf("%v fail: items %v, messages %v, last pass %v", failing, filed, sent, passed)
				}
			case !runs:
				if err := runtime.NewOutbox(store).PassActivity(ctx, "commit", at, true, false); err != nil {
					t.Fatal(err)
				}
				passed = at
			}
		}
	})
}

// What a version with one receipt per list of checks announced stays announced. What it only threw away does not.
func TestActivityTakesOverEarlierReceipts(t *testing.T) {
	const url, head = "https://github.com/example/app/pull/12", "one"
	at := time.Now().UTC()
	receipt := func(id string) string { return "old/" + id }
	for _, tc := range []struct {
		name          string
		sent          []string // identities with a message in the outbox
		receipts      map[string]string
		now           string
		items, handed int
	}{
		{"both were sent, one is left", []string{"checks:gate,unit"}, map[string]string{"checks:gate,unit": `"Filed":true,"HandedOff":true,"Owner":"a"`}, "checks:unit", 0, 0},
		{"sent before items were filed", []string{"checks:unit"}, nil, "checks:unit", 1, 0},
		{"thrown away and ticked off", nil, map[string]string{"checks:unit": `"Filed":true,"HandedOff":true,"Owner":"a"`}, "checks:unit", 0, 1},
		{"muted", nil, map[string]string{"checks:unit": `"Filed":true,"HandedOff":true,"Muted":true`}, "checks:unit", 0, 0},
		{"another check", []string{"checks:gate"}, map[string]string{"checks:gate": `"Filed":true,"HandedOff":true,"Owner":"a"`}, "checks:gate,unit", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &settingRows{rows: map[string]json.RawMessage{}}
			box, ctx := runtime.NewOutbox(store), t.Context()
			for _, id := range tc.sent {
				round, _ := json.Marshal([]string{"task", url, head, "ci_failure", id + "#" + at.Format(time.RFC3339Nano)})
				if _, _, err := box.Enqueue(ctx, runtime.NewKey("task", string(round), runtime.PREvent()), "{}"); err != nil {
					t.Fatal(err)
				}
			}
			for id, fields := range tc.receipts {
				store.rows[receipt(id)] = json.RawMessage(`{"First":"` + at.Format(time.RFC3339Nano) + `",` + fields + `}`)
			}
			items, handed := 0, 0
			for i := range 2 {
				f := runtime.NewFailure("commit", at.Add(time.Duration(i+1)*time.Second), runtime.ActivityChecks(tc.now))
				if err := box.RouteActivity(ctx, f, "a", true, nil,
					func() (runtime.Takeover, error) {
						return box.EarlierActivity(ctx, url, head, tc.now, receipt, func(key string, _ time.Time) string { return key })
					},
					func(runtime.Notice) (bool, error) { items++; return false, nil }, func(runtime.Notice) error { handed++; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			if items != tc.items || handed != tc.handed {
				t.Fatalf("%d items and %d messages, want %d and %d", items, handed, tc.items, tc.handed)
			}
		})
	}
}

// A task that began to hand a failure over and is gone does not keep it from the others.
func TestActivityPassesOnFromATaskThatIsGone(t *testing.T) {
	store := &settingRows{rows: map[string]json.RawMessage{}}
	at, heard := time.Now().UTC(), ""
	for _, look := range []struct {
		task  string
		after time.Duration
		want  string
	}{{"gone", 0, ""}, {"other", time.Minute, ""}, {"other", 20 * time.Minute, "other"}, {"other", 21 * time.Minute, "other"}} {
		err := runtime.NewOutbox(store).RouteActivity(t.Context(), runtime.NewFailure("commit", at.Add(look.after), []string{"unit"}), look.task, true, nil, nil,
			func(runtime.Notice) (bool, error) { return false, nil },
			func(runtime.Notice) error {
				if look.task == "gone" {
					return errors.New("interrupted")
				}
				heard += look.task
				return nil
			})
		if (err != nil) != (look.task == "gone") || heard != look.want {
			t.Fatalf("after %s: heard by %q, want %q: %v", look.after, heard, look.want, err)
		}
	}
}

// A message whose answer was lost is finished before anything else is said, by the task that sent it. "!" loses the
// answer, and a look of "asks" can hear nothing.
func TestActivityFinishesTheMessageItBegan(t *testing.T) {
	for _, tc := range []struct {
		name  string
		looks []string
		want  int
	}{
		{"the same failure", []string{"one:a!", "one:a"}, 1},
		{"another check, then both", []string{"one:a!", "one:b", "one:a,b"}, 2},
		{"another task looks in between", []string{"one:a!", "asks:b", "one:b", "one:a,b"}, 2},
		{"another task has more to say", []string{"one:a!", "two:a,b", "one:a", "two:a,b"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &settingRows{rows: map[string]json.RawMessage{}}
			at, sent := time.Now().UTC(), map[string]bool{}
			for i, look := range tc.looks {
				look, lost := strings.CutSuffix(look, "!")
				task, list, _ := strings.Cut(look, ":")
				owner := task
				if task == "asks" {
					owner = ""
				}
				err := runtime.NewOutbox(store).RouteActivity(t.Context(), runtime.NewFailure("commit", at.Add(time.Duration(i)*time.Second), strings.Split(list, ",")), owner, true, nil, nil,
					func(runtime.Notice) (bool, error) { return false, nil },
					func(n runtime.Notice) error {
						sent[task+n.At().String()] = true
						if lost {
							return errors.New("no answer")
						}
						return nil
					})
				if (err != nil) != lost {
					t.Fatalf("look %d: %v", i, err)
				}
			}
			if len(sent) != tc.want {
				t.Fatalf("%d messages, want %d", len(sent), tc.want)
			}
		})
	}
}

// The item is in the Inbox and only its record was lost: the next look files the same item, not another.
func TestActivityFilesTheSameItemAgain(t *testing.T) {
	store := &settingRows{rows: map[string]json.RawMessage{}}
	at, items := time.Now().UTC(), map[string]bool{}
	for i, lost := range []bool{true, false, false} {
		err := runtime.NewOutbox(store).RouteActivity(t.Context(), runtime.NewFailure("commit", at.Add(time.Duration(i)*time.Second), []string{"unit"}).Row(at.Add(time.Duration(i)).String(), nil), "one", true, nil, nil,
			func(n runtime.Notice) (bool, error) {
				items[n.Row()], store.fail = true, lost
				return false, nil
			},
			func(runtime.Notice) error { return nil })
		if (err != nil) != lost {
			t.Fatalf("look %d: %v", i, err)
		}
	}
	if len(items) != 1 {
		t.Fatalf("%d items, want one", len(items))
	}
}
