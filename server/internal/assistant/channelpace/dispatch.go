package channelpace

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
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
// another lease, even if the node has since changed epochs.
func (d DispatchState) DispatchStart(started time.Time, legacyReplay bool, renew func() error,
	start func() (proto.Session, error), save func(DispatchState) error, lang func() i18n.Lang) (proto.Session, error) {
	if d.renewStart {
		if err := renew(); err != nil {
			return proto.Session{}, RetryPreparation(err, started)
		}
		d.renewStart = false
		if err := save(d); err != nil {
			return proto.Session{}, err
		}
	} else if legacyReplay {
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
		if time.Since(started) < admissionWait {
			d.renewStart = true
			if saveErr := save(d); saveErr != nil {
				return sess, saveErr
			}
			return sess, NewRetry(err)
		}
	case apierr.DeliveryInDoubt:
		return sess, fmt.Errorf("%w: %w", Unconfirmed{}, err)
	}
	return sess, fmt.Errorf("%s%w", i18n.T(lang(), "assistant-channels_plugin.not_started"), err)
}

// DispatchSend keeps the original target and idempotency key on every attempt.
// After an ambiguous write the checkpoint switches the worker to echo reads,
// including after a process restart. A failed probe cannot authorize a write.
func (d DispatchState) DispatchSend(run channel.Run, send func() error, save func(DispatchState) error,
	seen func(proto.SessionEchoParams) bool) error {
	if len(run.MsgIDs) == 0 || run.MsgIDs[0] == "" {
		return Unconfirmed{}
	}
	if d.checkSince.IsZero() {
		err := send()
		if err == nil {
			return nil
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
		default:
			return err
		}
	}
	if seen(proto.SessionEchoParams{SessionID: wireids.SessionID(run.SessionID), ClientMsgID: wireids.ClientMsgID(run.MsgIDs[0])}) {
		return nil
	}
	if time.Since(d.checkSince) < 3*time.Minute {
		return NewRetry(Unconfirmed{})
	}
	return Unconfirmed{}
}

// RetryPreparation covers target resolution and lease acquisition before a write.
func RetryPreparation(err error, since time.Time) error {
	if err != nil && time.Since(since) < admissionWait && apierr.ClassifyDeliveryError(err) == apierr.DeliveryNotReachedTransient {
		return NewRetry(err)
	}
	return err
}
