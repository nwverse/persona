package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
	"pgregory.net/rapid"
)

// The queue's model: a platform that delivers a message again until it is acknowledged, a hub that takes each message
// id once, storage and fetches that fail, and a process that stops anywhere. Time is synctest's, and its bubble also
// fails a run that leaves a goroutine behind.

// Faults of one host call or one storage commit, in the order they happen. An exhausted list means no more faults.
const (
	faultNone    = iota
	faultRefused // nothing happened
	faultLost    // it happened, the answer got lost
	faultHung    // no answer until the caller gives up
)

var errFault = errors.New("injected fault")

type faults struct {
	mu   sync.Mutex
	list []int
}

func (f *faults) next() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.list) == 0 {
		return faultNone
	}
	head := f.list[0]
	f.list = f.list[1:]
	return head
}

func (f *faults) set(list ...int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = list
}

type faultyRecords struct {
	*fakeRecords
	faults faults
}

func (r *faultyRecords) RecordsCommit(ctx context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error) {
	fault := r.faults.next()
	if fault == faultRefused {
		return wire.RecordsCommitResult{}, errFault
	}
	res, err := r.fakeRecords.RecordsCommit(ctx, batch)
	if fault == faultLost {
		return wire.RecordsCommitResult{}, errFault
	}
	return res, err
}

// queueHub takes each message id once, as the hub does, and counts the calls it answered with success.
type queueHub struct {
	pressHost
	faults   faults
	mu       sync.Mutex
	accepted []wire.ChannelMessage
	answered map[string]int // by run and id
}

// hubRun is the hub as one run of the process calls it.
type hubRun struct {
	*queueHub
	run int
}

func (h hubRun) ChannelReceive(ctx context.Context, _ string, m wire.ChannelMessage) error {
	fault := h.faults.next()
	if fault == faultRefused {
		return errFault
	}
	if fault == faultHung {
		<-ctx.Done()
		return ctx.Err()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.ContainsFunc(h.accepted, func(a wire.ChannelMessage) bool { return a.ID == m.ID }) {
		h.accepted = append(h.accepted, m)
	}
	if fault == faultLost {
		return errFault
	}
	h.answered[fmt.Sprintf("%d %s", h.run, m.ID)]++
	return nil
}

func (h *queueHub) messages() []wire.ChannelMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.accepted)
}

func (h *queueHub) ids() (ids []string) {
	for _, m := range h.messages() {
		ids = append(ids, m.ID)
	}
	return ids
}

// queuePlatform answers Feishu reads in memory: "om_f…" are merged forwards, any other message is quoted text, and every
// resource is an image. delay and refusals are by message id.
type queuePlatform struct {
	connected chan struct{}
	delay     map[string]time.Duration
	mu        sync.Mutex
	refusals  map[string]int
}

func (p *queuePlatform) TenantToken(context.Context) (string, int64, error) {
	return "t-secret", 3600, nil
}
func (p *queuePlatform) BotInfo(context.Context) (larkauth.BotInfo, error) {
	return larkauth.BotInfo{OpenID: testBotOpenID}, nil
}
func (p *queuePlatform) Endpoint(ctx context.Context) (larkauth.Endpoint, error) {
	select {
	case p.connected <- struct{}{}:
	default: // a later attempt of the same run
	}
	<-ctx.Done()
	return larkauth.Endpoint{}, ctx.Err()
}

func (p *queuePlatform) RoundTrip(r *http.Request) (*http.Response, error) {
	id, _, resource := strings.Cut(strings.TrimPrefix(r.URL.Path, "/open-apis/im/v1/messages/"), "/resources/")
	if err := waitTimer(r.Context(), p.delay[id]); err != nil {
		return nil, err
	}
	reply := func(status int, mime, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {mime}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.refusals[id] > 0:
		p.refusals[id]--
		return reply(http.StatusForbidden, "application/json", `{"code":99991672,"msg":"no permission"}`)
	case resource:
		return reply(http.StatusOK, "image/png", "\x89PNG\r\n\x1a\n"+id)
	case strings.HasPrefix(id, "om_f"):
		return reply(http.StatusOK, "application/json", fmt.Sprintf(`{"code":0,"data":{"items":[
			{"message_id":%q,"msg_type":"merge_forward","body":{"content":"{}"}},
			{"message_id":"c","upper_message_id":%q,"msg_type":"text","create_time":"1700000000000","body":{"content":"{\"text\":\"history of %s;\"}"}}]}}`, id, id, id))
	}
	return reply(http.StatusOK, "application/json", fmt.Sprintf(`{"code":0,"data":{"items":[{"message_id":%q,"msg_type":"text","body":{"content":"{\"text\":\"quoted\"}"}}]}}`, id))
}

// queueWorld is one installation: what outlives a run, and the current run.
type queueWorld struct {
	t        *testing.T
	hub      *queueHub
	records  *faultyRecords
	platform *queuePlatform
	who      policy
	runs     int
	s        *Service
	stop     func()
}

