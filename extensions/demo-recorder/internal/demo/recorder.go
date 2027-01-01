package demo

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	neturl "net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	_ "embed"
)

//go:embed page.js
var pageJS string

const (
	fps       = 30
	world     = "demo-recorder"
	moveTime  = 0.6
	encodeURL = "https://encoder.invalid/"
)

type move struct {
	T  float64 `json:"t"`
	D  float64 `json:"d"`
	X0 float64 `json:"x0"`
	Y0 float64 `json:"y0"`
	X1 float64 `json:"x1"`
	Y1 float64 `json:"y1"`
}

type click struct {
	T  float64 `json:"t"`
	X  float64 `json:"x"`
	Y  float64 `json:"y"`
	D  float64 `json:"d,omitempty"`  // a drag: how long
	DY float64 `json:"dy,omitempty"` // and how far down
}

type keyHint struct {
	T      float64  `json:"t"`
	D      float64  `json:"d"`
	Labels []string `json:"labels"`
}

type caption struct {
	T    float64 `json:"t"`
	N    int     `json:"n"`
	Text string  `json:"text"`
}

// StepResult is one step as it was recorded.
type StepResult struct {
	N       int     `json:"n"`
	Kind    string  `json:"kind"`
	Action  string  `json:"action"`
	Caption string  `json:"caption"`
	Start   float64 `json:"start"`
	End     float64 `json:"end"`
}

type frameRef struct {
	n    int // video frame it first shows in
	file string
}

type recorder struct {
	ctx  context.Context
	s    *Script
	b    *browser
	pol  *policy
	base string // address of the served directory

	// Set while the browser is being prepared, when its events already arrive: written under mu, and read under it by
	// whatever handles events.
	page, enc string // sessions
	pageID    string
	mainFrame string

	mu       sync.Mutex
	sessions map[string]string // target id to session
	attached chan struct{}
	armed    bool
	worlds   map[string]int // frame id to the isolated world's context id
	loading  bool
	document string // request id of the main document
	fault    error
	faulted  chan struct{}

	latest    []byte
	latestAt  float64
	recording bool
	t0        float64
	frames    []frameRef
	step      int
	text      screenText
	opaque    bool
	gap       bool   // some step ended with such a reading
	missed    bool   // the last full reading skipped components that were gone before it got to them
	recent    string // the text read last, for a picture kept after a failure

	x, y     float64
	moves    []move
	clicks   []click
	keys     []keyHint
	captions []caption
	results  []StepResult
	end      float64
}

func newRecorder(ctx context.Context, s *Script) *recorder {
	return &recorder{ctx: ctx, s: s, pol: newPolicy(s), sessions: map[string]string{}, attached: make(chan struct{}, 64),
		worlds: map[string]int{}, faulted: make(chan struct{}), step: 1,
		x: float64(s.Width) / 2, y: float64(s.Height) * .6, moves: []move{}, clicks: []click{}, keys: []keyHint{}}
}

func epoch() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func (r *recorder) now() float64 { return epoch() - r.t0 }

// setFault stops the recording: the first cause wins, because later ones usually follow from it.
func (r *recorder) setFault(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fault == nil && r.armed {
		r.fault = err
		close(r.faulted)
	}
}

func (r *recorder) faultErr() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fault
}

