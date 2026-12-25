//go:build unix

package tuisubmit_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit/tuisubmittest"
)

const firstTextRow = `{"type":"assistant","message":{"content":[{"type":"text","text":"A"}]}}`

func outputSubmitter(j *tuisubmit.InputJournal, tr *tuisubmit.Translator, typeText func(context.Context, string) error) *tuisubmit.Submitter {
	return tuisubmit.NewSubmitter(j, "", tuisubmit.InputPane{}).Typing("", typeText, func() string { return "" }).Following(tr)
}

func outputJournal(t *testing.T) *tuisubmit.InputJournal {
	t.Helper()
	j, err := tuisubmit.OpenInputJournal(filepath.Join(t.TempDir(), "inputs.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

func TestTUIFirstOutput(t *testing.T) {
	for name, row := range map[string]string{
		"text":          firstTextRow,
		"tool":          `{"type":"assistant","message":{"content":[{"type":"tool_use"}]}}`,
		"end":           `{"type":"system","subtype":"turn_duration"}`,
		"timeout":       "",
		"long_thinking": firstTextRow,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := tuisubmit.NewTranslator()
				var typed []string
				typeText := func(_ context.Context, text string) error {
					typed = append(typed, text)
					return nil
				}
				s := outputSubmitter(outputJournal(t), tr, typeText)
				submit := func(i int) error {
					return s.Submit(t.Context(), tuisubmittest.Line(fmt.Sprint(i)), i, false)
				}
				if err := submit(1); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- submit(2) }()
				synctest.Wait()
				// Output still belonging to the previous turn cannot release this pair.
				tr.Row([]byte(firstTextRow))
				tr.Row([]byte(fmt.Sprintf(`{"type":"user","uuid":"read","message":{"content":%q}}`, typed[0])))
				tr.Row([]byte(`{"type":"assistant","isSidechain":true,"message":{"content":"other"}}`))
				tr.Row([]byte(`{"type":"assistant","message":{"model":"<synthetic>","content":"No response requested."}}`))
				synctest.Wait()
				if len(typed) != 1 {
					t.Fatalf("Claude can combine both inputs before the first output, leaving input 1 without a reply: %v", typed)
				}
				if name == "long_thinking" {
					tr.Row([]byte(`{"type":"assistant","message":{"content":[{"type":"thinking"}]}}`))
					select {
					case <-done:
						t.Fatal("thinking alone released the next paste")
					case <-time.After(24 * time.Second):
					}
				}
				if row == "" {
					start := time.Now()
					if err := <-done; err != nil || time.Since(start) != 30*time.Second || len(typed) != 2 || !strings.HasPrefix(typed[1], "2\n") {
						t.Fatalf("timeout after %v: typed %v, error %v", time.Since(start), typed, err)
					}
					return
				}
				tr.Row([]byte(row))
				synctest.Wait()
				select {
				case err := <-done:
					if err != nil || len(typed) != 2 || !strings.HasPrefix(typed[0], "1\n") || !strings.HasPrefix(typed[1], "2\n") {
						t.Fatalf("typed %v, error %v", typed, err)
					}
				default:
					t.Fatal("still waiting")
				}
			})
		})
	}
}

func TestTUIFirstOutputLifecycle(t *testing.T) {
	for _, action := range []string{"stop", "stop_exit", "restart", "delete", "output", "queued"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "inputs.json")
				j, err := tuisubmit.OpenInputJournal(path)
				if err != nil {
					t.Fatal(err)
				}
				defer j.Close()
				tr := tuisubmit.NewTranslator()
				var typed []string
				typeText := func(_ context.Context, text string) error {
					typed = append(typed, strings.SplitN(text, "\n", 2)[0])
					row := []byte(fmt.Sprintf(`{"type":"user","uuid":"read","message":{"content":%q}}`, text))
					if action == "queued" && len(typed) == 1 {
						tr.Row([]byte(`{"type":"queue-operation","operation":"enqueue"}`))
						tr.Row([]byte(firstTextRow))
						row = []byte(fmt.Sprintf(`{"type":"attachment","uuid":"read","attachment":{"type":"queued_command","commandMode":"prompt","prompt":%q}}`, text))
					}
					j.Observe(row)
					tr.Row(row)
					return nil
				}
				s := outputSubmitter(j, tr, typeText)
				if err := s.Submit(t.Context(), tuisubmittest.Line("one"), 1, false); err != nil {
					t.Fatal(err)
				}
				second := tuisubmittest.Line("two")
				if err := tuisubmit.AcceptInput(path, second); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- s.Submit(ctx, second, 2, true) }()
				synctest.Wait()
				if len(typed) != 1 {
					t.Fatalf("staged before %s: %v", action, typed)
				}
				switch action {
				case "stop", "stop_exit":
					if err := tuisubmit.StopInputs(path, time.Now()); err != nil {
						t.Fatal(err)
					}
					if action == "stop_exit" {
						cancel()
					}
				case "restart":
					cancel()
				case "delete":
					tuisubmit.ReleaseInput(path, second)
				}
				if action != "restart" && action != "stop_exit" {
					tr.Row([]byte(firstTextRow))
				}
				synctest.Wait()
				select {
				case err := <-done:
					var want error
					if action == "stop" {
						want = tuisubmit.ErrInputStopped
					}
					if action == "restart" || action == "stop_exit" {
						want = context.Canceled
					}
					if err != want {
						t.Fatalf("got %v, want %v", err, want)
					}
				default:
					t.Fatal("still waiting")
				}
				if action == "stop_exit" {
					replay, _, err := j.Recover(t.Context())
					if err != nil || len(replay) != 0 {
						t.Fatalf("replayed after stop: %d, error %v", len(replay), err)
					}
				}
				if action == "restart" {
					replay, _, err := j.Recover(t.Context())
					if err != nil || len(replay) != 1 {
						t.Fatalf("replay count %d, error %v", len(replay), err)
					}
					tr = tuisubmit.NewTranslator()
					next := outputSubmitter(j, tr, typeText)
					if err := next.Submit(t.Context(), replay[0], 1, true); err != nil {
						t.Fatal(err)
					}
					tr.Row([]byte(firstTextRow))
					if err := next.Submit(t.Context(), replay[0], 2, true); err != nil {
						t.Fatal(err)
					}
				}
				want := "one"
				if action == "restart" || action == "output" || action == "queued" {
					want = "one,two"
				}
				if strings.Join(typed, ",") != want {
					t.Fatalf("typed %v, want %s", typed, want)
				}
			})
		})
	}
}

