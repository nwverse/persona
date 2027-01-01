package local

import (
	"errors"
	"fmt"
	"sync"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// The typed input bridge between the screen-share module's WebRTC DataChannel and a preview tab's existing
// single-threaded event loop. Validated events from the module are mapped onto the same previewIn schema the web
// stream uses and posted as tabItem{in: ...}, so mouseSequence assignment, selectActivating deferral,
// noteUserInput echo suppression and the local/remote navigation policy (allowedTop and remoteTopError) are all
// reused without a second input path or policy bypass. Active tabs are registered by (session, tab); when a tab
// closes, the bridge invokes every bound peer close hook so no WebRTC peer outlives its tab.

const defaultPreviewTabID nodeproto.PreviewTabID = "tab-1"

var errPreviewTabNotFound = errors.New("preview tab is not active")

type previewTabKey struct {
	session nodeproto.PreviewSessionID
	tab     nodeproto.PreviewTabID
}

type previewTabBinding struct {
	tab     *previewTab
	closers map[uint64]func()
	next    uint64
}

type previewInputBridge struct {
	mu   sync.Mutex
	tabs map[previewTabKey]*previewTabBinding
	// videoSinks maps each active tab to the frame sinks bound by WebRTC video tracks (preview_video.go).
	videoSinks map[previewTabKey]map[uint64]func(nodeproto.PreviewVideoFrame)
	nextVideo  uint64
}

func newPreviewInputBridge() *previewInputBridge {
	return &previewInputBridge{
		tabs:       map[previewTabKey]*previewTabBinding{},
		videoSinks: map[previewTabKey]map[uint64]func(nodeproto.PreviewVideoFrame){},
	}
}

func (b *previewInputBridge) registerPreviewTab(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, t *previewTab) error {
	if session == "" || tab == "" || t == nil {
		return errors.New("preview tab registration needs session, tab and tab handle")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	key := previewTabKey{session: session, tab: tab}
	if _, exists := b.tabs[key]; exists {
		return fmt.Errorf("preview tab %s/%s is already registered", session, tab)
	}
	b.tabs[key] = &previewTabBinding{tab: t, closers: map[uint64]func(){}}
	return nil
}

// unregisterPreviewTab removes the tab and closes every WebRTC peer bound to it. Closers run after the lock is
// released so a peer Close that releases its binding cannot deadlock against this unregister.
func (b *previewInputBridge) unregisterPreviewTab(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, t *previewTab) {
	key := previewTabKey{session: session, tab: tab}
	b.mu.Lock()
	binding := b.tabs[key]
	if binding == nil || (t != nil && binding.tab != t) {
		b.mu.Unlock()
		return
	}
	delete(b.tabs, key)
	delete(b.videoSinks, key)
	closers := make([]func(), 0, len(binding.closers))
	for _, closer := range binding.closers {
		closers = append(closers, closer)
	}
	b.mu.Unlock()
	for _, closer := range closers {
		closer()
	}
}

// DeliverPreviewInput implements screenport.PreviewInputBridge.
func (b *previewInputBridge) DeliverPreviewInput(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, ev nodeproto.PreviewInputEvent) error {
	b.mu.Lock()
	binding := b.tabs[previewTabKey{session: session, tab: tab}]
	b.mu.Unlock()
	if binding == nil {
		return errPreviewTabNotFound
	}
	t := binding.tab
	switch ev.Kind {
	case "degrade", "heartbeat":
		// Transport-level control events are validated by the module; they do not emit page input. The tab must
		// still be active so an event for a closed tab fails closed above.
		return nil
	}
	in, err := previewInFromEvent(ev)
	if err != nil {
		return err
	}
	if in.T == "mouse" {
		in.mouseSequence = t.mouseSequence.Add(1)
	}
	t.post(tabItem{in: in})
	return nil
}

// BindPreviewRTCPeer implements screenport.PreviewInputBridge.
func (b *previewInputBridge) BindPreviewRTCPeer(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, close func()) (release func(), err error) {
	if close == nil {
		return nil, errors.New("preview RTC peer needs a close hook")
	}
	key := previewTabKey{session: session, tab: tab}
	b.mu.Lock()
	binding := b.tabs[key]
	if binding == nil {
		b.mu.Unlock()
		return nil, errPreviewTabNotFound
	}
	binding.next++
	id := binding.next
	binding.closers[id] = close
	b.mu.Unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			b.mu.Lock()
			if current := b.tabs[key]; current == binding {
				delete(current.closers, id)
			}
			b.mu.Unlock()
		})
	}
	return release, nil
}

