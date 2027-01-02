package ccplugin

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// Persona's Claude Code plugin (integrations/claude-code-plugin; docs/integrations/claude-integration.md "Owner input
// through the Persona plugin"). A claude outside Persona's terminals — Claude's desktop app, a terminal no engine runs,
// a background session — has no pane to type into, and its peer inbox tells the model that what comes through it is
// another session's, never the person's approval. The plugin, loaded in such a claude, asks this node for messages,
// owner turn interrupts and session-scoped model / effort overrides over the node socket while the session lives:
// messages go in with $.prompt.submit({asUser: true}), interrupts abort the active main-loop turn, and model / effort
// overrides rewrite main-loop turn.step calls without touching global settings files.
//
// Only the owner's own messages go that way (session.send's owner_input, which the devices manager sets for a message
// typed in the owner's app, devices.go ownerInputParams). With the plugin's busy_input capability they go at rest and
// while a turn runs; an older plugin gets them only at rest. One waiting on a dialog gets the message through the inbox
// as before (it queues there, or answers its question), and so does everyone else's message. Owner-attested interrupts
// use the plugin's interrupt capability, with the inbox as fallback. When the plugin does not take a message in time or
// says it did not submit it, it goes through the inbox too, and session.send says which way it went (delivered_as,
// relay_reason).
//
// The wire is HTTP/1.1 on the node socket (ServeHTTP), since a plugin's only local transport is $.http.fetch over
// a Unix socket: POST /claude-plugin/v1/poll and /ack, JSON both ways (the plugin's README.md). The node answers only
// the claude process that has the session open: the socket's other end, as the system names it (peer.SocketPeerPID), must
// be the pid of that session's sessions/<pid>.json. No other process of the user, and no other session, can take a
// session's messages; and nothing that comes in on the socket ever becomes a message, which only session.send makes.

// Delivery keeps pickup, submission, confirmation and reconnect deadlines local
// to a node. Zero values select the wire protocol's defaults.
type Delivery struct {
	pickup, submit, confirm, rejoin time.Duration
}

func NewDelivery(pickup, submit, confirm, rejoin time.Duration) Delivery {
	return Delivery{pickup, submit, confirm, rejoin}
}

