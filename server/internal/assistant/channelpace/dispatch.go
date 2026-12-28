package channelpace

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const admissionWait = 15 * time.Minute

// Unconfirmed marks a delivery whose outcome cannot be established safely.
type Unconfirmed struct{}

func (Unconfirmed) Error() string { return "channel delivery could not be confirmed" }

// DispatchState is part of the revision-fenced admission checkpoint.
type DispatchState struct {
	checkSince time.Time
	renewStart bool
}

// RestoreDispatch resumes the decision saved alongside the pinned turn.
func RestoreDispatch(checkSince time.Time, renewStart bool) DispatchState {
	return DispatchState{checkSince: checkSince, renewStart: renewStart}
}

// Checkpoint returns both facts for the same revision of the admission.
func (d DispatchState) Checkpoint() (time.Time, bool) {
	return d.checkSince, d.renewStart
}

// DispatchStart renews a cached start refusal only after proof of non-delivery.
// Persist the new lease before issuing the start. A lost reply must never mint
// another lease; an in-doubt start with a valid epoch retries the same lease
// within channel.QueuedMost so the node can return its cached receipt.
func (d DispatchState) DispatchStart(started time.Time, hasEpoch, replay bool, renew func() error,
	start func() (proto.Session, error), save func(DispatchState) error, lang func() i18n.Lang) (proto.Session, error) {
	inFlight := replay && !d.renewStart
	if d.renewStart {
		if err := renew(); err != nil {
			return proto.Session{}, RetryPreparation(err, started)
		}
		d.renewStart = false
		if err := save(d); err != nil {
			return proto.Session{}, err
		}
	} else if replay && !hasEpoch {
		return proto.Session{}, Unconfirmed{}
	}
	sess, err := start()
	if err == nil {
		if sess.SessionID == "" {
			return sess, Unconfirmed{}
		}
		return sess, nil
	}
	switch apierr.ClassifyDeliveryError(err) {
	case apierr.DeliveryNotReachedTransient:
		if inFlight {
			if hasEpoch && time.Since(started) < channel.QueuedMost {
				return sess, NewRetry(err)
			}
			return sess, fmt.Errorf("%w: %w", Unconfirmed{}, err)
		}
		if time.Since(started) < admissionWait {
			d.renewStart = true
			if saveErr := save(d); saveErr != nil {
				return sess, saveErr
			}
			return sess, NewRetry(err)
		}
	case apierr.DeliveryInDoubt:
		if hasEpoch && !isStartEpochExpired(err) && time.Since(started) < channel.QueuedMost {
			return sess, NewRetry(err)
		}
		return sess, fmt.Errorf("%w: %w", Unconfirmed{}, err)
	}
	return sess, fmt.Errorf("%s%w", i18n.T(lang(), "assistant-channels_plugin.not_started"), err)
}

func isStartEpochExpired(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == assistantwire.CodeChannelStartEpoch
}

// DispatchSend keeps the original target and idempotency key on every attempt.
// After an ambiguous write the checkpoint switches the worker to echo reads,
// including after a process restart. On replay, a failed send first checks the
// echo before deciding whether to retry or settle.
func (d DispatchState) DispatchSend(run channel.Run, replay bool, send func() error, save func(DispatchState) error,
	seen func(proto.SessionEchoParams) bool) error {
	if len(run.MsgIDs) == 0 || run.MsgIDs[0] == "" {
		return Unconfirmed{}
	}
	echo := proto.SessionEchoParams{SessionID: wireids.SessionID(run.SessionID), ClientMsgID: wireids.ClientMsgID(run.MsgIDs[0])}
	if d.checkSince.IsZero() {
		err := send()
		if err == nil {
			return nil
		}
		checked := false
		if replay && seen != nil {
			checked = true
			if seen(echo) {
				return nil
			}
		}
		switch apierr.ClassifyDeliveryError(err) {
		case apierr.DeliveryNotReachedTransient:
			if time.Since(run.Started) < admissionWait {
				return NewRetry(err)
			}
			return err
		case apierr.DeliveryInDoubt:
			d.checkSince = time.Now().UTC()
			if err := save(d); err != nil {
				return err
			}
			if !checked && seen != nil && seen(echo) {
				return nil
			}
			if time.Since(d.checkSince) < 3*time.Minute {
				return NewRetry(Unconfirmed{})
			}
			return Unconfirmed{}
		default:
			return err
		}
	}
	if seen != nil && seen(echo) {
		return nil
	}
	if time.Since(d.checkSince) < 3*time.Minute {
		return NewRetry(Unconfirmed{})
	}
	return Unconfirmed{}
}

// RetryPreparation covers read-only target resolution and lease acquisition before a write.
func RetryPreparation(err error, since time.Time) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	decision := apierr.ClassifyDeliveryError(err)
	if (decision == apierr.DeliveryNotReachedTransient || decision == apierr.DeliveryInDoubt) && time.Since(since) < admissionWait {
		return NewRetry(err)
	}
	return err
}

// ObserveSince returns accepted when recorded, or falls back to the first observation time for legacy rows.
func ObserveSince(observed *time.Time, accepted time.Time) time.Time {
	if !accepted.IsZero() {
		return accepted
	}
	if observed.IsZero() {
		*observed = time.Now().UTC()
	}
	return *observed
}