func (r *recorder) onEvent(e event) {
	switch e.Method {
	case "Target.attachedToTarget":
		r.onAttached(e)
		return
	case "Fetch.requestPaused":
		r.onRequest(e)
		return
	}
	r.mu.Lock()
	page, mainFrame := r.page, r.mainFrame
	r.mu.Unlock()
	if e.Session == "" || e.Session != page {
		return
	}
	var p struct {
		Data     string `json:"data"`
		Session  int    `json:"sessionId"`
		Metadata struct {
			Timestamp float64 `json:"timestamp"`
		} `json:"metadata"`
		FrameID string `json:"frameId"`
		Frame   struct {
			ID          string `json:"id"`
			Parent      string `json:"parentId"`
			URL         string `json:"url"`
			Unreachable string `json:"unreachableUrl"`
		} `json:"frame"`
		Context struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
			Aux  struct {
				FrameID string `json:"frameId"`
			} `json:"auxData"`
		} `json:"context"`
		ContextID int    `json:"executionContextId"`
		Type      string `json:"type"`
		RequestID string `json:"requestId"`
		ErrorText string `json:"errorText"`
		Response  struct {
			Status int    `json:"status"`
			URL    string `json:"url"`
		} `json:"response"`
		Message string `json:"message"`
	}
	if json.Unmarshal(e.Params, &p) != nil {
		return
	}
	switch e.Method {
	case "Page.screencastFrame":
		r.b.post(page, "Page.screencastFrameAck", map[string]any{"sessionId": p.Session})
		if raw, err := base64.StdEncoding.DecodeString(p.Data); err == nil {
			r.onFrame(raw, p.Metadata.Timestamp)
		}
	case "Runtime.executionContextCreated":
		if p.Context.Name == world {
			r.mu.Lock()
			r.worlds[p.Context.Aux.FrameID] = p.Context.ID
			r.mu.Unlock()
		}
	case "Runtime.executionContextDestroyed":
		r.mu.Lock()
		for f, id := range r.worlds {
			if id == p.ContextID {
				delete(r.worlds, f)
			}
		}
		r.mu.Unlock()
	case "Runtime.executionContextsCleared":
		r.mu.Lock()
		clear(r.worlds)
		r.mu.Unlock()
	case "Page.frameStartedLoading", "Page.frameStoppedLoading":
		if p.FrameID == mainFrame {
			r.mu.Lock()
			r.loading = e.Method == "Page.frameStartedLoading"
			r.mu.Unlock()
		}
	case "Page.frameNavigated":
		switch {
		case p.Frame.Unreachable != "" && p.Frame.Parent == "":
			r.setFault(fail(exitStep, "page_unreachable", "网页打不开：%s", showURL(p.Frame.Unreachable)))
		case p.Frame.Unreachable == "" && !r.pol.allowed(p.Frame.URL):
			r.setFault(blocked(p.Frame.URL))
		}
	case "Page.javascriptDialogOpening":
		r.b.post(page, "Page.handleJavaScriptDialog", map[string]any{"accept": p.Type == "beforeunload"})
		if p.Type != "beforeunload" {
			r.setFault(fail(exitStep, "dialog", "网页弹出了系统对话框，录不进画面：%s", quote(p.Message, 60)))
		}
	case "Network.requestWillBeSent":
		if p.Type == "Document" && p.FrameID == mainFrame {
			r.mu.Lock()
			r.document = p.RequestID
			r.mu.Unlock()
		}
	case "Network.responseReceived":
		if p.Type == "Document" && p.FrameID == mainFrame && p.Response.Status >= 400 {
			r.setFault(fail(exitStep, "http_status", "网页返回错误 %d：%s", p.Response.Status, showURL(p.Response.URL)))
		}
	case "Network.loadingFailed":
		r.mu.Lock()
		main := p.RequestID == r.document
		r.mu.Unlock()
		if main && p.ErrorText != "net::ERR_ABORTED" && p.ErrorText != "net::ERR_BLOCKED_BY_CLIENT" {
			r.setFault(netFailure(p.ErrorText, ""))
		}
	case "Inspector.targetCrashed":
		r.setFault(fail(exitStep, "page_crashed", "网页崩溃了").hint("看看内存够不够，关掉别的程序再录"))
	}
}

func (r *recorder) onAttached(e event) {
	var p struct {
		Session string `json:"sessionId"`
		Info    struct {
			ID   string `json:"targetId"`
			Type string `json:"type"`
			URL  string `json:"url"`
		} `json:"targetInfo"`
	}
	if json.Unmarshal(e.Params, &p) != nil {
		return
	}
	r.mu.Lock()
	armed := r.armed
	r.sessions[p.Info.ID] = p.Session
	r.mu.Unlock()
	switch {
	case armed && p.Info.Type == "page":
		// It is still paused, so nothing was requested from it.
		r.setFault(fail(exitStep, "new_window", "网页打开了新标签页或新窗口，录不进画面").
			hint("在脚本里直接 open 那个地址"))
		r.b.post("", "Target.closeTarget", map[string]any{"targetId": p.Info.ID})
		return
	case armed && p.Info.Type == "iframe":
		r.setFault(fail(exitStep, "frame_unchecked", "网页里有一块没法检查的内嵌页：%s", showURL(p.Info.URL)))
		return
	}
	r.b.post(p.Session, "Runtime.runIfWaitingForDebugger", nil)
	select {
	case r.attached <- struct{}{}:
	default:
	}
}

func (r *recorder) onRequest(e event) {
	var p struct {
		ID      string `json:"requestId"`
		Request struct {
			URL string `json:"url"`
		} `json:"request"`
	}
	if json.Unmarshal(e.Params, &p) != nil {
		return
	}
	r.mu.Lock()
	enc := r.enc
	r.mu.Unlock()
	if e.Session == enc {
		r.b.post(e.Session, "Fetch.fulfillRequest", map[string]any{"requestId": p.ID, "responseCode": 200,
			"responseHeaders": []map[string]string{{"name": "Content-Type", "value": "text/html; charset=utf-8"}},
			"body":            base64.StdEncoding.EncodeToString([]byte("<!doctype html><title>encoder</title>"))})
		return
	}
	if r.pol.allowed(p.Request.URL) {
		r.b.post(e.Session, "Fetch.continueRequest", map[string]any{"requestId": p.ID})
		return
	}
	r.setFault(blocked(p.Request.URL))
	r.b.post(e.Session, "Fetch.failRequest", map[string]any{"requestId": p.ID, "errorReason": "BlockedByClient"})
}

