// Package previewhost adapts the node core's callbacks to the screen-share module's host port. It is a thin
// translation layer so the preview execution package never imports a node package and the node root keeps only
// one constructor call.
//
//persona:layer library
package previewhost

import (
	"log"

	"github.com/nwverse/persona/server/internal/node/screenport"
)

type nodeScreenHost struct {
	logf        func(string, ...any)
	streams     func() screenport.StreamHost
	awake       func() func()
	session     func(string) screenport.Session
	bridge      screenport.PreviewInputBridge
	videoBridge screenport.PreviewVideoFrameBridge
}

// New builds the screen-share module's Host adapter for one node.
func New(logger *log.Logger, streams func() screenport.StreamHost, awake func() func(),
	session func(string) screenport.Session, bridge screenport.PreviewInputBridge) screenport.Host {
	logf := func(string, ...any) {}
	if logger != nil {
		logf = logger.Printf
	}
	if streams == nil {
		streams = func() screenport.StreamHost { return nil }
	}
	if awake == nil {
		awake = func() func() { return func() {} }
	}
	if session == nil {
		session = func(string) screenport.Session { return nil }
	}
	var videoBridge screenport.PreviewVideoFrameBridge
	if vb, ok := bridge.(screenport.PreviewVideoFrameBridge); ok {
		videoBridge = vb
	}
	return nodeScreenHost{logf: logf, streams: streams, awake: awake, session: session, bridge: bridge, videoBridge: videoBridge}
}

func (h nodeScreenHost) Logf() func(string, ...any) { return h.logf }

func (h nodeScreenHost) Streams() screenport.StreamHost { return h.streams() }

func (h nodeScreenHost) AwakeWatch() func() { return h.awake() }

func (h nodeScreenHost) Session(pair string) screenport.Session { return h.session(pair) }

func (h nodeScreenHost) PreviewInputBridge() screenport.PreviewInputBridge { return h.bridge }

func (h nodeScreenHost) PreviewVideoFrameBridge() screenport.PreviewVideoFrameBridge {
	return h.videoBridge
}
