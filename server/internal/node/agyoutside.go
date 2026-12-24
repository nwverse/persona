package node

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/proto"
)

// An agy in a terminal no engine runs (Warp, Terminal…) holds its conversation's presence lock, and no pane the node
// knows runs it (agypresence.go). Its language server runs inside that agy and asks every call for a CSRF token that
// agy 1.5.24 gives to nobody outside it: not to its hooks, not to its MCP servers, only to the commands its model runs
// (#22517). But agy takes the token it should ask for from its own environment when it starts:
// ANTIGRAVITY_SERVER_CSRF_TOKEN. `personad agy` (AgyTerminalEnv) starts agy with a fresh random one.
//
// For such a conversation the node finds the agy process whose presence lock it is and reads the token back from that
// process's environment (the same user's process only: /proc/<pid>/environ, ps -E), finds the loopback port that same
// process serves its language server on (the one answering /healthz over plain HTTP), and sends the phone's message
// there (SendUserCascadeMessage): the agy in the terminal takes it as the user's turn, shows it at once and answers it,
// in its one conversation. Nothing runs a second agy on it, so nothing forks it (#13603). An agy started any other way
// has no token the node can read: its conversation stays view only (agyexited.go) and a message is refused as before.
// The token never leaves the computer, is never stored, logged or sent to the hub, and goes only to a loopback port
// of the process that holds the conversation.

// agyOutsideListTTL is how long the session list reuses a scan of the agy processes (a send always scans afresh).
const agyOutsideListTTL = 5 * time.Second

// agyHolder is an agy process started with a token of its own: its pid and the token.
type agyHolder struct {
	pid   int
	token string
}

// agyOutsideCache keeps the last scan for the session list, which is published often.
type agyOutsideCache struct {
	mu   sync.Mutex
	at   time.Time
	scan map[string]agyHolder
}

// Variables so tests can stand in for the process table, environments, listeners and the health probe.
var (
	agyServerToken = agyinput.ReadServerToken
	agyListProcs   = listProcs
	agyListeners   = agyProcListeners
	agyLSHealthy   = agyinput.ProbeLSHealth
)

// agyOutsideHolders scans the agy processes started with a token of their own, by the conversation whose presence lock
// each holds (or, holding none, its only open brain directory). A conversation two of them claim, or that another agy
// has open as well (agyBrainOpen), is left out: which one shows it cannot be told, and a message would fork it.
func agyOutsideHolders(ctx context.Context) map[string]agyHolder {
	procs, err := agyListProcs(ctx)
	if err != nil {
		return nil
	}
	out, twice := map[string]agyHolder{}, map[string]bool{}
	self := os.Getpid()
	for pid, p := range procs {
		if p.cmd != agyAgent || procUnder(procs, pid, self) || ctx.Err() != nil {
			continue
		}
		token := agyServerToken(ctx, pid)
		if token == "" {
			continue
		}
		conversation := agyPresenceOf(ctx, pid)
		if conversation == "" {
			continue
		}
		if _, seen := out[conversation]; seen {
			twice[conversation] = true
		}
		out[conversation] = agyHolder{pid: pid, token: token}
	}
	for conversation := range twice {
		delete(out, conversation)
	}
	if len(out) == 0 {
		return out
	}
	open, ok := agyBrainRead.get()
	if !ok {
		return nil
	}
	for conversation, h := range out {
		for _, pid := range open[conversation] {
			if pid != h.pid {
				delete(out, conversation)
				break
			}
		}
	}
	return out
}

// agyOutsideReachable says, for the session list, whether a message to conversation can go to the agy in a terminal
// that holds it (a scan at most agyOutsideListTTL old; the send checks again).
func (n *Node) agyOutsideReachable(conversation string) bool {
	c := &n.agyOutside
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := time.Now(); c.at.IsZero() || now.Sub(c.at) > agyOutsideListTTL {
		ctx, cancel := context.WithTimeout(context.Background(), agyPresenceProbeTimeout)
		scan := agyOutsideHolders(ctx)
		if scan != nil && ctx.Err() == nil { // a failed or timed-out scan keeps the last whole one
			c.scan = scan
		}
		c.at = now
		cancel()
	}
	_, ok := c.scan[conversation]
	return ok
}

// agyOutsideLS is the language server of the agy in a terminal that holds conversation now, when it was started with a
// token of its own: the loopback address its own process serves it on, and that token.
func agyOutsideLS(ctx context.Context, conversation string) (agyLS, bool) {
	h, ok := agyOutsideHolders(ctx)[conversation]
	if !ok {
		return agyinput.LS{}, false
	}
	for _, l := range agyListeners(ctx, h.pid) {
		if l.pid != h.pid {
			continue
		}
		addr := net.JoinHostPort(l.addr, strconv.Itoa(l.port))
		if loopbackAddress(addr) && agyLSHealthy(ctx, addr) {
			return agyinput.NewLS(addr, h.token), true
		}
	}
	return agyinput.LS{}, false
}