// HasPreviewTab implements screenport.PreviewInputBridge.
func (b *previewInputBridge) HasPreviewTab(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tabs[previewTabKey{session: session, tab: tab}] != nil
}

// previewInFromEvent maps one validated DataChannel event to the preview tab's existing input schema. resize maps
// to the tab's size event; every other input/control event keeps its exact previewIn shape.
func previewInFromEvent(ev nodeproto.PreviewInputEvent) (*previewIn, error) {
	in := &previewIn{
		T: string(ev.Kind), Type: string(ev.Type), X: ev.X, Y: ev.Y, Button: ev.Button, Buttons: ev.Buttons,
		Clicks: ev.Clicks, Mods: ev.Mods, DX: ev.DX, DY: ev.DY, Key: ev.Key, Code: ev.Code,
		KeyCode: ev.KeyCode, Location: ev.Location, Repeat: ev.Repeat, Text: ev.Text, URL: ev.URL,
		W: ev.W, H: ev.H, DPR: ev.DPR, Mobile: ev.Mobile, Seq: ev.Seq, ID: ev.ID, Full: ev.Full,
		On: ev.On, Accept: ev.Accept, Name: ev.Name, Select: ev.Select, PNG: ev.PNG,
	}
	if ev.Index != nil {
		index := *ev.Index
		in.Index = &index
	}
	switch ev.Kind {
	case "mouse", "wheel", "key", "text", "cmd", "nav", "reload", "back", "forward",
		"select_choose", "select_close", "dialog":
		return in, nil
	case "resize":
		in.T = "size"
		return in, nil
	}
	return nil, fmt.Errorf("unsupported preview input event %q", ev.Kind)
}

// normalizePreviewTab applies the first-tab default and validates the tab with the same contract as
// preview.rtc.signal. The returned error is static and never echoes the caller's value.
func normalizePreviewTab(tab string) (nodeproto.PreviewTabID, error) {
	if tab == "" {
		tab = string(defaultPreviewTabID)
	}
	id := nodeproto.PreviewTabID(tab)
	if err := id.Validate(); err != nil {
		return "", errors.New("preview.open: invalid tab")
	}
	return id, nil
}

// bindPreviewTab registers t with this Host's bridge under (session, tab) and returns the effective tab id. An
// empty tab id binds to the first-tab default so a viewer that has not yet sent a tab label still has one binding.
func (h *Host) bindPreviewTab(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, t *previewTab) (nodeproto.PreviewTabID, error) {
	effective, err := normalizePreviewTab(string(tab))
	if err != nil {
		return "", err
	}
	tab = effective
	t.bridge = h.bridge
	t.streamID = session
	t.tabID = tab
	if h.bridge == nil {
		return tab, nil
	}
	if err := h.bridge.registerPreviewTab(session, tab, t); err != nil {
		return "", err
	}
	return tab, nil
}

func (t *previewTab) stopInputBridge() {
	if t.bridge != nil {
		t.bridge.unregisterPreviewTab(t.streamID, t.tabID, t)
	}
}

// inputBridge returns the shared preview tab bridge, creating the Hosts state on first use.
func (h *Hosts) inputBridge() *previewInputBridge {
	h.init()
	return h.bridge
}

// DeliverPreviewInput posts one validated DataChannel event onto the active tab's existing event loop. Together
// with BindPreviewRTCPeer and HasPreviewTab, Hosts satisfies the node's PreviewInputBridge port structurally, so
// this execution package never imports internal/node/screenport and the node core injects the implementation through
// its host adapter.
func (h *Hosts) DeliverPreviewInput(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, ev nodeproto.PreviewInputEvent) error {
	return h.inputBridge().DeliverPreviewInput(session, tab, ev)
}

// BindPreviewRTCPeer registers one WebRTC peer's close hook for the tab.
func (h *Hosts) BindPreviewRTCPeer(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID, close func()) (func(), error) {
	return h.inputBridge().BindPreviewRTCPeer(session, tab, close)
}

// HasPreviewTab reports whether (session, tab) is an active preview tab.
func (h *Hosts) HasPreviewTab(session nodeproto.PreviewSessionID, tab nodeproto.PreviewTabID) bool {
	return h.inputBridge().HasPreviewTab(session, tab)
}