// Model the observed Claude behavior: until output starts, a new paste
// replaces the pending request and only the last input gets a reply.
// A settled input with no reply is the web client's emptyResponse case.
func TestTUIBusyPairReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := tuisubmit.NewTranslator()
		var pending string
		replies := map[string]int{}
		typeText := func(_ context.Context, text string) error {
			pending, _, _ = strings.Cut(text, "\n")
			tr.Row([]byte(fmt.Sprintf(`{"type":"user","uuid":"read","message":{"content":%q}}`, text)))
			return nil
		}
		answer := func() {
			if pending != "" {
				replies[pending]++
				pending = ""
				tr.Row([]byte(firstTextRow))
			}
		}
		tr.Row([]byte(firstTextRow)) // busy with earlier work
		s := outputSubmitter(outputJournal(t), tr, typeText)
		done := make(chan error, 1)
		go func() {
			for i := 1; i <= 2; i++ {
				if err := s.Submit(t.Context(), tuisubmittest.Line(fmt.Sprint(i)), i, false); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
		synctest.Wait()
		answer()
		synctest.Wait()
		answer()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if replies["1"] != 1 || replies["2"] != 1 {
			t.Fatalf("combined requests left an empty response: reply counts %v", replies)
		}
	})
}

func TestTUIFirstOutputWriteFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		s := outputSubmitter(outputJournal(t), tuisubmit.NewTranslator(), func(context.Context, string) error {
			calls++
			if calls == 1 {
				return context.DeadlineExceeded
			}
			return nil
		})
		if err := s.Submit(t.Context(), tuisubmittest.Line("one"), 1, false); err != context.DeadlineExceeded {
			t.Fatal(err)
		}
		start := time.Now()
		if err := s.Submit(t.Context(), tuisubmittest.Line("two"), 2, false); err != nil {
			t.Fatal(err)
		}
		if calls != 2 || time.Since(start) != 0 {
			t.Fatalf("after a failed write: %d calls, waited %v", calls, time.Since(start))
		}
	})
}

func TestTUIUntrackedInputDoesNotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := tuisubmit.NewTranslator()
		var typed []string
		s := outputSubmitter(outputJournal(t), tr, func(_ context.Context, text string) error {
			typed = append(typed, strings.SplitN(text, "\n", 2)[0])
			return nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		lines := make(chan []byte, 2)
		lines <- tuisubmittest.Line("one")
		lines <- []byte(`{"type":"user","message":{"content":"/compact"}}`)
		done := make(chan struct{})
		go func() { defer close(done); s.Loop(ctx, nil, lines) }()
		synctest.Wait()
		cancel()
		<-done
		if strings.Join(typed, ",") != "one,/compact" {
			t.Fatalf("typed before exit: %v", typed)
		}
	})
}

func TestTUILocalCommandsDoNotDelayQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := outputSubmitter(outputJournal(t), tuisubmit.NewTranslator(), func(context.Context, string) error { return nil })
		start := time.Now()
		for i := 1; i <= 3; i++ {
			if err := s.Submit(t.Context(), []byte(`{"type":"user","message":{"content":"/rename notes"}}`), i, false); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Submit(t.Context(), tuisubmittest.Line("next"), 4, false); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("local commands delayed question by %v", elapsed)
		}
	})
}

func TestTUIOutputEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, row string
		want      time.Duration
	}{
		{"missing", "", 3 * time.Second},
		{"api", `{"type":"assistant","isApiErrorMessage":true,"message":{"content":"API Error"}}`, 0},
		{"synthetic_error", `{"type":"assistant","isApiErrorMessage":true,"message":{"model":"<synthetic>","content":"API Error"}}`, 0},
		{"old_text", `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","message":{"content":"old"}}`, 30 * time.Second},
		{"old_end", `{"type":"system","timestamp":"2026-01-01T00:00:01Z","subtype":"turn_duration"}`, 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := tuisubmit.NewTranslator()
				s := outputSubmitter(outputJournal(t), tr, func(_ context.Context, text string) error {
					if tc.row != "" && strings.HasPrefix(text, "one\n") {
						tr.Row([]byte(fmt.Sprintf(`{"type":"user","timestamp":"2026-01-01T00:00:02Z","uuid":"read","message":{"content":%q}}`, text)))
						tr.Row([]byte(tc.row))
					}
					return nil
				})
				if err := s.Submit(t.Context(), tuisubmittest.Line("one"), 1, false); err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				if err := s.Submit(t.Context(), tuisubmittest.Line("two"), 2, false); err != nil {
					t.Fatal(err)
				}
				if elapsed := time.Since(start); elapsed != tc.want {
					t.Fatalf("second paste at %v, want %v", elapsed, tc.want)
				}
			})
		})
	}
}
