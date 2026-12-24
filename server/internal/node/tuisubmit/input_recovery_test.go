//go:build unix

package tuisubmit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestTUIInputRecoveryFences(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	journal := filepath.Join(dir, "inputs.json")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	open := func() *InputJournal {
		t.Helper()
		j, err := OpenInputJournal(journal)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = j.lock.Close() })
		return j
	}
	appendRows := func(rows ...map[string]any) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		enc := json.NewEncoder(f)
		for _, row := range rows {
			if err := enc.Encode(row); err != nil {
				t.Fatal(err)
			}
		}
	}
	queue := func(in tuiPendingInput) map[string]any {
		return map[string]any{"type": "queue-operation", "operation": "enqueue", "content": tuiDeliveryMarker(in.Token)}
	}
	j := open()
	inputs := []tuiPendingInput{
		{ID: "first", Token: "token-first", Line: json.RawMessage(`{}`), Sent: time.Now()},
		{ID: "second", Token: "token-second", Line: json.RawMessage(`{}`), Sent: time.Now()},
	}
	for _, in := range inputs {
		if staged, err := j.stage(in, path, CaptureInputPane(41)); !staged || err != nil {
			t.Fatalf("stage %s: %v, %v", in.ID, staged, err)
		}
		appendRows(queue(in))
	}
	if _, err := OpenInputJournal(journal); err == nil {
		t.Fatal("a replacement bridge opened a journal still locked by its predecessor")
	}
	if err := j.lock.Close(); err != nil {
		t.Fatal(err)
	}
	j = open()
	// The old process reads and combines both inputs just before it dies.
	// The parent never received that event or persisted the consumption.
	checks := 0
	retry, outcomes, err := j.recover(t.Context(), func(InputPane) bool {
		checks++
		if checks == 1 {
			return false
		}
		appendRows(map[string]any{"type": "queue-operation", "operation": "dequeue"},
			map[string]any{"type": "user", "uuid": "merged", "message": map[string]any{"content": []map[string]string{
				{"type": "text", "text": tuiDeliveryMarker(inputs[0].Token)},
				{"type": "text", "text": tuiDeliveryMarker(inputs[1].Token)},
			}}})
		return true
	})
	if err != nil || len(retry) != 0 || len(outcomes) != 2 {
		t.Fatalf("merged read: retry %v, outcomes %v, error %v", retry, outcomes, err)
	}
	for i, outcome := range outcomes {
		if outcome.ID != inputs[i].ID || outcome.ModelLine != "merged" || outcome.Status != tuiInputRead {
			t.Fatalf("outcome for input %d = %+v", i, outcome)
		}
	}
}

func TestTUIInputRecoveryDoesNotSpendATryTwice(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "transcript.jsonl")
	journal := filepath.Join(dir, "pending.json")
	if err := os.WriteFile(transcript, nil, 0600); err != nil {
		t.Fatal(err)
	}
	appendQueue := func(in tuiPendingInput) {
		t.Helper()
		f, err := os.OpenFile(transcript, os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := json.NewEncoder(f).Encode(map[string]string{
			"type": "queue-operation", "operation": "enqueue", "content": tuiDeliveryMarker(in.Token),
		}); err != nil {
			t.Fatal(err)
		}
	}
	j, err := OpenInputJournal(journal)
	if err != nil {
		t.Fatal(err)
	}
	in := tuiPendingInput{ID: "input", Token: "token", Line: json.RawMessage(`{}`), Sent: time.Now()}
	if ok, err := j.stage(in, transcript, CaptureInputPane(41)); !ok || err != nil {
		t.Fatalf("initial stage: %v, %v", ok, err)
	}
	appendQueue(in)
	dead := func(InputPane) bool { return true }
	retry, _, err := j.recover(t.Context(), dead)
	if len(retry) != 1 || !retry[0].Retried || err != nil {
		t.Fatalf("first restart: %v, %v", retry, err)
	}
	if ok, err := j.stage(retry[0], transcript, CaptureInputPane(42)); !ok || err != nil {
		t.Fatalf("stage replay: %v, %v", ok, err)
	}
	appendQueue(in)
	if err := j.lock.Close(); err != nil {
		t.Fatal(err)
	}
	j, err = OpenInputJournal(journal)
	if err != nil {
		t.Fatal(err)
	}
	defer j.lock.Close()
	retry, outcomes, err := j.recover(t.Context(), dead)
	if err != nil || len(retry) != 0 || len(outcomes) != 1 || outcomes[0].ID != in.ID || outcomes[0].Status != tuiInputUnconfirmed {
		t.Fatalf("second restart: retry %v, outcomes %v, error %v", retry, outcomes, err)
	}
}

func TestTUIInputRecoveryPreservesCancellationAndAmbiguity(t *testing.T) {
	for _, tc := range []struct {
		name, lastOperation string
		stop                bool
		want                tuiInputStatus
	}{
		{"taken back", "remove", false, tuiInputCancelled},
		{"stop before replacement", "", true, tuiInputCancelled},
		{"dequeue before user row", "dequeue", false, tuiInputUnconfirmed},
		{"partial record", "", false, tuiInputUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "transcript.jsonl")
			journal := filepath.Join(dir, "inputs.json")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			j, err := OpenInputJournal(journal)
			if err != nil {
				t.Fatal(err)
			}
			defer j.lock.Close()
			in := tuiPendingInput{ID: "one", Token: "marker", Line: json.RawMessage(`{}`), Sent: time.Now()}
			if ok, err := j.stage(in, path, CaptureInputPane(41)); !ok || err != nil {
				t.Fatalf("stage: %v, %v", ok, err)
			}
			marker := tuiDeliveryMarker(in.Token)
			enqueue, _ := json.Marshal(map[string]string{"type": "queue-operation", "operation": "enqueue", "content": marker})
			data := append(enqueue, '\n')
			if tc.lastOperation != "" {
				next, _ := json.Marshal(map[string]string{"type": "queue-operation", "operation": tc.lastOperation, "content": marker})
				data = append(data, append(next, '\n')...)
			} else if !tc.stop {
				data = append(data, []byte(`{"type":"queue-operation","operation":`)...)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if tc.stop {
				if err := writeTUIInputFile(journal+".stop", []byte(strconv.FormatInt(in.Sent.UnixNano(), 10))); err != nil {
					t.Fatal(err)
				}
			}
			retry, outcomes, err := j.recover(t.Context(), func(InputPane) bool { return true })
			if err != nil || len(retry) != 0 || !slices.EqualFunc(outcomes, []tuiPendingInput{{Status: tc.want}}, func(a, b tuiPendingInput) bool {
				return a.Status == b.Status
			}) {
				t.Fatalf("retry %v, outcomes %v, error %v", retry, outcomes, err)
			}
		})
	}
}