// agyOutsideCall sends a message to, or interrupts, a conversation an agy in a terminal no engine runs has open (above).
// Not handled when that agy has no token the node can read: the caller refuses as before. A held message the manager
// sends again (session.send_unseen) is answered as the companion's own rows answer it (runtimes_calls.go): delivered
// when its line is seen, else unconfirmed, for the person to decide; it never goes twice. Without a token it is refused
// as a first send is, with the way to make the terminal reachable.
func (n *Node) agyOutsideCall(ctx context.Context, method, id string, params json.RawMessage, msg paneMessage) (any, error, bool) {
	if method != "session.send" && method != proto.MethodSessionSendUnseen && method != "session.interrupt" && method != "session.modes" {
		return nil, nil, false
	}
	conversation, ok := agyConversationID(id)
	if !ok {
		return nil, nil, false
	}
	if method == "session.modes" { // reaches its language server but has no remote mode switch (#40108)
		ctx, cancel := context.WithTimeout(ctx, agyInputSendWait)
		defer cancel()
		if _, ok := agyOutsideHolders(ctx)[conversation]; !ok {
			return nil, nil, false
		}
		return nil, refusal(proto.CodeAgyModelInTerminal, i18n.T(i18n.Default, "rpc-errors.agy_model_in_terminal"), nil), true
	}
	if method == "session.send" {
		unlock := n.execution().Writes().Take(id)
		defer unlock()
	}
	ctx, cancel := context.WithTimeout(ctx, agyInputSendWait)
	defer cancel()
	ls, ok := agyOutsideLS(ctx, conversation)
	if !ok {
		return nil, nil, false
	}
	if n.agyCompanionDriving(conversation) { // as agyTerminalDirect: never into the companion's own turn
		return nil, refusal(notDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered"), map[string]any{"reason": "agy_acp_active"}), true
	}
	if method == proto.MethodSessionSendUnseen {
		var opts sendOpts
		_ = json.Unmarshal(params, &opts)
		if n.checkEcho(ctx, id, opts.ClientMsgID).state == proto.EchoSeen {
			return map[string]any{"ok": true}, nil, true
		}
		return nil, echoUnconfirmed(), true
	}
	if method == "session.interrupt" {
		err := agyOutsideError(ls.CancelCascadeInvocation(ctx, conversation))
		return okResult(err), err, true
	}
	var opts sendOpts
	_ = json.Unmarshal(params, &opts)
	if err := opts.checkTerminalCompact(ctx); err != nil {
		return nil, err, true
	}
	send := func() error {
		text := msg.Text
		if len(msg.Images) > 0 {
			paths, err := n.saveImages(msg.Images)
			if err != nil {
				return err
			}
			text = attachImages(text, paths)
		}
		// A terminal outside the companion only exposes cancel and send.
		if opts.Steer && !n.steerBlocked(id) {
			root := n.agyRootKnownFor(conversation)
			status, _, err := agySummaryStatusFn(ctx, root, conversation)
			if err == nil && (status == "CASCADE_RUN_STATUS_RUNNING" || status == "RUNNING") {
				err := interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
					return false, ls.CancelCascadeInvocation(ctx, conversation)
				}, func(ctx context.Context) bool {
					return agySummaryIdle(ctx, root, conversation)
				})
				if err != nil {
					return err
				}
			}
		}
		return agyOutsideError(ls.SendCascadeMessage(ctx, conversation, text))
	}
	after := echoAfter{seq: n.runtimes.lastPushed(id), in: echoInRuntime} // the companion's row shows agy's line
	if err := n.sendWithEcho(id, opts.ClientMsgID, msg.Text, len(msg.Images), after, msg.Source, nil, send); err != nil {
		return nil, err, true
	}
	n.notifySessionsSoon()
	return map[string]any{"ok": true}, nil, true
}

// agyOutsideError says a language server's failure as a send refusal: maybe delivered when the request went out and no
// answer came back, else not delivered.
func agyOutsideError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errAgyUnconfirmed):
		return uncertain(err)
	default:
		return refusal(notDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered"), map[string]any{"reason": err.Error()})
	}
}

// agyProcListeners are the TCP ports pid listens on.
func agyProcListeners(ctx context.Context, pid int) []listener {
	if runtime.GOOS == "linux" {
		return procfsListeners("/proc", []int{pid})
	}
	ls, _ := lsofListeners(ctx, []int{pid})
	return ls
}
