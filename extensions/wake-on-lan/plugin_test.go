package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	testConfig = `{"machines": ["m1", "m2"], "devices": [
		{"name": "Study PC", "mac": "02:00:5e:10:00:01", "address": "192.168.1.20"},
		{"name": "Media box", "mac": "02:00:5e:10:00:02", "address": "10.0.0.20"}]}`
	offlineError = wire.NodesErrorCodeOffline
)

var (
	study = deviceID(mac{2, 0, 0x5e, 0x10, 0, 1})
	media = deviceID(mac{2, 0, 0x5e, 0x10, 0, 2})
)

// sentPacket is what a program on a computer would have put on the network. No test reaches a real one.
type sentPacket struct {
	from    network
	to      netip.AddrPort
	payload []byte
}

type airwave struct {
	mu   sync.Mutex
	sent []sentPacket
	err  error
}

func (w *airwave) send(_ context.Context, from network, to netip.AddrPort, payload []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	w.sent = append(w.sent, sentPacket{from, to, bytes.Clone(payload)})
	return nil
}

func (w *airwave) packets() []sentPacket {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]sentPacket(nil), w.sent...)
}

// board is the hub's owner decisions. auto answers a card the moment it is raised, as the user would.
type board struct {
	mu        sync.Mutex
	auto      *ext.OutsideDecisionAnswer
	cards     map[string]ext.OutsideDecision // by ref
	asked     []ext.RaiseDecisionRequest
	withdrawn []string
	down      bool    // withdrawing fails
	raiseErrs []error // one for each call, first; the card is raised all the same for a lost answer
}

func (b *board) connect(*ext.Init) (decisions, error) { return b, nil }

func (b *board) RaiseDecision(_ context.Context, req ext.RaiseDecisionRequest) (ext.RaiseDecisionResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cards == nil {
		b.cards = map[string]ext.OutsideDecision{}
	}
	card, old := b.cards[req.Ref]
	if !old {
		b.asked = append(b.asked, req)
		card = ext.OutsideDecision{ID: fmt.Sprint("odc_", len(b.asked)), State: ext.OutsideDecisionPending, CreatedAt: time.Now()}
		b.cards[req.Ref] = card
	}
	if len(b.raiseErrs) > 0 {
		err := b.raiseErrs[0]
		b.raiseErrs = b.raiseErrs[1:]
		return ext.RaiseDecisionResult{}, err
	}
	return ext.RaiseDecisionResult{Decision: card, Inserted: !old}, nil
}

func (b *board) GetDecision(_ context.Context, id string) (ext.OutsideDecision, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.cards {
		if c.ID == id {
			if b.auto != nil && c.Answer == nil {
				c.State, c.Answer = ext.OutsideDecisionAnswered, b.auto
			}
			return c, nil
		}
	}
	return ext.OutsideDecision{}, &ext.HubHTTPError{StatusCode: http.StatusNotFound}
}

func (b *board) WithdrawDecision(ctx context.Context, id string) (ext.OutsideDecision, error) {
	if err := ctx.Err(); err != nil {
		return ext.OutsideDecision{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.down {
		return ext.OutsideDecision{}, &ext.HubHTTPError{StatusCode: http.StatusServiceUnavailable}
	}
	for ref, c := range b.cards {
		if c.ID != id {
			continue
		}
		if c.State == ext.OutsideDecisionAnswered {
			return ext.OutsideDecision{}, &ext.HubHTTPError{StatusCode: http.StatusConflict}
		}
		c.State = ext.OutsideDecisionWithdrawn
		b.cards[ref] = c
		b.withdrawn = append(b.withdrawn, id)
		return c, nil
	}
	return ext.OutsideDecision{}, &ext.HubHTTPError{StatusCode: http.StatusNotFound}
}

func (b *board) answer(a ext.OutsideDecisionAnswer) {
	a.AnsweredAt = time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	for ref, c := range b.cards {
		if c.State == ext.OutsideDecisionPending {
			c.State, c.Answer = ext.OutsideDecisionAnswered, &a
			b.cards[ref] = c
		}
	}
}

func (b *board) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.asked)
}