func (d Delivery) Settings(ctx context.Context, r *peer.PluginRegistry, id string, pid int, model, effort string) (handled bool, err error) {
	if !r.SettingsCapable(id, pid, time.Now()) {
		return false, nil
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	upd := peer.PluginSettings{
		ID:     strings.ReplaceAll(uuid.NewString(), "-", ""),
		Model:  model,
		Effort: effort,
	}
	acks := r.Expect(id, upd.ID)
	defer r.Settle(id, upd.ID)
	if !r.HandOver(ctx, id, pid, peer.PluginDelivery{Messages: []peer.PluginMessage{}, Settings: &upd}, cmp.Or(d.pickup, peer.PluginPickupWait)) {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		// Poll is momentarily reconnecting: queue it for the next poll rather than dropping the user's pick.
		r.QueueSettings(id, model, effort)
		return true, nil
	}
	timer := time.NewTimer(cmp.Or(d.submit, peer.PluginSubmitWait))
	defer timer.Stop()
	select {
	case a := <-acks:
		if !a.Submitted {
			return true, fmt.Errorf("claude plugin rejected settings (%s)", a.Reason)
		}
		return true, nil
	case <-timer.C:
		return true, nil
	case <-ctx.Done():
		return true, ctx.Err()
	}
}

// Rejoined waits only for a plugin that could have been loaded when the process started.
func (d Delivery) Rejoined(ctx context.Context, r *peer.PluginRegistry, id string, pid int) bool {
	wait := cmp.Or(d.rejoin, peer.PluginRejoinWait)
	deadline := time.Now().Add(wait)
	for r.Session(id, pid, time.Now()) == nil {
		if time.Now().After(deadline) {
			log.Printf("send %s: claude %d can have Persona's plugin and none polled within %s of this node starting", id, pid, wait)
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return true
}

// Send hands text, the owner's own message, to the plugin in claude c, which has session id open. true when the
// session took it as the person's input: the transcript shows the prompt (or its queue entry), or the plugin said it
// submitted it. false with why it did not, nothing submitted (the caller sends it through the inbox).
//
// At rest the prompt starts a turn. While a turn runs, and while the session waits on a dialog (a permission prompt, a
// plan to approve: sendOutside sends the answer to a question at priority now, never here), Claude Code writes the
// prompt's queue entry at once and runs it as the person's words when the turn ends; a session in bypassPermissions
// mode does not hold it, as it can hold an inbox message (measured with Claude Code 2.1.329, 2026-11-22: docs/
// integrations/claude-integration.md "Owner input through the Persona plugin"). Only a plugin that says busy_input
// gets it then: an older one waits on its submit until that turn, polling nothing meanwhile.
func (d Delivery) Send(ctx context.Context, r *peer.PluginRegistry, id string, pid int, status, text string, transcriptPath func(string) string) (bool, string) {
	idle := claude.MapBgStatus(status) == proto.StatusIdle
	working := status == "busy" || status == "waiting"
	switch {
	case idle:
	case working && r.BusyInputCapable(id, pid, time.Now()):
	case working:
		return false, peer.RelayOutdated
	default:
		return false, peer.RelayBusy
	}
	anchor := peer.NewTranscriptAnchor(transcriptPath(id))
	m := peer.PluginMessage{ID: strings.ReplaceAll(uuid.NewString(), "-", ""), Text: text, DeadlineMS: time.Now().Add(cmp.Or(d.submit, peer.PluginSubmitWait)).UnixMilli()}
	acks := r.Expect(id, m.ID)
	defer r.Settle(id, m.ID)
	if !r.HandOver(ctx, id, pid, peer.PluginDelivery{Messages: []peer.PluginMessage{m}}, cmp.Or(d.pickup, peer.PluginPickupWait)) {
		return false, peer.RelayUnavailable
	}
	deadline := time.Now().Add(cmp.Or(d.confirm, peer.PluginConfirmWait))
	submitted := false
	cursor := peer.NewPluginTranscriptCursor(text)
	for {
		anchor.Path = transcriptPath(id)
		obs := cursor.ObserveContext(ctx, anchor)
		if obs.Seen {
			if claude.VerifyPluginEnqueueLive(obs) {
				sessionexec.MarkQueued(ctx, false)
			}
			return true, ""
		}
		if submitted && !idle {
			return true, "" // the ACK confirms submission, but not that the message is still queued
		}
		if time.Now().After(deadline) {
			if submitted {
				return true, "" // its turn started with it (the plugin's submit resolves then); the line is late
			}
			log.Printf("send %s: the plugin took it and nothing showed it went in within %s", id, cmp.Or(d.confirm, peer.PluginConfirmWait))
			return false, peer.RelayUnconfirmed
		}
		select {
		case a := <-acks:
			if !a.Submitted {
				log.Printf("send %s: the plugin did not submit it (%s)", id, a.Reason)
				return false, peer.RelayRefused
			}
			submitted = true
		case <-ctx.Done():
			return false, peer.RelayUnconfirmed
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// Interrupt asks Persona's plugin in claude c to abort the running main-loop turn via $.turn.abort.
// Returns true when the plugin confirmed the abort (or the turn settled while the abort was in flight); false when no
// interrupt-capable plugin answered or it declined, leaving interruptOutside to fall back to the peer inbox.
func (d Delivery) Interrupt(ctx context.Context, r *peer.PluginRegistry, id string, pid int, busy func(string) bool) bool {
	if !r.InterruptCapable(id, pid, time.Now()) {
		return false
	}
	req := peer.PluginInterrupt{
		ID:         strings.ReplaceAll(uuid.NewString(), "-", ""),
		DeadlineMS: time.Now().Add(cmp.Or(d.submit, peer.PluginSubmitWait)).UnixMilli(),
	}
	acks := r.Expect(id, req.ID)
	defer r.Settle(id, req.ID)
	if !r.HandOver(ctx, id, pid, peer.PluginDelivery{Messages: []peer.PluginMessage{}, Interrupt: &req}, cmp.Or(d.pickup, peer.PluginPickupWait)) {
		return false
	}
	deadline := time.Now().Add(cmp.Or(d.submit, peer.PluginSubmitWait))
	for {
		if !busy(id) {
			log.Printf("interrupt %s: claude %d settled after Persona's plugin took the stop", id, pid)
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case a := <-acks:
			if a.Submitted {
				log.Printf("interrupt %s: claude %d aborted its turn through Persona's plugin", id, pid)
				return true
			}
			log.Printf("interrupt %s: the plugin did not abort (%s); falling back to inbox", id, a.Reason)
			return false
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// InstalledFor checks the actual profile used by this process.
func InstalledFor(st *proto.ClaudePlugin, dir string) bool {
	if st == nil {
		return false
	}
	for _, d := range st.ConfigDirs {
		if (d.State == proto.ClaudePluginInstalled || d.State == proto.ClaudePluginOutdated) && localpath.SameDir(d.Path, dir) {
			return true
		}
	}
	return false
}

func DesktopReady(st *proto.ClaudePlugin) bool {
	return st != nil && st.Version != "" && st.Version == st.Bundled
}