func newQueueWorld(t *testing.T) *queueWorld {
	w := &queueWorld{
		t: t, hub: &queueHub{answered: map[string]int{}}, records: &faultyRecords{fakeRecords: newFakeRecords()},
		platform: &queuePlatform{delay: map[string]time.Duration{}, refusals: map[string]int{}},
		who: policy{Owner: testOwnerOpenID, Chat: "oc_dm", Pair: "p1", Generation: 1,
			Groups: map[string]bool{"oc_group_1": false}, Visitors: map[string]bool{"oc_group_1": true}},
	}
	w.start()
	return w
}

// start runs a new process over the same records and returns once it connects, with the stored messages queued.
func (w *queueWorld) start() {
	w.runs++
	w.platform.connected = make(chan struct{}, 1)
	w.s = newService(config{
		appID: testAppID, contribution: "feishu", domain: "https://feishu.invalid", platform: w.platform, host: hubRun{w.hub, w.runs},
		identity: func(context.Context, string) (policy, error) { return w.who, nil },
		records:  w.records, httpClient: &http.Client{Transport: w.platform}, logf: func(string, ...any) {},
	})
	ctx, cancel := context.WithCancel(w.t.Context())
	ended := make(chan error, 1)
	go func(s *Service) { ended <- s.Run(ctx) }(w.s)
	<-w.platform.connected
	w.stop = func() {
		cancel()
		if err := <-ended; err != nil {
			w.t.Errorf("Run: %v", err)
		}
		for key, lane := range w.s.inbound.lanes {
			if lane.running {
				w.t.Errorf("lane %q still runs after Run returned", key)
			}
		}
	}
}

func (w *queueWorld) restart() { w.stop(); w.start() }

// send delivers an event and reports whether it was acknowledged.
func (w *queueWorld) send(event []byte) bool {
	started := time.Now()
	_, err := w.s.handlePayload(w.t.Context(), event)
	if took := time.Since(started); took > 3*time.Second {
		w.t.Errorf("the platform waited %v for its answer", took)
	}
	return err == nil
}

type queueMessage struct {
	id, parent, kind, text string
	lane                   int // 0: the private chat, 1: the group, 2 and 3: its topics
}

func (m queueMessage) event() []byte {
	msgType, content := "text", map[string]string{"text": m.text}
	switch m.kind {
	case "image":
		msgType, content = "image", map[string]string{"image_key": "img"}
	case "forward":
		msgType, content = "merge_forward", map[string]string{}
	}
	raw, _ := json.Marshal(content)
	switch m.lane {
	case 0:
		return ownerDMEvent(m.id, m.parent, msgType, string(raw))
	case 1:
		return ownerGroupEvent(m.id, "", "", m.parent, msgType, string(raw))
	}
	return ownerGroupEvent(m.id, fmt.Sprintf("ot_%d", m.lane), "om_root", m.parent, msgType, string(raw))
}

// queueStep sends (or sends again) a message, lets time pass, or replaces the process.
type queueStep struct {
	send    int // index into messages, -1 for none
	pass    time.Duration
	restart bool
}

type queuePlan struct {
	messages              []queueMessage
	steps                 []queueStep
	delay                 map[string]time.Duration
	refusals              map[string]int
	hubFaults, saveFaults []int
}

func drawQueuePlan(t *rapid.T) queuePlan {
	p := queuePlan{delay: map[string]time.Duration{}, refusals: map[string]int{}}
	pass := func(most int) {
		d := time.Duration(rapid.IntRange(0, most).Draw(t, "pass")) * 100 * time.Millisecond
		p.steps = append(p.steps, queueStep{send: -1, pass: d})
	}
	add := func(m queueMessage) {
		p.delay[m.id] = time.Duration(rapid.IntRange(0, 40).Draw(t, "fetch")) * 100 * time.Millisecond
		p.messages = append(p.messages, m)
		p.steps = append(p.steps, queueStep{send: len(p.messages) - 1})
	}
	text := func(id, parent string, lane int) queueMessage {
		return queueMessage{id: id, parent: parent, kind: "text", text: "say " + id, lane: lane}
	}
	for i := range rapid.IntRange(1, 10).Draw(t, "steps") {
		id, lane := fmt.Sprintf("om_%d", i), rapid.IntRange(0, 3).Draw(t, "lane")
		switch rapid.SampledFrom([]string{"text", "text", "image", "quote", "pair", "pair", "forward", "again", "pass", "restart"}).Draw(t, "step") {
		case "text":
			add(text(id, "", lane))
		case "image":
			add(queueMessage{id: id, kind: "image", lane: lane})
		case "quote":
			add(text(id, "om_old", lane))
		case "forward":
			add(queueMessage{id: fmt.Sprintf("om_f%d", i), kind: "forward"})
		case "pair":
			forward := queueMessage{id: fmt.Sprintf("om_f%d", i), kind: "forward"}
			note := text(id, forward.id, 0)
			p.refusals[forward.id] = rapid.IntRange(0, 3).Draw(t, "refusals")
			first, second := forward, note
			if rapid.Bool().Draw(t, "note first") {
				first, second = note, forward
			}
			add(first)
			pass(40)
			switch rapid.SampledFrom([]string{"", "", "text", "command", "restart"}).Draw(t, "between") {
			case "text":
				add(text(id+"_between", "", 0))
			case "command":
				add(queueMessage{id: id + "_between", parent: forward.id, kind: "text", text: "/help"})
			case "restart":
				p.steps = append(p.steps, queueStep{send: -1, restart: true})
			}
			add(second)
		case "again":
			if len(p.messages) > 0 {
				p.steps = append(p.steps, queueStep{send: rapid.IntRange(0, len(p.messages)-1).Draw(t, "again")})
			}
		case "pass":
			pass(80)
		case "restart":
			p.steps = append(p.steps, queueStep{send: -1, restart: true})
		}
	}
	p.hubFaults = rapid.SliceOfN(rapid.SampledFrom([]int{faultNone, faultNone, faultRefused, faultLost, faultHung}), 0, 8).Draw(t, "hub faults")
	p.saveFaults = rapid.SliceOfN(rapid.SampledFrom([]int{faultNone, faultNone, faultRefused, faultLost}), 0, 8).Draw(t, "save faults")
	return p
}

