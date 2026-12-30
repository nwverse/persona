package main

import (
	"context"
	"encoding/json"
	"log"
	"net/netip"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The method of the program on a computer, and the codes it refuses with.
const (
	nodeNamespace = "wol"
	nodeSend      = nodeNamespace + ".send"

	codeNotRegistered = "not_registered"
	codeNoNetwork     = "no_network"
	codeSendFailed    = "send_failed"
)

// sendParams names a registered computer. There is no address in it: the program on the computer takes both the MAC
// and the network from its own settings and interfaces.
type sendParams struct {
	Device wire.CloudInstanceID `json:"device"`
	Row    string               `json:"row"` // device.row
}

type sendResult struct {
	Sent bool `json:"sent"`
}

type (
	networksFunc func() ([]network, error)
	sendFunc     func(ctx context.Context, from network, to netip.AddrPort, payload []byte) error
)

// waker is the program on a computer.
type waker struct {
	devices  []device
	networks networksFunc
	send     sendFunc
}

func nodeProgram(networks networksFunc, send sendFunc) ext.Program {
	w := &waker{networks: networks, send: send}
	return ext.Program{
		ID: about.ID, Version: about.Version, Manifest: manifest,
		Init: func(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
			var s settings
			if err := in.Config(&s); err != nil {
				return nil, err
			}
			w.devices, _, _ = devicesOf(s.Devices)
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{nodeNamespace: func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			if method != "send" {
				return nil, ext.UnknownMethod(nodeNamespace + "." + method)
			}
			var p sendParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, &ext.Error{Code: codeNotRegistered, Message: "bad parameters"}
			}
			return w.wake(ctx, p)
		}},
	}
}

// wake sends the packet of a registered computer to every network of this computer that its address is on.
func (w *waker) wake(ctx context.Context, p sendParams) (sendResult, error) {
	d, ok := findDevice(w.devices, p.Device)
	if !ok || d.row() != p.Row {
		return sendResult{}, &ext.Error{Code: codeNotRegistered, Message: "no such computer in this program's settings"}
	}
	payload := magicPacket(d.mac)
	onNetwork, sent := false, false
	for i := range wakeCopies {
		if i > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(wakeGap):
			}
		}
		if ctx.Err() != nil {
			break
		}
		nets, err := w.networks() // again for each copy: the computer may move to another network meanwhile
		if err != nil {
			log.Printf("wake-on-lan: reading the network interfaces: %v", err)
			onNetwork = true // unknown, so not "on another network"
			continue
		}
		for _, n := range nets {
			to, ok := n.reaches(d.addr)
			if !ok {
				continue
			}
			onNetwork = true
			if err := w.send(ctx, n, netip.AddrPortFrom(to, wakePort), payload); err != nil {
				log.Printf("wake-on-lan: sending: %v", err)
				continue
			}
			sent = true
		}
	}
	switch {
	case sent:
		return sendResult{Sent: true}, nil
	case onNetwork || ctx.Err() != nil:
		return sendResult{}, &ext.Error{Code: codeSendFailed, Message: "the packet could not be sent"}
	}
	return sendResult{}, &ext.Error{Code: codeNoNetwork, Message: "this computer is not on that network"}
}
