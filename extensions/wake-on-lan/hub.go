package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	contribution = "lan"
	account      = wire.CloudAccountID("lan")

	nodeWait     = 15 * time.Second // for one computer's answer
	requestsKept = 256
	outcomeShown = time.Hour // how long a computer's detail tells how its last wake went
)

// nodeCaller calls a method of the program on a computer: the hub's nodes.call, or a fake in tests.
type nodeCaller func(ctx context.Context, machine, method string, params, out any) error

// text is one of the words, picked before the reader's language is known.
type text func(*words) string

// app is the hub's program.
type app struct {
	call      nodeCaller
	decisions decisions
	poll      time.Duration
	machines  []string
	devices   []device
	badRow    bool
	locale    string
	began     time.Time
	life      context.Context // ends with the program, and with it every wake not approved yet

	asking sync.Mutex // one request at a time, so that one computer never has two cards

	mu       sync.Mutex
	requests map[wire.CloudRequestID]wire.CloudInstanceID // requests taken, and the computer of each
	order    []wire.CloudRequestID                        // the same, oldest first
	waiting  map[wire.CloudInstanceID]bool                // computers with a card waiting for the user
	last     map[wire.CloudInstanceID]outcome
	cards    cardFile
}

// outcome is how a computer's last wake ended.
type outcome struct {
	say text
	at  time.Time
}

func hubProgram(connect func(*ext.Init) (decisions, error), poll time.Duration) ext.Program {
	a := &app{poll: poll}
	cloud := ext.Methods{
		"instances": ext.Method(a.instances),
		"instance":  ext.Method(a.instance),
		"action":    ext.Method(a.action),
	}
	return ext.Program{
		ID: about.ID, Version: about.Version, Manifest: manifest,
		Init: func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
			d, err := connect(in)
			if err != nil {
				return nil, err
			}
			return nil, a.init(ctx, in, d, func(ctx context.Context, machine, method string, params, out any) error {
				return hub.NodesCall(ctx, wire.HubMachineID(machine), method, params, out)
			})
		},
		Namespaces: map[string]ext.Handler{
			ext.CloudNamespace: cloud.For(contribution),
			"settings":         a.settings,
		},
	}
}

func (a *app) init(ctx context.Context, in *ext.Init, d decisions, call nodeCaller) error {
	var s settings
	if err := in.Config(&s); err != nil {
		return err
	}
	a.began = time.Now()
	a.life, a.decisions, a.call, a.machines, a.locale = ctx, d, call, s.Machines, in.Hub.Locale
	var bad int
	a.devices, bad, _ = devicesOf(s.Devices)
	a.badRow = bad >= 0
	a.requests = map[wire.CloudRequestID]wire.CloudInstanceID{}
	a.waiting = map[wire.CloudInstanceID]bool{}
	a.last = map[wire.CloudInstanceID]outcome{}
	a.cards = openCards(in.Info().DataDir)
	for _, card := range a.cards.list() { // of an earlier run: an approval given now would send nothing
		go a.withdraw(card)
	}
	return nil
}

// settings answers settings.check: a row that could not be used is refused before it is saved.
func (a *app) settings(_ context.Context, method string, raw json.RawMessage) (any, error) {
	if method != "check" {
		return nil, ext.UnknownMethod("settings." + method)
	}
	t := wordsFor(a.locale)
	var in wire.SettingsCheckParams
	var s settings
	if json.Unmarshal(raw, &in) != nil || len(in.Config) > 0 && json.Unmarshal(in.Config, &s) != nil {
		return wire.SettingsCheckResult{Error: t.badSettings}, nil
	}
	if _, row, err := devicesOf(s.Devices); err != nil {
		return wire.SettingsCheckResult{Error: t.badRow(row+1, err)}, nil
	}
	return wire.SettingsCheckResult{Ok: true}, nil
}

// instanceOf is a registered computer as the hub shows it. Nothing tells whether it is awake, so its state is always
// unknown and start is always offered. The detail says how its last wake went.
func (a *app) instanceOf(d device, t *words) wire.CloudInstance {
	detail := t.unknown
	a.mu.Lock()
	if last, ok := a.last[d.id]; a.waiting[d.id] {
		detail = t.waiting
	} else if ok && time.Since(last.at) < outcomeShown {
		detail = last.say(t)
	}
	a.mu.Unlock()
	return wire.CloudInstance{Account: account, ID: d.id, DisplayName: d.name, State: wire.CloudInstanceStateUnknown,
		StateDetail: detail, PrivateIps: []string{d.addr.String()}, Actions: []wire.CloudActionKind{wire.CloudActionKindStart}}
}

func (a *app) instances(_ context.Context, p wire.CloudInstancesParams) (wire.CloudInstanceList, error) {
	t := wordsFor(p.Locale)
	out := wire.CloudInstanceList{Instances: []wire.CloudInstance{}}
	for _, d := range a.devices {
		out.Instances = append(out.Instances, a.instanceOf(d, t))
	}
	if a.badRow {
		out.Partial, out.Detail = true, t.rowsSkipped
	}
	return out, nil
}

func (a *app) device(ref wire.CloudInstanceRef, t *words) (device, error) {
	if d, ok := findDevice(a.devices, ref.ID); ok && ref.Account == account {
		return d, nil
	}
	return device{}, cloudError(wire.CloudErrorCodeNotFound, t.notRegistered)
}

