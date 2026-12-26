package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A resident node's notification (`personad notify`) does not end with the command that asked for it (#42030). The
// node makes the call itself: while the transport under the connection is lost the call waits, and once the manager
// resumes it the answer comes. The command is told "kept" as soon as the connection is known to be lost, or after
// NoticeWait without an answer. If the connection ends first, the notification goes to the spool under the id the
// manager was given, and the next connection's Node replays it (spool_replay.go); a manager that had it drops the repeat.

// NoticeWait bounds how long a command waits for the manager's answer.
var NoticeWait = 15 * time.Second

// lostCheck is how often a waiting command looks whether the transport was lost.
const lostCheck = 100 * time.Millisecond

// link is the node's connection as Notify sees it (*rpc.Peer).
type link interface {
	Lost() bool
	Done() <-chan struct{}
}

// NotifyCall hands the manager one notification under id. An error is the manager's refusal (*rpc.Error) or the
// connection's end; what is wrong with the notification itself is in the reply.
type NotifyCall func(ctx context.Context, req nodeclient.Request, id string) (nodeclient.NotifyReply, error)

// NoticeProblem says why input is no notification anybody can send; "" when it is one.
func NoticeProblem(input json.RawMessage) string {
	var nr nodeclient.NotifyRequest
	if json.Unmarshal(input, &nr) != nil {
		return "bad request"
	}
	if strings.TrimSpace(nr.Title) == "" && strings.TrimSpace(nr.Body) == "" {
		return "the notification is empty"
	}
	return ""
}

// Notify sends req for a command that waits as long as ctx. A command that goes away while it waits takes its
// notification with it; once it was told "kept", the notification is the node's.
func (o *Observer) Notify(ctx context.Context, peer link, sp *Spool, req nodeclient.Request, call NotifyCall) nodeclient.NotifyReply {
	if problem := NoticeProblem(req.Input); problem != "" {
		return nodeclient.NotifyReply{Error: problem}
	}
	e := NewEntry(uuid.NewString(), time.Now().UTC(), "notify", req)
	if hc := hookCallOf(ctx); hc != nil {
		e.Request = hc.sent // as it came: the replay resolves its pane again
	}
	own, cancel := context.WithCancel(context.WithoutCancel(ctx))
	var gone atomic.Bool // the command went away before it was told anything
	done := make(chan nodeclient.NotifyReply, 1)
	o.noticeStarted()
	go func() {
		defer o.noticeEnded()
		defer cancel()
		rep, err := handOver(own, peer, req, e, call)
		switch {
		case err == nil || gone.Load():
		case ended(peer, err):
			rep = sp.keepNotice(e)
		default:
			sp.log("spool: notification %s not sent: %v", e.ID, err)
		}
		done <- rep
	}()
	look, late := time.NewTicker(lostCheck), time.NewTimer(NoticeWait)
	defer look.Stop()
	defer late.Stop()
	for !peer.Lost() {
		select {
		case rep := <-done:
			return rep
		case <-look.C:
			continue
		case <-late.C:
		case <-ctx.Done():
			select {
			case <-peer.Done(): // the connection ended, not the command: where the notification went decides
				return <-done
			default:
			}
			gone.Store(true)
			cancel()
			return nodeclient.NotifyReply{Error: ctx.Err().Error()}
		}
		break
	}
	return nodeclient.NotifyReply{Queued: true}
}

// ended says whether a call failed because the connection ended. Its error may be the cause of the end.
func ended(peer link, err error) bool {
	select {
	case <-peer.Done():
		return true
	default:
		return errors.Is(err, rpc.ErrClosed)
	}
}

// handOver makes the call until the manager took or refused the notification. "Not now" (the manager cannot reach the
// hub, or still sends an earlier try) is asked again after the waits of a replay's retries, on this connection.
func handOver(ctx context.Context, peer link, req nodeclient.Request, e spoolEntry, call NotifyCall) (nodeclient.NotifyReply, error) {
	for i := 0; ; i++ {
		rep, err := call(ctx, req, e.ID)
		var refused *rpc.Error
		if !errors.As(err, &refused) || refused.Code != nodeproto.ErrHubAway && refused.Code != nodeproto.ErrSpoolBusy ||
			time.Since(e.At) > SpoolMaxAge {
			return rep, err
		}
		t := time.NewTimer(RetryWait(i))
		select {
		case <-t.C:
		case <-peer.Done():
			t.Stop()
			return rep, rpc.ErrClosed
		case <-ctx.Done():
			t.Stop()
			return rep, ctx.Err()
		}
	}
}

// keepNotice puts a notification the connection ended with in the spool, as standby keeps one, and says so.
func (sp *Spool) keepNotice(e spoolEntry) nodeclient.NotifyReply {
	dropped, err := sp.Add(e)
	if err != nil {
		sp.log("spool: keep a notification: %v", err)
		return nodeclient.NotifyReply{Error: "could not keep it for the manager: " + err.Error()}
	}
	if dropped > 0 {
		sp.log("spool: full, dropped the %d oldest", dropped)
	}
	return nodeclient.NotifyReply{Queued: true}
}

func (o *Observer) noticeStarted() {
	o.mu.Lock()
	o.notices++
	o.mu.Unlock()
}

func (o *Observer) noticeEnded() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.notices--; o.notices == 0 && o.quiet != nil {
		close(o.quiet)
		o.quiet = nil
	}
}

// noticesDone is closed once no notification is on its way; nil when none is.
func (o *Observer) noticesDone() <-chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.notices == 0 {
		return nil
	}
	if o.quiet == nil {
		o.quiet = make(chan struct{})
	}
	return o.quiet
}