func blocked(url string) error {
	if u, err := neturl.Parse(url); err == nil && isLoopback(u.Hostname()) {
		return fail(exitStep, "local_not_allowed", "网页要打开这台电脑上的地址，脚本里没有写明：%s", showURL(url)).
			hint("脚本里有外部网站时，本机地址也要写明。确实要录它，就把 %s 加进 allow", address(u.Host))
	}
	return fail(exitStep, "site_not_allowed", "网页要跳到脚本里没写明的网站：%s", showURL(url)).
		hint("确实要录它，就把域名加进脚本的 allow")
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func netFailure(text, url string) error {
	name := strings.TrimPrefix(text, "net::")
	where := address("")
	if url != "" {
		where = "：" + showURL(url)
	}
	switch name {
	case "ERR_INTERNET_DISCONNECTED", "ERR_NAME_NOT_RESOLVED", "ERR_NETWORK_CHANGED", "ERR_ADDRESS_UNREACHABLE",
		"ERR_PROXY_CONNECTION_FAILED", "ERR_NETWORK_ACCESS_DENIED":
		return fail(exitStep, "offline", "连不上网站%s（%s）", where, name).hint("看看这台电脑是不是断网了，或者域名写错了")
	case "ERR_CONNECTION_REFUSED":
		return fail(exitStep, "page_unreachable", "网页打不开，那个地址没有服务在运行%s", where).hint("先把要录的网站跑起来")
	case "ERR_TIMED_OUT", "ERR_CONNECTION_TIMED_OUT":
		return fail(exitStep, "timeout", "网页太久没有响应%s", where)
	}
	return fail(exitStep, "page_unreachable", "网页打不开%s（%s）", where, name)
}

func (r *recorder) onFrame(raw []byte, at float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.latest, r.latestAt = raw, at
	if r.recording {
		if err := r.keepFrame(raw, max(0, int((at-r.t0)*fps+.5))); err != nil && r.fault == nil {
			r.fault = err
			close(r.faulted)
		}
	}
}

func (r *recorder) keepFrame(raw []byte, n int) error {
	if len(r.frames) > 0 && r.frames[len(r.frames)-1].n >= n {
		n = r.frames[len(r.frames)-1].n
		r.frames = r.frames[:len(r.frames)-1]
	}
	file := filepath.Join(r.b.dir, fmt.Sprintf("frame-%06d.jpg", n))
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		return fail(exitEnv, "disk", "存画面失败，磁盘可能满了：%v", err)
	}
	r.frames = append(r.frames, frameRef{n, file})
	return nil
}

// open starts a page with its own session, after the browser reports it attached.
func (r *recorder) newPage() (id, session string, err error) {
	var t struct {
		ID string `json:"targetId"`
	}
	if err := r.b.call(r.ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &t); err != nil {
		return "", "", err
	}
	timeout := time.After(15 * time.Second)
	for {
		r.mu.Lock()
		session = r.sessions[t.ID]
		r.mu.Unlock()
		if session != "" {
			return t.ID, session, nil
		}
		select {
		case <-r.attached:
		case <-timeout:
			return "", "", errors.New("浏览器没有打开新页面")
		case <-r.ctx.Done():
			return "", "", r.ctx.Err()
		}
	}
}

// prepare opens the encoder's page and the page to record, and turns on the address check before anything loads.
func (r *recorder) prepare() error {
	b := r.b
	if err := b.call(r.ctx, "", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil); err != nil {
		return err
	}
	_, enc, err := r.newPage()
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.enc = enc
	r.mu.Unlock()
	if err := b.call(r.ctx, enc, "Fetch.enable", map[string]any{"patterns": []any{map[string]string{"urlPattern": "*"}}}, nil); err != nil {
		return err
	}
	if err := b.call(r.ctx, enc, "Page.navigate", map[string]any{"url": encodeURL}, nil); err != nil {
		return err
	}
	return nil
}