var yes = ext.OutsideDecisionAnswer{OptionID: optionSend, AnsweredBy: ext.OutsideAnswerOwner}

func approving() *board { return &board{auto: &yes} }

func startNode(t *testing.T, config string, w *airwave, cidrs ...string) *exttest.Host {
	t.Helper()
	nets := func() ([]network, error) {
		var out []network
		for _, c := range cidrs {
			out = append(out, testNetwork(c))
		}
		return out, nil
	}
	return exttest.Start(t, manifest, exttest.Serve(t, nodeProgram(nets, w.send)), json.RawMessage(config))
}

// startHub starts the hub's program with nodes as the computers' programs, by machine id; a nil one is offline.
func startHub(t *testing.T, b *board, config string, nodes map[string]func(params json.RawMessage) (any, error)) *exttest.Host {
	t.Helper()
	h := exttest.Start(t, manifest, exttest.Serve(t, hubProgram(b.connect, time.Millisecond)), json.RawMessage(config))
	h.Answer("nodes.call", func(raw json.RawMessage) (any, error) {
		var p struct {
			Machine string          `json:"machine"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.Method != nodeSend {
			return nil, ext.UnknownMethod(p.Method)
		}
		f := nodes[p.Machine]
		if f == nil {
			return nil, &ext.Error{Code: offlineError, Message: "offline"}
		}
		return f(p.Params)
	})
	return h
}

func throughNode(n *exttest.Host) func(json.RawMessage) (any, error) {
	return func(params json.RawMessage) (any, error) {
		var out json.RawMessage
		err := n.Call(nodeSend, params, &out)
		return out, err
	}
}

func refuses(code string) func(json.RawMessage) (any, error) {
	return func(json.RawMessage) (any, error) { return nil, &ext.Error{Code: code, Message: code} }
}

func start(h *exttest.Host, id wire.CloudInstanceID, request string) (wire.CloudActionResult, error) {
	var out wire.CloudActionResult
	err := h.Call("cloud.action", wire.CloudActionParams{Contribution: contribution, Locale: "en",
		Instance: wire.CloudInstanceRef{Account: account, ID: id}, Action: wire.CloudActionKindStart, RequestID: wire.CloudRequestID(request)}, &out)
	return out, err
}

func detailOf(t *testing.T, h *exttest.Host, id wire.CloudInstanceID) string {
	t.Helper()
	var one wire.CloudInstance
	if err := h.Call("cloud.instance", wire.CloudInstanceParams{Contribution: contribution, Locale: "en",
		Instance: wire.CloudInstanceRef{Account: account, ID: id}}, &one); err != nil {
		t.Fatal(err)
	}
	if one.State != wire.CloudInstanceStateUnknown {
		t.Fatalf("its state reads %s", one.State)
	}
	return one.StateDetail
}

func waitDetail(t *testing.T, h *exttest.Host, id wire.CloudInstanceID, want string) {
	t.Helper()
	got := ""
	for range 1000 {
		if got = detailOf(t, h, id); got == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("it says %q, want %q", got, want)
}

func wantError(t *testing.T, err error, code wire.CloudErrorCode, message string) {
	t.Helper()
	var e *ext.Error
	if !errors.As(err, &e) || e.Code != string(code) || e.Message != message {
		t.Fatalf("got %#v, want %s: %s", err, code, message)
	}
}

func TestProtocol(t *testing.T) {
	b := &board{}
	exttest.Check(t, manifest, exttest.Serve(t, hubProgram(b.connect, time.Millisecond)))
	exttest.Check(t, manifest, exttest.Serve(t, hubProgram(b.connect, time.Millisecond)), json.RawMessage(testConfig))
	exttest.Check(t, manifest, exttest.Serve(t, nodeProgram(func() ([]network, error) { return nil, nil }, new(airwave).send)))
}

func TestInstances(t *testing.T) {
	h := startHub(t, &board{}, testConfig, nil)
	var list wire.CloudInstanceList
	if err := h.Call("cloud.instances", wire.CloudInstancesParams{Contribution: contribution, Locale: "en"}, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Instances) != 2 || list.Partial {
		t.Fatalf("%+v", list)
	}
	for _, i := range list.Instances {
		if i.State != wire.CloudInstanceStateUnknown || len(i.Actions) != 1 || i.Actions[0] != wire.CloudActionKindStart {
			t.Errorf("%s: state %s, actions %v", i.DisplayName, i.State, i.Actions)
		}
		if strings.Contains(strings.ToLower(string(i.ID)), "5e10") {
			t.Errorf("the id %s spells the MAC address", i.ID)
		}
	}
	var one wire.CloudInstance
	err := h.Call("cloud.instance", wire.CloudInstanceParams{Contribution: contribution, Locale: "en",
		Instance: wire.CloudInstanceRef{Account: account, ID: "pc-other"}}, &one)
	wantError(t, err, wire.CloudErrorCodeNotFound, en.notRegistered)
}

// A start goes through both programs: only the computer on the same network sends, to that network's broadcast
// address, only after the user approved, and what is shown then is that the packet was sent and nothing more.
func TestStart(t *testing.T) {
	var here, there airwave
	b := &board{}
	h := startHub(t, b, testConfig, map[string]func(json.RawMessage) (any, error){
		"m1": throughNode(startNode(t, testConfig, &here, "172.16.0.5/24", "192.168.1.5/24")),
		"m2": throughNode(startNode(t, testConfig, &there, "192.168.7.5/24")),
	})
	res, err := start(h, study, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != wire.CloudActionStatusAccepted || res.Message != en.waiting || res.Instance != nil {
		t.Fatalf("%+v", res)
	}
	time.Sleep(20 * time.Millisecond)
	if detailOf(t, h, study) != en.waiting || len(here.packets()) != 0 {
		t.Fatal("it did not wait for the approval")
	}
	ask := b.asked[0]
	if ask.AllowDefault == nil || *ask.AllowDefault || ask.Reversible == nil || *ask.Reversible || ask.WhyOwner != "irreversible" ||
		!strings.Contains(ask.Title, "Study PC") || !strings.Contains(ask.Background, "192.168.1.20") {
		t.Fatalf("asked %+v", ask)
	}
	b.answer(yes)
	waitDetail(t, h, study, en.sent)
	got := here.packets()
	if len(got) != wakeCopies {
		t.Fatalf("%d packets, want %d", len(got), wakeCopies)
	}
	for _, p := range got {
		if p.to.String() != "192.168.1.255:9" || p.from.local.String() != "192.168.1.5" || !bytes.Equal(p.payload, magicPacket(mac{2, 0, 0x5e, 0x10, 0, 1})) {
			t.Fatalf("sent %+v", p)
		}
	}
	if n := len(there.packets()); n != 0 {
		t.Fatalf("a computer on another network sent %d packets", n)
	}
}

func TestStartWithoutASender(t *testing.T) {
	broken := &airwave{err: errors.New("no route to host")}
	onOther := func(t *testing.T) func(json.RawMessage) (any, error) {
		return throughNode(startNode(t, testConfig, &airwave{}, "192.168.7.5/24"))
	}
	for _, tc := range []struct {
		name   string
		config string
		nodes  func(t *testing.T) map[string]func(json.RawMessage) (any, error)
		want   string
	}{
		{"none on the network", testConfig, func(t *testing.T) map[string]func(json.RawMessage) (any, error) {
			return map[string]func(json.RawMessage) (any, error){"m1": onOther(t), "m2": onOther(t)}
		}, en.noNetwork},
		{"one elsewhere, one offline", testConfig, func(t *testing.T) map[string]func(json.RawMessage) (any, error) {
			return map[string]func(json.RawMessage) (any, error){"m1": onOther(t)}
		}, en.noNetwork},
		{"all offline", testConfig, func(*testing.T) map[string]func(json.RawMessage) (any, error) { return nil }, en.allOffline},
		{"old settings", testConfig, func(t *testing.T) map[string]func(json.RawMessage) (any, error) {
			moved := strings.Replace(testConfig, "192.168.1.20", "192.168.7.20", 1)
			return map[string]func(json.RawMessage) (any, error){"m1": throughNode(startNode(t, moved, &airwave{}, "192.168.7.5/24"))}
		}, en.oldSettings},
		{"sending fails", testConfig, func(t *testing.T) map[string]func(json.RawMessage) (any, error) {
			return map[string]func(json.RawMessage) (any, error){"m1": throughNode(startNode(t, testConfig, broken, "192.168.1.5/24"))}
		}, en.sendFailed},
		// "No packet was sent" would be a guess while one computer's answer is lost.
		{"one elsewhere, one lost", testConfig, func(t *testing.T) map[string]func(json.RawMessage) (any, error) {
			return map[string]func(json.RawMessage) (any, error){"m1": onOther(t), "m2": refuses("timeout")}
		}, en.unconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startHub(t, approving(), tc.config, tc.nodes(t))
			if _, err := start(h, study, "r1"); err != nil {
				t.Fatal(err)
			}
			waitDetail(t, h, study, tc.want)
		})
	}
	b := approving()
	_, err := start(startHub(t, b, strings.Replace(testConfig, `["m1", "m2"]`, `[]`, 1), nil), study, "r1")
	wantError(t, err, wire.CloudErrorCodeRefused, en.noSender)
	if b.count() != 0 {
		t.Fatal("asked although no computer can send")
	}
}

// Each program checks the registration on its own: the hub's, and the one on the computer whatever it is asked.
func TestOnlyRegistered(t *testing.T) {
	calls := 0
	h := startHub(t, approving(), testConfig, map[string]func(json.RawMessage) (any, error){"m1": func(json.RawMessage) (any, error) {
		calls++
		return sendResult{Sent: true}, nil
	}})
	_, err := start(h, deviceID(mac{2, 0, 0x5e, 0x10, 0, 9}), "r1")
	wantError(t, err, wire.CloudErrorCodeNotFound, en.notRegistered)
	if calls != 0 {
		t.Fatalf("%d computers were asked", calls)
	}

	var w airwave
	n := startNode(t, testConfig, &w, "192.168.1.5/24")
	for _, params := range []string{`{"device": "pc-other"}`, `{}`, `{"device": "02:00:5e:10:00:09", "mac": "02:00:5e:10:00:09", "address": "192.168.1.255"}`,
		`{"device": "` + string(study) + `"}`, `{"device": "` + string(study) + `", "row": "0000000000000000"}`} {
		var e *ext.Error
		if err := n.Call(nodeSend, json.RawMessage(params), nil); !errors.As(err, &e) || e.Code != codeNotRegistered {
			t.Errorf("%s: %v", params, err)
		}
	}
	if got := w.packets(); len(got) != 0 {
		t.Fatalf("sent %+v", got)
	}
}

func TestOnlyStart(t *testing.T) {
	h := startHub(t, &board{}, testConfig, nil)
	err := h.Call("cloud.action", wire.CloudActionParams{Contribution: contribution, Locale: "en", RequestID: "r1",
		Instance: wire.CloudInstanceRef{Account: account, ID: study}, Action: wire.CloudActionKindStop}, nil)
	wantError(t, err, wire.CloudErrorCodeUnsupported, en.unsupported)
}

// testApp is the hub's program with one computer that counts the packets it was asked for. Run it in a synctest bubble.
func testApp(t *testing.T, b *board, dir string) (*app, *atomic.Int32) {
	t.Helper()
	a, sent := &app{poll: approvalPoll}, new(atomic.Int32)
	in := &ext.Init{InitializeParams: wire.InitializeParams{Extension: &wire.ExtensionInfo{DataDir: dir},
		Config: json.RawMessage(strings.Replace(testConfig, `["m1", "m2"]`, `["m1"]`, 1))}}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if err := a.init(ctx, in, b, func(_ context.Context, _, _ string, _, out any) error {
		sent.Add(1)
		out.(*sendResult).Sent = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return a, sent
}

func wakeParams(id wire.CloudInstanceID, request string) wire.CloudActionParams {
	return wire.CloudActionParams{Contribution: contribution, Locale: "en", RequestID: wire.CloudRequestID(request),
		Instance: wire.CloudInstanceRef{Account: account, ID: id}, Action: wire.CloudActionKindStart}
}

func (a *app) mustStart(t *testing.T, id wire.CloudInstanceID, request string) string {
	t.Helper()
	res, err := a.action(t.Context(), wakeParams(id, request))
	if err != nil {
		t.Fatal(err)
	}
	return res.Message
}

func (a *app) detail(id wire.CloudInstanceID) string {
	d, _ := findDevice(a.devices, id)
	return a.instanceOf(d, &en).StateDetail
}

// Nothing but the user's own choice of the send option sends a packet.
func TestOnlyTheUserApproves(t *testing.T) {
	for name, answer := range map[string]ext.OutsideDecisionAnswer{
		"declined":       {OptionID: optionSkip, AnsweredBy: ext.OutsideAnswerOwner},
		"by default":     {OptionID: optionSend, AnsweredBy: ext.OutsideAnswerDefault},
		"by nobody":      {OptionID: optionSend},
		"left to decide": {Response: "decide_yourself", AnsweredBy: ext.OutsideAnswerOwner},
		"own words":      {Text: "send", AnsweredBy: ext.OutsideAnswerOwner},
		"only a label":   {Option: en.askSend, AnsweredBy: ext.OutsideAnswerOwner},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &board{}
				a, sent := testApp(t, b, "")
				a.mustStart(t, study, "r1")
				b.answer(answer)
				time.Sleep(time.Minute)
				synctest.Wait()
				if sent.Load() != 0 || a.detail(study) != en.declined {
					t.Fatalf("sent %d, %s", sent.Load(), a.detail(study))
				}
			})
		})
	}
}

func TestApprovalExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &board{}
		a, sent := testApp(t, b, "")
		a.mustStart(t, study, "r1")
		time.Sleep(approvalWait - time.Minute)
		if a.detail(study) != en.waiting {
			t.Fatal(a.detail(study))
		}
		time.Sleep(2 * time.Minute)
		b.answer(yes) // too late
		time.Sleep(time.Minute)
		synctest.Wait()
		if sent.Load() != 0 || a.detail(study) != en.expired || len(b.withdrawn) != 1 {
			t.Fatalf("sent %d, %s, withdrawn %v", sent.Load(), a.detail(study), b.withdrawn)
		}
		time.Sleep(outcomeShown)
		if a.detail(study) != en.unknown {
			t.Fatal(a.detail(study))
		}
	})
}

func TestRepeatedRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &board{}
		a, sent := testApp(t, b, "")
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() { a.mustStart(t, study, "r1") })
		}
		wg.Wait()
		if a.mustStart(t, study, "r2") != en.waiting || b.count() != 1 {
			t.Fatalf("%d cards for one computer", b.count())
		}
		_, err := a.action(t.Context(), wakeParams(media, "r1"))
		wantError(t, err, wire.CloudErrorCodeRefused, en.reused)
		b.answer(yes)
		time.Sleep(time.Minute)
		synctest.Wait()
		for _, r := range []string{"r1", "r2"} {
			if got := a.mustStart(t, study, r); got != en.sent {
				t.Fatal(got)
			}
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if sent.Load() != 1 || b.count() != 1 {
			t.Fatalf("sent %d times, asked %d times", sent.Load(), b.count())
		}
		a.mustStart(t, study, "r3")
		b.answer(yes)
		time.Sleep(time.Minute)
		synctest.Wait()
		if sent.Load() != 2 || b.count() != 2 {
			t.Fatalf("a new request: sent %d times, asked %d times", sent.Load(), b.count())
		}
		for i := range requestsKept + 10 {
			a.take(wire.CloudRequestID(fmt.Sprint("n", i)), study)
		}
		if len(a.requests) != requestsKept || len(a.order) != requestsKept {
			t.Fatalf("%d requests are kept", len(a.requests))
		}
	})
}

// An approval in the last moment, after the last look at the card, still sends.
func TestApprovalInTheLastMoment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &board{}
		a, sent := testApp(t, b, "")
		a.poll = approvalWait - time.Second
		a.mustStart(t, study, "r1")
		time.Sleep(approvalWait - time.Millisecond)
		b.answer(yes)
		time.Sleep(time.Minute)
		synctest.Wait()
		if sent.Load() != 1 || a.detail(study) != en.sent {
			t.Fatalf("sent %d, %s", sent.Load(), a.detail(study))
		}
	})
}

// An approval that reaches the hub between the end of the wait and the withdrawal is too late.
func TestApprovalJustTooLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &board{}
		a, sent := testApp(t, b, "")
		a.mustStart(t, study, "r1")
		end := time.Now()
		time.Sleep(time.Second)
		b.answer(yes)
		if say := a.expire("odc_1", end); say == nil || say(&en) != en.expired || sent.Load() != 0 {
			t.Fatal("a late approval counts")
		}
	})
}

// A card that could not be withdrawn is tried again, and an approval of it sends nothing.
func TestWithdrawingFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &board{down: true}
		a, sent := testApp(t, b, t.TempDir())
		a.mustStart(t, study, "r1")
		a.mustStart(t, media, "r2")
		time.Sleep(approvalWait + 5*time.Minute)
		b.mu.Lock()
		b.down = false
		b.mu.Unlock()
		time.Sleep(2 * withdrawRetry)
		synctest.Wait()
		b.answer(yes)
		time.Sleep(time.Minute)
		synctest.Wait()
		if sent.Load() != 0 || len(b.withdrawn) != 2 || len(a.cards.ids) != 0 || a.detail(study) != en.expired {
			t.Fatalf("sent %d, withdrawn %v, kept %v", sent.Load(), b.withdrawn, a.cards.ids)
		}
	})
}

func TestAskingFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &board{raiseErrs: []error{errors.New("lost"), errors.New("lost"), errors.New("lost")}}
		a, sent := testApp(t, b, "")
		a.mustStart(t, study, "r1")
		time.Sleep(time.Minute)
		b.answer(yes)
		time.Sleep(time.Minute)
		synctest.Wait()
		if b.count() != 1 || sent.Load() != 1 {
			t.Fatalf("lost answers: asked %d times, sent %d times", b.count(), sent.Load())
		}
		b.raiseErrs = []error{&ext.HubHTTPError{StatusCode: http.StatusServiceUnavailable}}
		_, err := a.action(t.Context(), wakeParams(media, "r2"))
		wantError(t, err, wire.CloudErrorCodeFailed, en.notAsked)
		if a.mustStart(t, media, "r2") != en.waiting {
			t.Fatal("the same request could not ask again")
		}
	})
}

// A restart forgets the wake: its card is taken back, and neither an approval of it nor the same request sends.
func TestRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, dir := &board{down: true}, t.TempDir()
		life, stop := context.WithCancel(t.Context())
		a, sent := testApp(t, b, dir)
		a.life = life
		a.mustStart(t, study, "r1")
		time.Sleep(time.Minute)
		stop()
		synctest.Wait()
		time.Sleep(time.Second)
		a, again := testApp(t, b, dir)
		_, err := a.action(t.Context(), wakeParams(study, "r1")) // its card is still up
		wantError(t, err, wire.CloudErrorCodeRefused, en.settled)
		b.mu.Lock()
		b.down = false
		b.mu.Unlock()
		time.Sleep(2 * withdrawRetry)
		synctest.Wait()
		if len(b.withdrawn) == 0 || len(openCards(dir).ids) != 0 {
			t.Fatalf("withdrawn %v, kept %v", b.withdrawn, openCards(dir).ids)
		}
		b.answer(yes)
		time.Sleep(time.Minute)
		synctest.Wait()
		_, err = a.action(t.Context(), wakeParams(study, "r1"))
		wantError(t, err, wire.CloudErrorCodeRefused, en.settled)
		if sent.Load()+again.Load() != 0 {
			t.Fatal("a packet was sent")
		}
	})
}

// With two computers on the network, one of them sends. A computer that moves to another network stops sending.
func TestOneSender(t *testing.T) {
	var first, second airwave
	h := startHub(t, approving(), testConfig, map[string]func(json.RawMessage) (any, error){
		"m1": throughNode(startNode(t, testConfig, &first, "192.168.1.5/24")),
		"m2": throughNode(startNode(t, testConfig, &second, "192.168.1.6/24")),
	})
	if _, err := start(h, study, "r1"); err != nil {
		t.Fatal(err)
	}
	waitDetail(t, h, study, en.sent)
	if len(first.packets()) != wakeCopies || len(second.packets()) != 0 {
		t.Fatalf("sent %d and %d packets", len(first.packets()), len(second.packets()))
	}

	var w airwave
	looks := 0
	d, _, _ := devicesOf([]deviceRow{{"Study PC", "02:00:5e:10:00:01", "192.168.1.20"}})
	moving := &waker{devices: d, send: w.send, networks: func() ([]network, error) {
		if looks++; looks == 1 {
			return []network{testNetwork("192.168.1.5/24")}, nil
		}
		return []network{testNetwork("192.168.7.5/24")}, nil
	}}
	if out, err := moving.wake(t.Context(), sendParams{Device: study, Row: d[0].row()}); err != nil || !out.Sent || len(w.packets()) != 1 {
		t.Fatalf("%+v, %v, sent %d packets", out, err, len(w.packets()))
	}
}

func TestSettingsCheck(t *testing.T) {
	h := startHub(t, &board{}, testConfig, nil)
	row := func(name, mac, address string) string {
		return fmt.Sprintf(`{"name": %q, "mac": %q, "address": %q}`, name, mac, address)
	}
	good := row("A", "02:00:5e:10:00:01", "192.168.1.20")
	for _, tc := range []struct {
		rows string
		want error
	}{
		{good, nil},
		{"", nil},
		{row(" ", "02:00:5e:10:00:01", "192.168.1.20"), errName},
		{row("A", "ff:ff:ff:ff:ff:ff", "192.168.1.20"), errMAC},
		{row("A", "02:00:5e:10:00:01", "203.0.113.5"), errAddress},
		{row("A", "02:00:5e:10:00:01", "192.168.1.20/24"), errAddress},
		{row("A", "02:00:5e:10:00:01", "fd00::1"), errAddress},
		{good + "," + row("B", "02-00-5E-10-00-01", "192.168.1.21"), errTwice},
	} {
		var res wire.SettingsCheckResult
		if err := h.Call("settings.check", wire.SettingsCheckParams{Config: json.RawMessage(`{"machines": [], "devices": [` + tc.rows + `]}`),
			Secrets: map[string]string{}}, &res); err != nil {
			t.Fatal(err)
		}
		if res.Ok != (tc.want == nil) || res.Ok == (res.Error != "") {
			t.Errorf("%s: %+v, want %v", tc.rows, res, tc.want)
		}
	}
}

// A bad row that is saved all the same (an older hub, a hand-edited setting) is left out; the others still work.
func TestBadRowIsLeftOut(t *testing.T) {
	h := startHub(t, &board{}, strings.Replace(testConfig, "02:00:5e:10:00:01", "ff:ff:ff:ff:ff:ff", 1), nil)
	var list wire.CloudInstanceList
	if err := h.Call("cloud.instances", wire.CloudInstancesParams{Contribution: contribution, Locale: "en"}, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Instances) != 1 || list.Instances[0].ID != media || !list.Partial || list.Detail != en.rowsSkipped {
		t.Fatalf("%+v", list)
	}
}

// The translations are complete, and none of the words for a sent packet promises more than that.
func TestWords(t *testing.T) {
	for locale, sent := range map[string]string{"en": "packet sent", "zh-Hans": "唤醒包已发送", "ja": "送信しました"} {
		w := wordsFor(locale)
		if !strings.Contains(strings.ToLower(w.sent), sent) {
			t.Errorf("%s: %s", locale, w.sent)
		}
		raw, err := os.ReadFile("l10n/" + locale + ".json")
		if err != nil || !json.Valid(raw) {
			t.Errorf("l10n/%s.json: %v", locale, err)
		}
		for _, claim := range []string{"已唤醒", "has woken", "is awake now", "起動しました"} {
			if strings.Contains(w.sent, claim) {
				t.Errorf("%s says %q", locale, claim)
			}
		}
	}
}
