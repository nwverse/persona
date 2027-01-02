package codexdesktop

import (
	"cmp"
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

type Attachments interface {
	RelayID(context.Context) assistantwire.RelayOnceID
	PrepareImages(string, []proto.Image) (string, []string, error)
}

// A desktop follower can only start a turn. Starting over a live turn can
// deliver twice, so wait for the App's own turn record after its interrupt.
func (n *Driver) Send(ctx context.Context, src Source, text string, images []proto.Image, steer bool, media Attachments) error {
	if steer {
		if working, _ := n.chats.TurnState(ctx, src); working {
			err := interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
				return false, n.InterruptCodexDesktop(ctx, src)
			}, func(ctx context.Context) bool {
				busy, mark := n.chats.TurnState(ctx, src)
				return !busy && mark != ""
			})
			if err != nil {
				return err
			}
		}
	}
	// Refuse before saving attachments or holding a message behind a running turn on an unavailable App.
	if !CodexDesktopAvailable(src.Home()) {
		return CodexDesktopUnavailable(ctx)
	}
	text, paths, err := media.PrepareImages(text, images)
	if err != nil {
		return refusal("bad_image", err.Error(), nil)
	}

	msg := NewMessage(media.RelayID(ctx), text, paths, cmp.Or(sessionexec.SendTrace(ctx), newUUID()), "")
	// Serialize both native-queue and legacy-bus delivery per thread (codex_desktop_queue.go), and while the App runs a
	// turn on the legacy bus hold the message until the turn ends so it is never steered into the running turn.
	return n.SendOrHoldCodexDesktop(ctx, src, msg)
}

// One interrupt, then wait for positive evidence of settlement. Only the
// caller sends the message, through its ordinary send and receipt path.
func interruptForSteer(ctx context.Context, interrupt func(context.Context) (bool, error), settled func(context.Context) bool) error {
	ok, err := sessionexec.WaitInterrupt(ctx, interrupt, settled)
	if err != nil {
		return refusal("steer_interrupt_failed", i18n.T(i18n.From(ctx), "rpc-errors.steer_interrupt_failed"), nil)
	}
	if !ok {
		return refusal("steer_timeout", i18n.T(i18n.From(ctx), "rpc-errors.steer_timeout"), nil)
	}
	return nil
}