func (a *app) instance(_ context.Context, p wire.CloudInstanceParams) (wire.CloudInstance, error) {
	t := wordsFor(p.Locale)
	d, err := a.device(p.Instance, t)
	if err != nil {
		return wire.CloudInstance{}, err
	}
	return a.instanceOf(d, t), nil
}

// action is cloud.action. The hub's own confirmation came first, but Persona may have given it for the user (the
// autonomous policy) and the call does not say who did. So this only asks the user; the packet waits for the answer.
func (a *app) action(ctx context.Context, p wire.CloudActionParams) (wire.CloudActionResult, error) {
	t := wordsFor(p.Locale)
	if p.Action != wire.CloudActionKindStart {
		return wire.CloudActionResult{}, cloudError(wire.CloudErrorCodeUnsupported, t.unsupported)
	}
	d, err := a.device(p.Instance, t)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	if len(a.machines) == 0 {
		return wire.CloudActionResult{}, cloudError(wire.CloudErrorCodeRefused, t.noSender)
	}
	if p.RequestID == "" {
		return wire.CloudActionResult{}, cloudError(wire.CloudErrorCodeFailed, t.notAsked)
	}

	a.asking.Lock()
	defer a.asking.Unlock()
	accepted := wire.CloudActionResult{Status: wire.CloudActionStatusAccepted, Message: t.waiting}
	a.mu.Lock()
	taken, again := a.requests[p.RequestID]
	waiting := a.waiting[d.id]
	a.mu.Unlock()
	switch {
	case again && taken != d.id:
		return wire.CloudActionResult{}, cloudError(wire.CloudErrorCodeRefused, t.reused)
	case again && !waiting:
		accepted.Message = a.instanceOf(d, t).StateDetail
		return accepted, nil
	case waiting:
		a.take(p.RequestID, d.id)
		return accepted, nil
	}

	ask := cardFor(d, p.RequestID, t)
	card, err := a.raise(ctx, ask)
	switch {
	case errors.Is(err, errSettled):
		return wire.CloudActionResult{}, cloudError(wire.CloudErrorCodeRefused, t.settled)
	case err != nil && !errors.Is(err, errLost): // follow finds the card of a lost answer
		log.Printf("wake-on-lan: asking for approval: %v", err)
		return wire.CloudActionResult{}, cloudError(wire.CloudErrorCodeFailed, t.notAsked)
	}
	a.mu.Lock()
	a.waiting[d.id] = true
	a.mu.Unlock()
	a.take(p.RequestID, d.id)
	go a.follow(d, ask, card)
	return accepted, nil
}

// take remembers a request, so that sending it again neither asks nor wakes again.
func (a *app) take(id wire.CloudRequestID, d wire.CloudInstanceID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.requests[id]; ok {
		return
	}
	a.requests[id] = d
	if a.order = append(a.order, id); len(a.order) > requestsKept {
		delete(a.requests, a.order[0])
		a.order = slices.Delete(a.order, 0, 1)
	}
}

// follow waits for the user's answer to a card and sends the packet once, only if the user approved.
func (a *app) follow(d device, ask ext.RaiseDecisionRequest, card string) {
	say := a.answer(ask, card)
	if say == nil {
		say = a.wake(a.life, d)
	}
	a.mu.Lock()
	delete(a.waiting, d.id)
	a.last[d.id] = outcome{say, time.Now()}
	a.mu.Unlock()
}

// wake asks the picked computers in turn until one sent the packet. Each sends only on a network the registered address
// is on.
func (a *app) wake(ctx context.Context, d device) text {
	var errs []error
	for _, machine := range a.machines {
		var out sendResult
		call, cancel := context.WithTimeout(ctx, nodeWait)
		err := a.call(call, machine, nodeSend, sendParams{Device: d.id, Row: d.row()}, &out)
		cancel()
		if err == nil && out.Sent {
			return func(t *words) string { return t.sent }
		}
		if err == nil {
			err = &ext.Error{Code: codeSendFailed, Message: "not sent"}
		}
		errs = append(errs, err)
	}
	return whyNot(errs)
}

// whyNot is the one reason to show when no computer is known to have sent the packet. An answer that says nothing
// either way (a call that timed out) comes first: "no packet was sent" would then be a guess.
func whyNot(errs []error) text {
	seen := map[string]bool{}
	for _, err := range errs {
		var e *ext.Error
		switch {
		case ext.IsNodeOffline(err):
		case errors.As(err, &e) && slices.Contains([]string{codeNoNetwork, codeSendFailed, codeNotRegistered}, e.Code):
			seen[e.Code] = true
		default:
			return func(t *words) string { return t.unconfirmed }
		}
	}
	switch {
	case seen[codeSendFailed]:
		return func(t *words) string { return t.sendFailed }
	case seen[codeNotRegistered]:
		return func(t *words) string { return t.oldSettings }
	case seen[codeNoNetwork]:
		return func(t *words) string { return t.noNetwork }
	}
	return func(t *words) string { return t.allOffline }
}

func cloudError(code wire.CloudErrorCode, message string) error {
	return &ext.Error{Code: string(code), Message: message}
}
