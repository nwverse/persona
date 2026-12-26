package codexstart

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

// The first message is tried at once and every 100 ms while no connection can take it. It ends with the first other
// answer, or with the last refusal when the wait, the start's own time or its caller ends first; nothing is sent again
// after an answer.
func TestSendFirstEndsWithTheFirstThatComes(t *testing.T) {
	SetFirstSendWaitForTest(t, firstSendWait+70*time.Millisecond) // no end comes at the moment of a try
	gone, refused := errors.New("gone"), errors.New("refused")
	rapid.Check(t, func(rt *rapid.T) {
		tenths := func(name string, most int) time.Duration {
			return time.Duration(rapid.IntRange(0, most).Draw(rt, name)) * 100 * time.Millisecond
		}
		spent, back, canceled := tenths("spent", 1200)+50*time.Millisecond, tenths("back", 400), tenths("canceled", 400)+30*time.Millisecond
		answer := rapid.SampledFrom([]error{nil, refused}).Draw(rt, "answer")
		lasts := max(0, min(firstSendWait, firstSendAnswerBy-spent, canceled))
		want := gone
		if back <= lasts {
			want, lasts = answer, back
		}
		var got error
		var took time.Duration
		sent, afterAnswer := 0, false
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			time.AfterFunc(canceled, cancel)
			began, answered := time.Now(), false
			got = SendFirst(ctx, began.Add(-spent), func() (bool, error) {
				sent, afterAnswer = sent+1, afterAnswer || answered
				if time.Since(began) < back {
					return true, gone
				}
				answered = true
				return false, answer
			})
			took = time.Since(began)
		})
		if !errors.Is(got, want) || took != lasts || sent != int(took/(100*time.Millisecond))+1 || afterAnswer {
			rt.Fatalf("answered %v after %v and %d tries (one after the answer: %v), want %v after %v", got, took, sent, afterAnswer, want, lasts)
		}
	})
}
