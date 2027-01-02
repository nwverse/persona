package push

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

// TrafficEvent is one logical push outcome as the hub's traffic log counts it: fixed classifications and hashed ids,
// never a token, a device's name or content.
type TrafficEvent = trafficEvent

type trafficEvent struct {
	Identity     string
	Registration string
	// DeviceKind is the kind the device registered with; the log classifies it as a platform.
	DeviceKind string
	Source     string
	Route      string
	Event      string
	Action     string
	Status     int
	Bytes      int64
	Elapsed    time.Duration
}

// notePush records one logical outcome across retries using only fixed classifications and hashes.
func (p *Pusher) notePush(d Device, payload map[string]any, kind, route, action string, status int, bytes int64, elapsed time.Duration) {
	if p.traffic == nil {
		return
	}
	event := pushburst.TrafficEvent(payload, kind)
	source := "app"
	if strings.HasPrefix(event, "liveactivity") {
		source = "liveactivity"
	} else if event == "background_widget" {
		source = "widget"
	}
	p.traffic(TrafficEvent{Identity: p.identityOf(d.CredentialID), Registration: p.identityOf(d.DeviceID), DeviceKind: d.Kind, Source: source,
		Route: route, Event: event, Action: action, Status: status, Bytes: bytes, Elapsed: elapsed})
}

func (p *Pusher) noteRelayResult(d Device, payload map[string]any, kind string, err error, gone bool, bytes int64, elapsed time.Duration) {
	status := 200
	if gone {
		status = 410
	}
	p.noteSendResult(d, payload, kind, "relay", err, status, bytes, elapsed)
}

func (p *Pusher) noteDirectResult(d Device, payload map[string]any, kind string, err error, status int, bytes int64, elapsed time.Duration) {
	p.noteSendResult(d, payload, kind, "apns", err, status, bytes, elapsed)
}

func (p *Pusher) noteSendResult(d Device, payload map[string]any, kind, route string, err error, status int, bytes int64, elapsed time.Duration) {
	action := "accepted"
	if err != nil {
		action, status = "failed", 0
	} else if status != 200 {
		action = "failed"
	}
	p.notePush(d, payload, kind, route, action, status, bytes, elapsed)
}
