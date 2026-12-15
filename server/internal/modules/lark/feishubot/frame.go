// Package feishubot talks to a Feishu / Lark open platform app (a custom app with a bot): its long connection for
// events and card callbacks, and the REST calls a bot makes (send, reply, update a card, reactions, resources).
// It knows nothing of the hub; the hub decides what a message means (docs/extensions/bots.md).
package feishubot

import "github.com/nwverse/persona/server/extensions/lark/botcodec"

type Frame botcodec.Frame
type Header = botcodec.Header

const (
	frameControl = botcodec.FrameControl
	frameData    = botcodec.FrameData
)

func (f *Frame) Header(key string) string { return (*botcodec.Frame)(f).Header(key) }

func (f *Frame) headerInt(key string) (int, bool) { return (*botcodec.Frame)(f).HeaderInt(key) }

func (f *Frame) Marshal() []byte { return (*botcodec.Frame)(f).Marshal() }

func UnmarshalFrame(b []byte) (*Frame, error) {
	f, err := botcodec.UnmarshalFrame(b)
	return (*Frame)(f), err
}
