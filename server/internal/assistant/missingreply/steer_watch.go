package missingreply

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// steerVerifyInterval / steerMaxVerify bound the post-Esc recovery watch. The
// hard cap mirrors the owner-turn cap: past it a still-live turn gets the
// explicit retryable notice instead of an endless "thinking" state.
var (
	steerVerifyInterval = 5 * time.Second
	steerMaxVerify      = 30 * time.Minute
)

// steerWatchActive keeps at most one watcher per conversation across the
// several steer_timeout paths.
var steerWatchActive sync.Map // machine+"\x00"+sid -> struct{}

func acquireSteerWatch(machine, sid string) bool {
	_, loaded := steerWatchActive.LoadOrStore(machine+"\x00"+sid, struct{}{})
	return !loaded
}

func releaseSteerWatch(machine, sid string) { steerWatchActive.Delete(machine + "\x00" + sid) }

// steerRecoverNow is the pure timing/status decision, split for table tests:
// true when the verifier should run the missing-reply recovery. A newer owner
// input (stop) is checked by the caller before this.
func steerRecoverNow(status string, starting bool, age time.Duration) bool {
	if age >= steerMaxVerify {
		return true
	}
	if starting {
		return false
	}
	switch status {
	case "idle", "done", "interrupted", "offline":
		return true
	default:
		return false
	}
}

// WatchSteerTimeout arms the bounded recovery for an owner turn whose Esc
// steer timed out unsettled (steer_timeout, relay never written). It re-checks
// until the conversation settles (then the ordinary missing-reply recovery does
// one safe answer-again, else a retry notice) or the hard bound with live work
// (then an explicit retryable failure notice). A newer owner input supersedes.
func (c *Component) WatchSteerTimeout(ctx context.Context, machine, sid string) {
	if machine == "" || sid == "" || !acquireSteerWatch(machine, sid) {
		return
	}
	defer releaseSteerWatch(machine, sid)
	armed := time.Now().UTC()
	ticker := time.NewTicker(steerVerifyInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		sess, ok := c.host.Session(ctx, machine, sid)
		if !ok {
			if time.Since(armed) >= steerMaxVerify {
				c.writeSteerNotice(ctx, machine, sid)
				return
			}
			continue
		}
		if c.ownerInputSuperseded(ctx, machine, sid, armed) {
			return
		}
		if !steerRecoverNow(sess.Status, sess.Starting, time.Since(armed)) {
			continue
		}
		if c.host.QueuedFor(sid) > 0 || len(sess.Queued) > 0 || todoruntime.BackgroundRunning(sess) {
			if time.Since(armed) < steerMaxVerify {
				continue
			}
			c.writeSteerNotice(ctx, machine, sid)
			return
		}
		// The Esc cancelled the owner turn: the ordinary recovery treats an
		// explicit stop as intentional and skips it (Stopped), and an
		// "interrupted" status likewise has no answer to recover. Leave the
		// owner one retryable notice instead of a stuck thinking state. Other
		// idle/done settlements go through the transcript-based answer-again.
		if sess.Status == "interrupted" || Stopped(sess) {
			c.writeSteerNotice(ctx, machine, sid)
			return
		}
		c.Recover(ctx, machine, sess)
		return
	}
}

// ownerInputSuperseded reports a persisted owner input newer than the steer
// timeout, i.e. a fresh owner send started a later turn.
func (c *Component) ownerInputSuperseded(ctx context.Context, machine, sid string, armed time.Time) bool {
	st, ok := c.host.Store().(replyInputStore)
	if !ok {
		return false
	}
	var input replyInput
	found, err := st.Setting(ctx, replyInputPrefix+machine+"/"+sid, &input)
	return err == nil && found && input.At.After(armed)
}

// writeSteerNotice leaves the retryable failure line once under a stable id.
func (c *Component) writeSteerNotice(ctx context.Context, machine, sid string) {
	lang := c.host.Lang(ctx)
	id := "assistant-steer-timeout-" + fmt.Sprintf("%x", sha256.Sum256([]byte(machine+"\x00"+sid)))
	text := i18n.T(lang, "rpc-errors.steer_timeout")
	_, _ = c.host.AppendFeedOnce(ctx, id, sid, assistantwire.FeedNotice, "",
		assistantwire.FeedNoticeBody{Text: text})
}
