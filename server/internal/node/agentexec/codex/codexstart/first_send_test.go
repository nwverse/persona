package codexstart

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestSendOnceBackWaitsOnlyForTheConnection(t *testing.T) {
	gone, refused := errors.New("gone"), errors.New("refused")
	isGone := func(err error) bool { return errors.Is(err, gone) }
	for _, tc := range []struct {
		name     string
		answers  func(after time.Duration) error
		want     error
		lasts    time.Duration // at most
		canceled time.Duration
	}{
		{"there at once", func(time.Duration) error { return nil }, nil, 0, 0},
		{"back after two seconds", func(after time.Duration) error {
			if after < 2*time.Second {
				return gone
			}
			return nil
		}, nil, 2100 * time.Millisecond, 0},
		{"refused once it is back", func(after time.Duration) error {
			if after < 2*time.Second {
				return gone
			}
			return refused
		}, refused, 2100 * time.Millisecond, 0},
		{"never back", func(time.Duration) error { return gone }, gone, 30 * time.Second, 0},
		{"the start is given up", func(time.Duration) error { return gone }, gone, 5 * time.Second, 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.canceled > 0 {
					time.AfterFunc(tc.canceled, cancel)
				}
				began, last := time.Now(), error(nil)
				err := SendOnceBack(ctx, 30*time.Second, func() error {
					if last != nil && !isGone(last) || time.Since(began) > 0 && last == nil {
						t.Error("sent again after an answer")
					}
					last = tc.answers(time.Since(began))
					return last
				}, isGone)
				if !errors.Is(err, tc.want) || time.Since(began) > tc.lasts {
					t.Fatalf("answered %v after %v", err, time.Since(began))
				}
			})
		})
	}
}
