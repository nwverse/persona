package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// WorkDrivers binds only families that receive input directly in a work pane.
type WorkDrivers interface {
	WorkAgentPaneOwner(host.Agent) (WorkDriver, bool)
	CheckOwnerInput(string, string, json.RawMessage) error
}

type WorkDriver interface {
	Submit(context.Context, string, inputwire.Message, inputwire.SendOptions) (bool, error)
}

type workSwitch interface {
	ApplySwitch(context.Context, string, inputwire.SendOptions, inputwire.Message) (bool, error)
}

type Work struct {
	input    Input
	drivers  WorkDrivers
	sent     *Sent
	announce Announcer
	reports  QueueReports
}

func NewWork(input Input, drivers WorkDrivers, sent *Sent, announce Announcer, reports QueueReports) Work {
	return Work{input, drivers, sent, announce, reports}
}

func (n Work) Send(ctx context.Context, id string, a host.Agent, params json.RawMessage, msg inputwire.Message) (bool, error, bool) {
	var opts inputwire.SendOptions
	_ = json.Unmarshal(params, &opts)
	if err := n.drivers.CheckOwnerInput(id, a.PaneID, params); err != nil {
		return false, err, true
	}
	owner, hasOwner := n.drivers.WorkAgentPaneOwner(a)
	if !hasOwner {
		return false, nil, false
	}
	var timing telemetry.NodeSendTiming
	var sendErr error
	ctx, timing = sessionexec.BeginNodeSend(ctx, n.input.pane.view.Logf, string(opts.ClientMsgID), "terminal")
	defer func() { timing.End(sendErr) }()
	// The common delivery receipt types the same message number once and replays its queued flag on a retry.
	queued, err := n.input.directory.Deliveries().OnceQueuedFlag(string(opts.ClientMsgID), func() (bool, error) {
		// A message typed meanwhile could meet the first one typed again (workAgentFirst).
		unlock := n.input.directory.Writes().Take(id)
		defer unlock()
		timing.Mark("typing_locked", true)
		if err := CheckCompact(ctx, opts); err != nil {
			sendErr = err
			return false, err
		}
		if sw, isSwitcher := owner.(workSwitch); isSwitcher && opts.ApplySwitch {
			handled, err := sw.ApplySwitch(ctx, id, opts, msg)
			if handled {
				sendErr = err
				timing.Handed(err)
				return false, err
			}
		}

		queued, err := owner.Submit(ctx, id, msg, opts)
		if err != nil {
			sendErr = err
			return false, err
		}
		timing.Handed(nil)
		n.finishWorkAgentSend(id, a.PaneID, opts, queued)
		return queued, nil
	})
	return queued, err, true
}

func (n Work) Interrupt(ctx context.Context, a host.Agent) (error, bool) {
	if _, ok := n.drivers.WorkAgentPaneOwner(a); !ok {
		return nil, false
	}
	return n.input.pane.SendKeys(ctx, a.PaneID, "escape"), true
}

// attachWorkAgentImages saves the request images and appends the shared <attached_images> block. The text is trimmed
// exactly as the work-agent prompt path always did; the number of images is the request's, including a failed save.
func AttachWorkImages(n Attachments, text string, images []proto.Image) (string, error) {
	if len(images) == 0 {
		return text, nil
	}
	paths, err := n.SaveImages(images)
	if err != nil {
		return text, err
	}
	return strings.TrimSpace(n.AttachSavedImages(text, paths, images)), nil
}

// promptWorkAgent sends one herdr agent.prompt and classifies a host refusal. beforeScreen is the screen read before
// the prompt when the family may recognize a dialog from it; empty keeps the generic classification.
func (n Input) PromptWork(ctx context.Context, id, pane, text, beforeScreen string) error {
	if err := n.pane.HostPrompt(ctx, pane, text); err != nil {
		if r := n.botmux.Refusal(err); r != nil {
			if (errors.Is(err, host.ErrDialogOpen) || errors.Is(err, host.ErrAgentBlocked)) && beforeScreen != "" && screen.Choosing(beforeScreen) {
				r = DialogRefusalOf(beforeScreen, false)
			}
			log.Printf("send %s: the host refused it, nothing typed: %v", id, err)
			return r
		}
		return fmt.Errorf("send: %w", err)
	}
	return nil
}

// finishWorkAgentSend runs the bookkeeping that follows an accepted pane prompt for every family: clears a lost
// first-message marker, keeps the pane marked working so an immediate interrupt reaches the turn, and notifies the
// session list. A queued answer also notifies the autonomy/taint stream once.
func (n Work) finishWorkAgentSend(id, pane string, opts inputwire.SendOptions, queued bool) {
	n.input.lost.Clear(id) // the message the start could not deliver went in now, or another one
	// Working until herdr shows the turn, so an interrupt right after the send stops it (sent.go, #11437).
	n.sent.Mark(pane, time.Now())
	n.announce.NotifySessionsSoon()
	time.AfterFunc(WorkSentGrace+100*time.Millisecond, func() { n.announce.NotifySessionsSoon() })
	if queued {
		n.reports.Queued(id, string(opts.ClientMsgID), opts.OnceID) // autonomy/taint
	}
}

type QueueReports interface {
	Queued(string, string, assistantwire.RelayOnceID)
}

// ReportQueued returns the same queue flag on replay and publishes only the original input.
func ReportQueued(reports QueueReports, id string, opts inputwire.SendOptions, receipt sessionexec.QueueReceipt) bool {
	if receipt.Queued() && !receipt.Replayed() {
		reports.Queued(id, string(opts.ClientMsgID), opts.OnceID)
	}
	return receipt.Queued()
}