// run plays the plan, lets every fault pass, and returns the promises the queue broke.
func (p queuePlan) run(t *testing.T) (broken []string) {
	fail := func(format string, args ...any) { broken = append(broken, fmt.Sprintf(format, args...)) }
	w := newQueueWorld(t)
	w.platform.delay, w.platform.refusals = p.delay, maps.Clone(p.refusals)
	w.hub.faults.set(p.hubFaults...)
	w.records.faults.set(p.saveFaults...)
	clock, arrived, acked := 0, map[string]int{}, map[string]int{}
	send := func(m queueMessage) {
		clock++
		if arrived[m.id] == 0 {
			arrived[m.id] = clock
		}
		ok := w.send(m.event())
		clock++
		if ok && acked[m.id] == 0 {
			acked[m.id] = clock
		}
	}
	for _, step := range p.steps {
		switch {
		case step.restart:
			w.restart()
		case step.send >= 0:
			send(p.messages[step.send])
		default:
			time.Sleep(step.pass) // sleep-ok: the clock is synctest's
		}
	}
	w.hub.faults.set()
	w.records.faults.set()
	for _, m := range p.messages {
		if acked[m.id] == 0 {
			send(m) // the platform keeps trying
		}
		if acked[m.id] == 0 {
			fail("%s is refused without any fault", m.id)
		}
	}
	for range 2 { // the second run clears records whose store looked failed and that nobody sent again
		time.Sleep(time.Hour) // sleep-ok: the clock is synctest's
		w.restart()
	}
	synctest.Wait()
	w.stop()

	accepted, got := w.hub.ids(), w.hub.messages()
	carries := func(a wire.ChannelMessage, forward string) bool {
		return a.ReplyTo == forward && strings.Contains(a.Forward, "history of "+forward+";")
	}
	for i, m := range p.messages {
		at := slices.Index(accepted, m.id)
		if at < 0 {
			carried := slices.ContainsFunc(got, func(a wire.ChannelMessage) bool { return carries(a, m.id) })
			if m.kind != "forward" || !carried {
				fail("%s (%s) was acknowledged and lost", m.id, m.kind)
			}
			continue
		}
		if got[at].Text != m.text || m.kind == "image" && len(got[at].Images) != 1 {
			fail("%s went in changed: %+v", m.id, got[at])
		}
		for _, later := range p.messages[i+1:] {
			other := slices.Index(accepted, later.id)
			if later.lane != m.lane || acked[m.id] > arrived[later.id] || other < 0 || other > at {
				continue
			}
			// A crash that hides both the hub's answer and a store's outcome can send a forward again after the note
			// that already brought its history. Nothing else may come after a later message.
			if !carries(got[other], m.id) {
				fail("%s overtook %s", later.id, m.id)
			}
		}
	}
	for call, n := range w.hub.answered {
		if n > 1 {
			fail("delivered %d times (run, id): %s", n, call)
		}
	}
	if n := w.records.waiting(); n != 0 || len(w.s.inbound.lanes) != 0 || len(w.s.inbound.queued) != 0 {
		fail("left behind: %d records, %d lanes, %d ids", n, len(w.s.inbound.lanes), len(w.s.inbound.queued))
	}
	return broken
}

// TestRapidInboundQueue: whatever the order of messages, redeliveries, faults and restarts, every acknowledged message
// goes in once and in its lane's order, and a forward is withheld only when its note brought the history.
func TestRapidInboundQueue(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		plan := drawQueuePlan(rt)
		var broken []string // rapid's own failure must not be raised inside the bubble
		synctest.Test(t, func(t *testing.T) { broken = plan.run(t) })
		if len(broken) > 0 {
			rt.Fatalf("%s\nplan: %+v", strings.Join(broken, "\n"), plan)
		}
	})
}
