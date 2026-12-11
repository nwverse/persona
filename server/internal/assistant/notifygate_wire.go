package assistant

import (
	"context"
	"slices"
	"time"
)

// The decision-rights gate's side of the root package (notify_decision_gate.go): the owner quotes' bookkeeping. A
// one-time owner_quote authorizes one notification; the quotes used up are kept on the notifications book
// (notificationBook, notifylog_wire.go) under its lock, and saved in the store.

const (
	notifyOwnerQuotesKey   = "assistant.notify_owner_quotes"
	maxNotifyOwnerQuotes   = 200
	notifyOwnerQuoteMaxAge = 14 * 24 * time.Hour
)

type consumedOwnerQuote struct {
	Key string    `json:"key"`
	At  time.Time `json:"at"`
}

func (s *Service) loadOwnerQuotesLocked(ctx context.Context) {
	if s.notifs.quotesLoaded {
		return
	}
	if st := s.store(); st != nil {
		var saved []consumedOwnerQuote
		if found, err := st.Setting(ctx, notifyOwnerQuotesKey, &saved); err == nil && found {
			s.notifs.ownerQuotes = saved
		} else if err != nil {
			s.logf("assistant: load consumed owner quotes: %v", err)
			return
		}
	}
	s.notifs.quotesLoaded = true
}

func (s *Service) isOwnerQuoteConsumed(ctx context.Context, token string, now time.Time) bool {
	if token == "" {
		return false
	}
	cutoff := now.Add(-notifyOwnerQuoteMaxAge)
	s.notifs.mu.Lock()
	defer s.notifs.mu.Unlock()
	s.loadOwnerQuotesLocked(ctx)
	for _, q := range s.notifs.ownerQuotes {
		if q.Key == token && (q.At.IsZero() || q.At.After(cutoff)) {
			return true
		}
	}
	return false
}

func (s *Service) consumeOwnerNotifyQuote(ctx context.Context, token string, now time.Time) {
	if token == "" {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff := now.Add(-notifyOwnerQuoteMaxAge)
	s.notifs.mu.Lock()
	defer s.notifs.mu.Unlock()
	s.loadOwnerQuotesLocked(ctx)
	s.notifs.ownerQuotes = slices.DeleteFunc(s.notifs.ownerQuotes, func(q consumedOwnerQuote) bool {
		return q.Key == token || (!q.At.IsZero() && q.At.Before(cutoff))
	})
	s.notifs.ownerQuotes = append(s.notifs.ownerQuotes, consumedOwnerQuote{Key: token, At: now.UTC()})
	if len(s.notifs.ownerQuotes) > maxNotifyOwnerQuotes {
		s.notifs.ownerQuotes = slices.Clone(s.notifs.ownerQuotes[len(s.notifs.ownerQuotes)-maxNotifyOwnerQuotes:])
	}
	if st := s.store(); st != nil && s.notifs.quotesLoaded {
		if err := st.PutSetting(ctx, notifyOwnerQuotesKey, s.notifs.ownerQuotes); err != nil {
			s.logf("assistant: save consumed owner quotes: %v", err)
		}
	}
}
