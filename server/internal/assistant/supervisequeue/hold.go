package supervisequeue

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A put-back signal waits HoldMin, doubling per put-back up to HoldMax: the bound on how late a released wake or a
// cancelled one is noticed.
const (
	HoldMin = 15 * time.Second
	HoldMax = 2 * time.Minute
)

// Hold keeps a supervision signal that a delivery attempt put back untold (a wake still to come, a recipient in its
// turn) from being taken again at once: putting it back also gives back the last-message time, so without a hold the
// digest would retry it immediately, over and over. The zero Hold holds nothing. It lives in memory only.
type Hold struct {
	until time.Time
	count int
	to    string
}

// Defer is h after one more put-back at now: until retry when that is still to come and sooner than the backoff,
// otherwise for the backoff. busyTo names the recipient seen in its turn, whose end releases it (Release); empty: none.
func (h Hold) Defer(now, retry time.Time, busyTo string) Hold {
	delay := HoldMax
	if h.count < 8 {
		delay = min(HoldMin<<h.count, HoldMax)
	}
	until := now.Add(delay)
	if retry.After(now) && retry.Before(until) {
		until = retry
	}
	return Hold{until: until, count: h.count + 1, to: busyTo}
}

// Pending reports whether h still holds at now, give or take the second a digest gathers within.
func (h Hold) Pending(now time.Time) bool { return h.until.After(now.Add(time.Second)) }

// Due is when a signal not before notBefore may go under h.
func (h Hold) Due(notBefore time.Time) time.Time {
	if h.until.After(notBefore) {
		return h.until
	}
	return notBefore
}

// Release ends h's wait, keeping its backoff, when list shows its busy recipient out of its turn; ok reports a change.
func (h Hold) Release(list []proto.Session) (Hold, bool) {
	if h.to == "" {
		return h, false
	}
	for _, c := range list {
		if c.SessionID == h.to && c.Status != proto.StatusWorking && !c.Starting {
			return Hold{count: h.count}, true
		}
	}
	return h, false
}

// InTurn is to when its listed session c is in its turn (Defer's busyTo), otherwise empty.
func InTurn(c proto.Session, listed bool, to string) string {
	if listed && (c.Status == proto.StatusWorking || c.Starting) {
		return to
	}
	return ""
}