func (r *recorder) preparePage() error {
	id, page, err := r.newPage()
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.pageID, r.page = id, page
	r.mu.Unlock()
	locale := map[string]string{"zh": "zh-CN", "en": "en-US", "ja": "ja-JP"}[r.s.Lang]
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID string `json:"id"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err := r.b.call(r.ctx, page, "Page.getFrameTree", nil, &tree); err != nil {
		return err
	}
	r.mu.Lock()
	r.mainFrame = tree.FrameTree.Frame.ID
	r.mu.Unlock()
	type command struct {
		method string
		params any
	}
	commands := []command{
		{"Fetch.enable", map[string]any{"patterns": []any{map[string]string{"resourceType": "Document"}}}},
		{"Network.enable", nil},
		{"Page.enable", nil},
		{"Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": pageJS, "worldName": world}},
		{"Runtime.enable", nil},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": r.s.Width, "height": r.s.Height, "deviceScaleFactor": 0, "mobile": r.s.Phone}},
		{"Emulation.setEmulatedMedia", map[string]any{"features": []any{map[string]string{"name": "prefers-color-scheme", "value": r.s.Theme}}}},
		{"Emulation.setLocaleOverride", map[string]any{"locale": locale}},
		{"Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}},
		{"Network.setExtraHTTPHeaders", map[string]any{"headers": map[string]string{"Accept-Language": locale}}},
		{"Page.startScreencast", map[string]any{"format": "jpeg", "quality": 92, "maxWidth": 4096, "maxHeight": 4096, "everyNthFrame": 1}},
	}
	if r.s.Phone {
		// The user agent names the browser that is really running, as it would on an Android phone.
		major, _, _ := strings.Cut(strings.TrimLeft(r.b.version, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ/"), ".")
		brands := []map[string]string{{"brand": "Chromium", "version": major}}
		commands = append([]command{
			{"Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true, "maxTouchPoints": 5}},
			{"Emulation.setUserAgentOverride", map[string]any{
				"userAgent":      "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + major + ".0.0.0 Mobile Safari/537.36",
				"acceptLanguage": locale, "platform": "Linux armv8l",
				"userAgentMetadata": map[string]any{"brands": brands, "platform": "Android", "platformVersion": "10", "architecture": "", "model": "K", "mobile": true}}},
		}, commands...)
	}
	for _, c := range commands {
		if err := r.b.call(r.ctx, page, c.method, c.params, nil); err != nil {
			return err
		}
	}
	if err := r.b.call(r.ctx, "", "Browser.setDownloadBehavior", map[string]any{"behavior": "deny"}, nil); err != nil {
		return err
	}
	r.mu.Lock()
	r.armed = true
	r.mu.Unlock()
	return nil
}

var errNoWorld = errors.New("page is changing")

// js calls a function in the main frame's isolated world.
func (r *recorder) js(out any, fn string, args ...any) error {
	r.mu.Lock()
	id := r.worlds[r.mainFrame]
	r.mu.Unlock()
	if id == 0 {
		return errNoWorld
	}
	return r.b.eval(r.ctx, r.page, id, out, fn, args...)
}

// sleep waits until video time t, or until something goes wrong.
func (r *recorder) sleep(t float64) error {
	timer := time.NewTimer(time.Duration((t - r.now()) * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-timer.C:
		return r.faultErr()
	case <-r.faulted:
		return r.faultErr()
	case <-r.b.closed:
		return fail(exitStep, "browser_gone", "浏览器中途退出了").hint("多半是内存不够，关掉别的程序再录")
	case <-r.ctx.Done():
		return r.ctx.Err()
	}
}

func (r *recorder) pause(d float64) error { return r.sleep(r.now() + d) }

// sample reads the text on screen in every frame of the page. A full one also reads text from style sheets and from
// closed components.
func (r *recorder) sample(ctx context.Context, full bool) error {
	r.mu.Lock()
	step := r.step
	ids := map[string]int{}
	for f, id := range r.worlds {
		ids[f] = id
	}
	r.mu.Unlock()
	if ids[r.mainFrame] == 0 {
		return errNoWorld
	}
	if full {
		if err := r.adoptClosed(ctx, ids); err != nil {
			return err
		}
	}
	all := ""
	for f, id := range ids {
		var t struct {
			Text   string `json:"text"`
			Opaque int    `json:"opaque"`
		}
		if err := r.b.eval(ctx, r.page, id, &t, "f => __dr.text(f)", full); err != nil {
			if f == r.mainFrame {
				return err
			}
			continue
		}
		r.mu.Lock()
		r.text.add(t.Text, step)
		r.opaque = r.opaque || t.Opaque > 0
		r.mu.Unlock()
		all += t.Text + "\n"
	}
	r.mu.Lock()
	r.recent = all
	r.mu.Unlock()
	return nil
}

type domNode struct {
	Backend  int       `json:"backendNodeId"`
	FrameID  string    `json:"frameId"`
	Kind     string    `json:"shadowRootType"`
	Children []domNode `json:"children"`
	Shadows  []domNode `json:"shadowRoots"`
	Document *domNode  `json:"contentDocument"`
}

// adoptClosed hands closed shadow roots to the page script, which cannot find them by itself: their text is as visible
// as any other. A page may replace its components at any time; one that is gone by now is skipped and noted.
func (r *recorder) adoptClosed(ctx context.Context, worlds map[string]int) error {
	var doc struct {
		Root domNode `json:"root"`
	}
	if err := r.b.call(ctx, r.page, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true}, &doc); err != nil {
		return err
	}
	missed := false
	gone := func(err error) bool { // the browser answered, and its answer is that there is no such node
		var p *protocolError
		return errors.As(err, &p)
	}
	var walk func(n *domNode, frame string) error
	walk = func(n *domNode, frame string) error {
		if n.Kind == "closed" && worlds[frame] != 0 {
			var o struct {
				Object struct {
					ID string `json:"objectId"`
				} `json:"object"`
			}
			if err := r.b.call(ctx, r.page, "DOM.resolveNode", map[string]any{"backendNodeId": n.Backend, "executionContextId": worlds[frame]}, &o); gone(err) {
				missed = true
				return nil
			} else if err != nil {
				return err
			}
			if err := r.b.call(ctx, r.page, "Runtime.callFunctionOn", map[string]any{"objectId": o.Object.ID,
				"functionDeclaration": "function () { __dr.adopt(this); }"}, nil); gone(err) {
				missed = true
				return nil
			} else if err != nil {
				return err
			}
		}
		if n.Document != nil {
			if err := walk(n.Document, n.FrameID); err != nil {
				return err
			}
		}
		for _, list := range [][]domNode{n.Shadows, n.Children} {
			for i := range list {
				if err := walk(&list[i], frame); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(&doc.Root, r.mainFrame); err != nil {
		return err
	}
	r.mu.Lock()
	r.missed = missed
	r.mu.Unlock()
	return nil
}

// lastPicture is what a failed recording shows, with what the scan says about it. scanned is false when the page no
// longer answers or not all of it could be read, so that silence is not taken for a clean picture.
func (r *recorder) lastPicture() (jpeg []byte, findings []Finding, scanned bool) {
	r.mu.Lock()
	jpeg, step := r.latest, r.step
	before := r.recent
	r.mu.Unlock()
	if jpeg == nil {
		jpeg = r.screenshot()
	}
	ctx, cancel := context.WithTimeout(r.ctx, 3*time.Second)
	defer cancel()
	err := r.sample(ctx, true)
	// The picture may be older than the page is now, so both texts count.
	var text screenText
	text.add(before, step)
	if err == nil {
		r.mu.Lock()
		text.add(r.recent, step)
		scanned = !r.missed
		r.mu.Unlock()
	}
	return jpeg, text.findings(), scanned
}

func (r *recorder) isLoading() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.loading }

// run performs every step. The video starts when the first page is ready, not while it is still blank.
func (r *recorder) run() error {
	// The reader is waited for: what it collected is used as soon as the steps are over.
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	defer func() { cancel(); <-done }()
	go func() {
		defer close(done)
		t := time.NewTicker(400 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				r.sample(ctx, false)
			}
		}
	}()
	for i := range r.s.Steps {
		st := &r.s.Steps[i]
		r.mu.Lock()
		r.step = i + 1
		r.mu.Unlock()
		if err := r.runStep(i, st); err != nil {
			if r.ctx.Err() != nil {
				return r.ctx.Err()
			}
			if f := r.faultErr(); f != nil {
				err = f
			}
			return atStep(err, i+1)
		}
	}
	return nil
}

func (r *recorder) runStep(i int, st *Step) error {
	if i == 0 {
		r.t0 = epoch()
		if err := r.open(st); err != nil {
			return err
		}
		if err := r.pause(.3); err != nil {
			return err
		}
		r.mu.Lock()
		r.t0, r.recording = epoch(), true
		var err error
		if r.latest == nil {
			err = fail(exitStep, "no_picture", "浏览器没有给出画面")
		} else {
			err = r.keepFrame(r.latest, 0)
		}
		r.mu.Unlock()
		if err != nil {
			return err
		}
	}
	start := r.end
	r.captions = append(r.captions, caption{start, i + 1, st.Caption})
	if i > 0 {
		if err := r.act(st); err != nil {
			return err
		}
	}
	end := start + st.Planned()
	if err := r.sleep(end); err != nil {
		return err
	}
	// A page that is still loading would leave the next step on the old one.
	if r.isLoading() {
		if err := r.ready(st.Timeout); err != nil {
			return err
		}
	}
	if err := r.readScreen(); err != nil {
		return err
	}
	if now := r.now(); now > end+.3 {
		end = now
	}
	r.end = end
	r.results = append(r.results, StepResult{i + 1, st.Kind, st.Describe(), redact(st.Caption), round2(start), round2(end)})
	return r.faultErr()
}

func round2(f float64) float64 { return float64(int(f*100+.5)) / 100 }

// screenshot shows what there is when a recording stopped before its first frame.
func (r *recorder) screenshot() []byte {
	ctx, cancel := context.WithTimeout(r.ctx, 3*time.Second)
	defer cancel()
	var p struct {
		Data []byte `json:"data"`
	}
	r.b.call(ctx, r.page, "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 85}, &p)
	return p.Data
}

// readScreen makes sure every step was scanned at least once: a video nobody could scan is not handed over.
func (r *recorder) readScreen() error {
	var err error
	for try := range 10 {
		if err = r.sample(r.ctx, true); err == nil {
			r.mu.Lock()
			missed := r.missed
			// A few tries usually find the page at rest. If not, the report says that the scan has a gap.
			if missed && try >= 2 {
				r.gap = true
			}
			r.mu.Unlock()
			if !missed || try >= 2 {
				return nil
			}
		}
		if err := r.pause(.2); err != nil {
			return err
		}
	}
	return fail(exitStep, "scan_failed", "读不到画面里的文字，没法检查有没有泄露：%v", err)
}

func (r *recorder) act(st *Step) error {
	if err := r.pause(.25); err != nil {
		return err
	}
	switch st.Kind {
	case "open":
		return r.open(st)
	case "click":
		return r.click(st, st.Target)
	case "type":
		return r.typeText(st)
	case "press":
		return r.press(st)
	case "scroll":
		return r.scroll(st)
	case "wait":
		return r.waitFor(st)
	}
	return nil
}

func (r *recorder) open(st *Step) error {
	url := st.Target
	if strings.HasPrefix(url, "/") {
		url = r.base + url
	}
	ctx, cancel := context.WithTimeout(r.ctx, time.Duration(st.Timeout*float64(time.Second)))
	defer cancel()
	var nav struct {
		Error string `json:"errorText"`
	}
	if err := r.b.call(ctx, r.page, "Page.navigate", map[string]any{"url": url}, &nav); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fail(exitStep, "timeout", "等了 %g 秒，网页还没有响应：%s", st.Timeout, showURL(url))
		}
		return err
	}
	if f := r.faultErr(); f != nil {
		var ff *Failure
		if !errors.As(f, &ff) || ff.Code != "page_unreachable" && ff.Code != "offline" {
			return f
		}
	}
	if nav.Error != "" {
		err := netFailure(nav.Error, url)
		r.mu.Lock() // the address makes a better message than the one the network event left
		if r.fault != nil {
			r.fault = err
		}
		r.mu.Unlock()
		return err
	}
	return r.ready(st.Timeout)
}

func (r *recorder) ready(timeout float64) error {
	for deadline := r.now() + timeout; ; {
		ok := false
		if !r.isLoading() && r.js(&ok, "() => __dr.ready()") == nil && ok {
			return r.faultErr()
		}
		if r.now() > deadline {
			return fail(exitStep, "timeout", "等了 %g 秒，网页还没有加载完", timeout)
		}
		if err := r.pause(.05); err != nil {
			return err
		}
	}
}

type found struct {
	State    string  `json:"state"`
	Count    int     `json:"count"`
	By       string  `json:"by"`
	Left     float64 `json:"left"`
	Top      float64 `json:"top"`
	X        float64 `json:"x"` // where input goes
	Y        float64 `json:"y"`
	SeenX    float64 `json:"seenX"` // where that is in the picture: a phone may show a wide page smaller
	SeenY    float64 `json:"seenY"`
	Off      bool    `json:"off"`
	Disabled bool    `json:"disabled"`
	Under    bool    `json:"under"`  // covered by a bar that does not scroll with the page
	Partly   bool    `json:"partly"` // the same for its upper or lower edge
}

// locate waits for exactly one visible element that stands still inside the window; to be clicked it must also be
// enabled and not covered.
func (r *recorder) locate(st *Step, sel string, clickable bool) (found, error) {
	var f, prev found
	deadline, shown := r.now()+st.Timeout, -10.0
	still := 0
	for {
		f = found{State: "loading"}
		if err := r.js(&f, "(s, n) => __dr.find(s, n)", sel, st.Nth); err != nil {
			f = found{State: "loading"}
		}
		// A click needs the middle of the element; something to be looked at should be free of bars altogether, but is
		// fine where it is when scrolling cannot bring it out.
		f.Under = f.Under || !clickable && f.Partly
		if !clickable && f.Under && r.now()-shown < 1.5 && r.now()-shown > 1 {
			f.Under = false
		}
		good := f.State == "ok" && !f.Off && !f.Under && (!clickable || !f.Disabled && f.By == "")
		switch {
		case f.State == "bad":
			return f, fail(exitStep, "bad_selector", "选择器写错了：%s", quote(sel, 100))
		case f.State == "ok" && (f.Off || f.Under) && r.now()-shown > 1.5:
			shown = r.now()
			r.js(nil, "(s, n) => __dr.show(s, n)", sel, st.Nth)
		case good && prev.State == "ok" && prev.Left == f.Left && prev.Top == f.Top:
			if still++; still >= 2 {
				return f, nil
			}
		default:
			still = 0
		}
		prev = f
		if r.now() > deadline {
			return f, r.notFound(sel, f, st)
		}
		if err := r.pause(.05); err != nil {
			return f, err
		}
	}
}

func (r *recorder) notFound(sel string, f found, st *Step) error {
	sel, raw := quote(sel, 100), sel
	if (f.State == "none" || f.State == "hidden") && r.inInnerFrame(raw) {
		return fail(exitStep, "in_frame", "元素 %s 在内嵌页（iframe）里，现在还不支持操作内嵌页", sel).
			hint("脚本里直接 open 那个内嵌页的地址来录")
	}
	wait := fmt.Sprintf("等了 %g 秒，", st.Timeout)
	switch {
	case f.State == "none":
		return fail(exitStep, "not_found", "%s找不到元素 %s", wait, sel)
	case f.State == "hidden":
		return fail(exitStep, "not_visible", "%s元素 %s 在网页里，但是看不见", wait, sel)
	case f.State == "many":
		return fail(exitStep, "ambiguous", "%s 对应 %d 个元素，不知道选哪个", sel, f.Count).hint("写得更具体一点，或者用 nth 说明是第几个")
	case f.State == "few":
		return fail(exitStep, "not_found", "%s%s 只有 %d 个，没有第 %d 个", wait, sel, f.Count, st.Nth)
	case f.State == "loading":
		return fail(exitStep, "timeout", "%s网页还没有加载完", wait)
	case f.Off:
		return fail(exitStep, "not_visible", "%s元素 %s 一直在窗口外面", wait, sel)
	case f.Disabled:
		return fail(exitStep, "disabled", "%s元素 %s 还是灰的，点不了", wait, sel)
	case f.By != "":
		return fail(exitStep, "covered", "%s元素 %s 被 %s 挡住了，点不到", wait, sel, quote(f.By, 60))
	}
	return fail(exitStep, "unstable", "%s元素 %s 一直在动", wait, sel)
}

// inInnerFrame looks for the element in the frames inside the page, where steps do not reach.
func (r *recorder) inInnerFrame(sel string) bool {
	r.mu.Lock()
	ids := []int{}
	for f, id := range r.worlds {
		if f != r.mainFrame {
			ids = append(ids, id)
		}
	}
	r.mu.Unlock()
	for _, id := range ids {
		var f found
		if r.b.eval(r.ctx, r.page, id, &f, "s => __dr.has(s)", sel) == nil && f.State == "ok" {
			return true
		}
	}
	return false
}

func (r *recorder) mouse(kind string, x, y float64, extra map[string]any) error {
	p := map[string]any{"type": kind, "x": x, "y": y}
	for k, v := range extra {
		p[k] = v
	}
	return r.b.call(r.ctx, r.page, "Input.dispatchMouseEvent", p, nil)
}

func (r *recorder) moveTo(x, y float64) error {
	if r.s.Phone { // a finger leaves no trace on its way
		r.x, r.y = x, y
		return r.pause(moveTime)
	}
	m := move{r.now(), moveTime, r.x, r.y, x, y}
	r.moves = append(r.moves, m)
	for {
		p := min(1, (r.now()-m.T)/m.D)
		e := p * p * (3 - 2*p)
		if err := r.mouse("mouseMoved", m.X0+(x-m.X0)*e, m.Y0+(y-m.Y0)*e, nil); err != nil {
			return err
		}
		if p == 1 {
			r.x, r.y = x, y
			return nil
		}
		if err := r.pause(.016); err != nil {
			return err
		}
	}
}

func (r *recorder) click(st *Step, sel string) error {
	for try := 0; ; try++ {
		f, err := r.locate(st, sel, true)
		if err != nil {
			return err
		}
		if err := r.moveTo(f.X, f.Y); err != nil {
			return err
		}
		if err := r.pause(.12); err != nil {
			return err
		}
		// Hovering may have moved or covered it.
		var again found
		if r.js(&again, "(s, n) => __dr.find(s, n)", sel, st.Nth) != nil || again.State != "ok" || again.By != "" || again.Disabled ||
			again.Left != f.Left || again.Top != f.Top {
			if try < 3 {
				continue
			}
			return fail(exitStep, "unstable", "元素 %s 在鼠标移过去之后变了位置或被挡住，点不准", quote(sel, 100))
		}
		r.clicks = append(r.clicks, click{T: r.now(), X: f.SeenX, Y: f.SeenY})
		if r.s.Phone {
			return r.tap(f.X, f.Y)
		}
		button := map[string]any{"button": "left", "clickCount": 1}
		if err := r.mouse("mousePressed", f.X, f.Y, button); err != nil {
			return err
		}
		return r.mouse("mouseReleased", f.X, f.Y, button)
	}
}

func (r *recorder) touch(kind string, x, y float64) error {
	points := []map[string]float64{}
	if kind != "touchEnd" {
		points = append(points, map[string]float64{"x": x, "y": y})
	}
	return r.b.call(r.ctx, r.page, "Input.dispatchTouchEvent", map[string]any{"type": kind, "touchPoints": points}, nil)
}

func (r *recorder) tap(x, y float64) error {
	if err := r.touch("touchStart", x, y); err != nil {
		return err
	}
	if err := r.pause(.06); err != nil {
		return err
	}
	return r.touch("touchEnd", 0, 0)
}

// swipe drags the page with a finger around the middle of the screen, as far as one stroke reaches at a time. The
// moves are sent one by one: the protocol's own scroll gesture does nothing in Chromium on Linux.
func (r *recorder) swipe(by float64) error {
	zoom := 1.0
	if err := r.js(&zoom, "() => __dr.zoom()"); err != nil {
		return err
	}
	w, h := float64(r.s.Width)/zoom, float64(r.s.Height)/zoom
	strokes := math.Ceil(math.Abs(by) / (h * .5))
	d, each := by/strokes, max(.3, .8/strokes)
	for range int(strokes) {
		x, y, start := w*.6, h/2+d/2, r.now()
		r.clicks = append(r.clicks, click{start, x * zoom, y * zoom, each, -d * zoom})
		if err := r.touch("touchStart", x, y); err != nil {
			return err
		}
		for p := 0.0; p < 1; {
			if err := r.pause(.016); err != nil {
				return err
			}
			p = min(1, (r.now()-start)/each)
			if err := r.touch("touchMove", x, y-d*p); err != nil {
				return err
			}
		}
		// Resting before it lifts keeps the page from gliding on.
		if err := r.pause(.1); err != nil {
			return err
		}
		if err := r.touch("touchEnd", 0, 0); err != nil {
			return err
		}
	}
	return nil
}

func (r *recorder) keyEvent(kind string, k key, modifiers int) error {
	p := map[string]any{"type": kind, "key": k.Key, "code": k.Code, "windowsVirtualKeyCode": k.VK, "modifiers": modifiers}
	if kind == "keyDown" && k.Text != "" && modifiers&^8 == 0 {
		p["text"] = k.Text
	}
	if kind == "keyDown" && k.Key == "a" && modifiers&6 != 0 {
		p["commands"] = []string{"selectAll"}
	}
	return r.b.call(r.ctx, r.page, "Input.dispatchKeyEvent", p, nil)
}

func (r *recorder) typeText(st *Step) error {
	if err := r.click(st, st.Into); err != nil {
		return err
	}
	focused := false
	for range 20 {
		if r.js(&focused, "(s, n) => __dr.focused(s, n)", st.Into, st.Nth); focused {
			break
		}
		if err := r.pause(.05); err != nil {
			return err
		}
	}
	if !focused {
		return fail(exitStep, "not_editable", "%s 不能输入文字", quote(st.Into, 100))
	}
	if st.Clear {
		if err := r.js(nil, "(s, n) => __dr.select(s, n)", st.Into, st.Nth); err != nil {
			return err
		}
		back := namedKeys["backspace"]
		if err := errors.Join(r.keyEvent("keyDown", back, 0), r.keyEvent("keyUp", back, 0)); err != nil {
			return err
		}
	}
	text := []rune(st.Target)
	start := r.now()
	r.keys = append(r.keys, keyHint{start, typeInterval*float64(len(text)) + .5,
		[]string{map[string]string{"zh": "键盘输入", "en": "Typing", "ja": "キーボード入力"}[r.s.Lang]}})
	for i, c := range text {
		var err error
		if c < 128 {
			k := key{Key: string(c), Text: string(c)}
			if unicode.IsLetter(c) || unicode.IsDigit(c) {
				k.VK = int(unicode.ToUpper(c))
			}
			err = errors.Join(r.keyEvent("keyDown", k, 0), r.keyEvent("keyUp", k, 0))
		} else {
			err = r.b.call(r.ctx, r.page, "Input.insertText", map[string]any{"text": string(c)}, nil)
		}
		if err != nil {
			return err
		}
		if err := r.sleep(start + typeInterval*float64(i+1)); err != nil {
			return err
		}
	}
	var got *string
	if err := r.js(&got, "(s, n) => __dr.value(s, n)", st.Into, st.Nth); err != nil || got == nil {
		return nil // typing itself moved the page on
	}
	if !strings.Contains(lettersOnly(*got), lettersOnly(st.Target)) {
		return fail(exitStep, "not_typed", "输入之后，%s 里不是要输入的内容", quote(st.Into, 100))
	}
	return nil
}

// lettersOnly ignores what an input mask adds, such as spaces in a card number.
func lettersOnly(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			return unicode.ToLower(c)
		}
		return -1
	}, s)
}

func (r *recorder) press(st *Step) error {
	labels := []string{}
	for _, k := range st.Keys {
		labels = append(labels, k.Label)
	}
	r.keys = append(r.keys, keyHint{r.now(), 1.1, labels})
	if err := r.pause(.35); err != nil {
		return err
	}
	mods := 0
	for _, k := range st.Keys {
		mods |= k.Modifier
		if err := r.keyEvent("keyDown", k, mods); err != nil {
			return err
		}
	}
	for i := len(st.Keys) - 1; i >= 0; i-- {
		mods &^= st.Keys[i].Modifier
		if err := r.keyEvent("keyUp", st.Keys[i], mods); err != nil {
			return err
		}
	}
	return nil
}

func (r *recorder) scroll(st *Step) error {
	if st.Target != "" {
		var f found
		if err := r.js(&f, "(s, n) => __dr.find(s, n)", st.Target, st.Nth); err == nil && f.State == "ok" {
			r.js(nil, "(s, n) => __dr.show(s, n)", st.Target, st.Nth)
			if err := r.pause(.2); err != nil {
				return err
			}
		}
		_, err := r.locate(st, st.Target, false)
		return err
	}
	var before int
	if err := r.js(&before, "() => __dr.scrolls()"); err != nil {
		return err
	}
	if r.s.Phone {
		if err := r.swipe(st.ScrollBy); err != nil {
			return err
		}
		return r.scrolled(before)
	}
	const slices = 40
	start := r.now()
	for i := range slices {
		if err := r.mouse("mouseWheel", r.x, r.y, map[string]any{"deltaX": 0, "deltaY": st.ScrollBy / slices}); err != nil {
			return err
		}
		if err := r.sleep(start + .8*float64(i+1)/slices); err != nil {
			return err
		}
	}
	return r.scrolled(before)
}

func (r *recorder) scrolled(before int) error {
	for range 10 {
		var after int
		if err := r.js(&after, "() => __dr.scrolls()"); err == nil && after != before {
			return nil
		}
		if err := r.pause(.1); err != nil {
			return err
		}
	}
	return fail(exitStep, "not_scrolled", "网页没有滚动，可能已经到头了，或者鼠标不在能滚的区域里")
}

func (r *recorder) waitFor(st *Step) error {
	for deadline := r.now() + st.Timeout; ; {
		f := found{State: "loading"}
		if r.js(&f, "s => __dr.has(s)", st.Target) != nil {
			f.State = "loading"
		}
		switch f.State {
		case "ok":
			// The caption is about to talk about it, so bring it on screen.
			at := *st
			at.Nth, at.Timeout = max(1, st.Nth), max(1, deadline-r.now())
			if f = (found{}); r.js(&f, "(s, n) => __dr.find(s, n)", st.Target, at.Nth) == nil && (f.State == "ok" && !f.Off && !f.Under && !f.Partly) {
				return nil
			}
			_, err := r.locate(&at, st.Target, false)
			return err
		case "bad":
			return fail(exitStep, "bad_selector", "选择器写错了：%s", quote(st.Target, 100))
		}
		if r.now() > deadline {
			return r.notFound(st.Target, f, st)
		}
		if err := r.pause(.05); err != nil {
			return err
		}
	}
}
