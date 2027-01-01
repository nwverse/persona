package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// These tests drive a real browser. DEMO_RECORDER_REQUIRE_BROWSER=1 makes a missing one an error instead of a skip.
func TestMain(m *testing.M) {
	if os.Getenv("DEMO_RECORDER_CHILD") != "" {
		os.Exit(m.Run())
	}
	tmp, err := os.MkdirTemp("", "drtest-")
	if err != nil {
		panic(err)
	}
	os.Setenv("TMPDIR", tmp)
	code := m.Run()
	if left, _ := filepath.Glob(filepath.Join(tmp, "demo-recorder-*")); len(left) > 0 {
		fmt.Println("FAIL: temporary profiles were left behind:", left)
		code = 1
	}
	os.RemoveAll(tmp)
	os.Exit(code)
}

func needBrowser(t *testing.T) {
	t.Helper()
	if len(findBrowsers()) == 0 {
		if os.Getenv("DEMO_RECORDER_REQUIRE_BROWSER") != "" {
			t.Fatal("no browser")
		}
		t.Skip("no browser")
	}
}

type result struct {
	OK        bool    `json:"ok"`
	Error     Failure `json:"error"`
	LastFrame string  `json:"last_frame"`
	Report
}

func (r *result) UnmarshalJSON(b []byte) error {
	var a struct {
		Error     Failure `json:"error"`
		LastFrame string  `json:"last_frame"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	r.Error, r.LastFrame = a.Error, a.LastFrame
	err := json.Unmarshal(b, &r.Report)
	r.OK = r.Report.OK
	return err
}

func record(t *testing.T, ctx context.Context, script string, flags ...string) (int, result) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	code := run(ctx, append([]string{"record", path, "--json"}, flags...), &out, &errs)
	var r result
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("exit %d: %v\n%s\n%s", code, err, out.String(), errs.String())
	}
	if code != 0 {
		for _, e := range []string{".mp4", ".webm", ".sheet.jpg", ".report.json"} {
			if _, err := os.Stat(strings.TrimSuffix(path, ".json") + e); err == nil {
				t.Errorf("a failed recording left %s", e)
			}
		}
	}
	return code, r
}

func page(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><meta charset=utf-8><body style='font:20px sans-serif'>"+body)
	}
}

func TestStopsAtTheStepThatFails(t *testing.T) {
	needBrowser(t)
	var leaked atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/", page(`<a id=out href="http://outside.test/?code=SECRET">out</a> <a id=redir href="/redir">r</a> <a id=e500 href="/500">e</a>
	 <a id=popup target=_blank href="/popped">p</a> <button id=alert onclick="alert('hi')">a</button> <button id=off disabled>off</button>
	 <button class=two>x</button><button class=two>x</button><p id=ghost hidden>g</p><p id=text>plain</p>
	 <button id=frame onclick="document.body.insertAdjacentHTML('beforeend','<iframe src=http://outside.test/></iframe>')">f</button>
	 <div style="position:relative;width:200px;height:40px"><button id=under style="position:absolute;inset:0">u</button><div id=cover style="position:absolute;inset:0;background:#ccc"></div></div>
	 <button id=dead onclick="location='http://127.0.0.1:9/'">d</button>
	 <input id=eats oninput="this.value=''"> <a id=slow href="/hang">s</a>`))
	mux.HandleFunc("/redir", func(w http.ResponseWriter, q *http.Request) { http.Redirect(w, q, "http://outside.test/", 302) })
	mux.HandleFunc("/500", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", 500) })
	mux.HandleFunc("/popped", func(http.ResponseWriter, *http.Request) { leaked.Add(1) })
	mux.HandleFunc("/hang", func(w http.ResponseWriter, q *http.Request) {
		select {
		case <-q.Context().Done():
		case <-time.After(20 * time.Second):
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	for _, c := range []struct {
		name, steps, code string
		step              int
		says              string
	}{
		{"missing element", `{"open":"%s/"},{"click":"#nope","timeout":1}`, "not_found", 2, "#nope"},
		{"wait times out", `{"open":"%s/"},{"pause":0.1},{"wait":"#nope","timeout":1}`, "not_found", 3, "1 秒"},
		{"hidden element", `{"open":"%s/"},{"click":"#ghost","timeout":1}`, "not_visible", 2, "看不见"},
		{"ambiguous", `{"open":"%s/"},{"click":".two","timeout":1}`, "ambiguous", 2, "2 个"},
		{"disabled", `{"open":"%s/"},{"click":"#off","timeout":1}`, "disabled", 2, "灰"},
		{"covered", `{"open":"%s/"},{"click":"#under","timeout":1}`, "covered", 2, "#cover"},
		{"bad selector", `{"open":"%s/"},{"click":"##"}`, "bad_selector", 2, "##"},
		{"not editable", `{"open":"%s/"},{"type":"a","into":"#text"}`, "not_editable", 2, "#text"},
		{"typing lost", `{"open":"%s/"},{"type":"abc","into":"#eats"}`, "not_typed", 2, "#eats"},
		{"nothing to scroll", `{"open":"%s/"},{"scroll":500}`, "not_scrolled", 2, "滚动"},
		{"page hangs", `{"open":"%s/hang","timeout":1}`, "timeout", 1, "1 秒"},
		{"click then hangs", `{"open":"%s/"},{"click":"#slow","timeout":1}`, "timeout", 2, "加载"},
		{"nothing listens", `{"open":"http://127.0.0.1:59999/"}`, "page_unreachable", 1, "没有服务"},
		{"click to dead page", `{"open":"%s/"},{"click":"#dead"}`, "page_unreachable", 2, "打不开"},
		{"offline", `{"open":"http://no-such-host.invalid/"}`, "offline", 1, "连不上"},
		{"http 500", `{"open":"%s/500"}`, "http_status", 1, "500"},
		{"click to http 500", `{"open":"%s/"},{"click":"#e500"}`, "http_status", 2, "500"},
		{"link outside", `{"open":"%s/"},{"click":"#out"}`, "site_not_allowed", 2, "http://outside.test/"},
		{"redirect outside", `{"open":"%s/"},{"click":"#redir"}`, "site_not_allowed", 2, "outside.test"},
		{"frame outside", `{"open":"%s/"},{"click":"#frame"}`, "site_not_allowed", 2, "outside.test"},
		{"new tab", `{"open":"%s/"},{"click":"#popup"}`, "new_window", 2, "新标签页"},
		{"dialog", `{"open":"%s/"},{"click":"#alert"}`, "dialog", 2, "对话框"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			code, r := record(t, context.Background(), `{"scale":1,"steps":[`+strings.ReplaceAll(c.steps, "%s", srv.URL)+`]}`)
			if code != exitStep || r.Error.Code != c.code || r.Error.Step != c.step || !strings.Contains(r.Error.Msg, c.says) {
				t.Fatalf("exit %d, %+v", code, r.Error)
			}
			if strings.Contains(r.Error.Msg, "SECRET") {
				t.Fatal("the message carries the query")
			}
			f, err := os.Open(r.LastFrame)
			if err != nil {
				if c.code == "dialog" || c.step == 1 {
					return // nothing was ever drawn
				}
				t.Fatalf("no last frame: %v", err)
			}
			defer f.Close()
			if img, err := jpeg.Decode(f); err != nil || img.Bounds().Dx() != 1280 {
				t.Fatalf("last frame: %v", err)
			}
		})
	}
	t.Cleanup(func() {
		if leaked.Load() != 0 {
			t.Error("the new tab was requested before it was stopped")
		}
	})
}

func TestRecordsAcrossPagesAndScansThem(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	other := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	mux.HandleFunc("/{$}", page(`<p>写信给 <b>li.si</b>@example.com</p><input id=n><input id=pw type=password>
	 <div id=host></div><script>host.attachShadow({mode:'open'}).innerHTML='<p>10.20.30.40</p>'</script>
	 <div style="height:3000px"></div><p>13800138000</p><a id=far href="`+other+`/two">下一页</a>`))
	mux.HandleFunc("/two", page(`<h1 id=two>第二页</h1><iframe src="`+srv.URL+`/inner"></iframe>`))
	mux.HandleFunc("/inner", page(`frame.internal`))
	code, r := record(t, context.Background(), `{"scale":1,"theme":"dark","steps":[{"open":"`+srv.URL+`/","say":"第一页"},
	 {"type":"wang.wu@example.com","into":"#n"},{"type":"hunter2hunter2@example.com","into":"#pw"},{"click":"text=下一页"},{"wait":"#two"}]}`)
	if code != 0 || !r.OK {
		t.Fatalf("exit %d %+v", code, r.Error)
	}
	if r.Width != 1280 || r.Height != 896 || r.FPS != 30 || len(r.Steps) != 5 || r.Frames != int(r.Seconds*30+.5) {
		t.Fatalf("%+v", r.Report)
	}
	got := map[string]int{}
	for _, f := range r.Sensitive {
		got[f.Kind+" "+f.Text] = f.Step
	}
	for want, step := range map[string]int{"邮箱 l***@example.com": 1, "内网地址 10.20.*.*": 1, "邮箱 w***@example.com": 2, "手机号 1***": 4, "内网地址 f***.internal": 4} {
		if s, ok := got[want]; !ok || s < step || s > step+1 {
			t.Errorf("%s: step %d, want %d; all: %v", want, s, step, got)
		}
	}
	if _, ok := got["邮箱 h***@example.com"]; ok {
		t.Error("a password field shows dots, not its text")
	}
	for _, p := range []string{r.Video, r.Sheet, r.Report.Report} {
		if st, err := os.Stat(p); err != nil || st.Size() == 0 {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestVP9Fallback(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	srv := httptest.NewServer(page("vp9"))
	t.Cleanup(srv.Close)
	code, r := record(t, context.Background(), `{"scale":1,"steps":[{"open":"`+srv.URL+`/","say":"备用编码"}]}`, "--codec", "vp9")
	if code != 0 || filepath.Ext(r.Video) != ".webm" || r.Codec != "vp9" {
		t.Fatalf("exit %d %+v", code, r)
	}
}

func TestInterruptCleansUp(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	srv := httptest.NewServer(page("x"))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	stop, done := context.WithCancel(context.Background())
	go func() { <-ctx.Done(); done() }()
	if code, r := record(t, stop, `{"scale":1,"steps":[{"open":"`+srv.URL+`/"},{"pause":25}]}`); code != 130 || r.LastFrame != "" {
		t.Fatalf("exit %d %+v", code, r)
	}
}

func TestCaptionThatDoesNotFit(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	code, r := record(t, context.Background(), `{"steps":[{"open":"http://127.0.0.1:1/"},{"pause":1,"say":"`+strings.Repeat("很长的字幕", 30)+`"}]}`)
	if code != exitScript || r.Error.Code != "caption_too_long" || r.Error.Step != 2 {
		t.Fatalf("exit %d %+v", code, r.Error)
	}
}

// Serial from here: these change the process.

func TestOldVideoIsNotMistakenForANewOne(t *testing.T) {
	needBrowser(t)
	dir := t.TempDir()
	script, old := filepath.Join(dir, "s.json"), filepath.Join(dir, "s.mp4")
	os.WriteFile(script, []byte(`{"steps":[{"open":"http://127.0.0.1:59999/"}]}`), 0o600)
	os.WriteFile(old, []byte("old"), 0o600)
	var out, errs bytes.Buffer
	if code := run(context.Background(), []string{"record", script}, &out, &errs); code != exitScript {
		t.Fatalf("exit %d", code)
	}
	if b, _ := os.ReadFile(old); string(b) != "old" {
		t.Fatal("removed without --force")
	}
	if code := run(context.Background(), []string{"record", script, "--force"}, &out, &errs); code != exitStep {
		t.Fatalf("exit %d", code)
	}
	if _, err := os.Stat(old); err == nil {
		t.Fatal("the old video is still there after a failed run")
	}
}

func TestNoBrowser(t *testing.T) {
	if runtime.GOOS == "darwin" {
		for _, p := range []string{"/Applications/Google Chrome.app", "/Applications/Chromium.app"} {
			if _, err := os.Stat(p); err == nil {
				t.Skip("this Mac has a browser in /Applications")
			}
		}
	}
	empty := t.TempDir()
	t.Setenv("PATH", empty)
	t.Setenv("PLAYWRIGHT_BROWSERS_PATH", empty)
	t.Setenv("DEMO_RECORDER_HOME", empty)
	code, r := record(t, context.Background(), `{"steps":[{"open":"http://localhost/"}]}`)
	if code != exitEnv || r.Error.Code != "browser_missing" || !strings.Contains(r.Error.Hint, "setup") {
		t.Fatalf("exit %d %+v", code, r.Error)
	}
}

func TestBrowserThatCannotStart(t *testing.T) {
	for stderr, want := range map[string]string{
		"x: error while loading shared libraries: libnss3.so: cannot open": "browser_libraries",
		"No usable sandbox!": "browser_sandbox", "other": "browser_failed",
	} {
		p := filepath.Join(t.TempDir(), "b")
		os.WriteFile(p, []byte("#!/bin/sh\necho '"+stderr+"' >&2\nexit 1\n"), 0o700)
		code, r := record(t, context.Background(), `{"steps":[{"open":"http://localhost/"}]}`, "--browser", p)
		if code != exitEnv || r.Error.Code != want {
			t.Errorf("%s: exit %d %+v", stderr, code, r.Error)
		}
	}
	code, r := record(t, context.Background(), `{"steps":[{"open":"http://localhost/"}]}`, "--browser", "/nonexistent")
	if code != exitEnv || r.Error.Code != "browser_missing" {
		t.Errorf("exit %d %+v", code, r.Error)
	}
}

func TestFullDisk(t *testing.T) {
	old := freeBytes
	defer func() { freeBytes = old }()
	freeBytes = func(string) (int64, error) { return 50e6, nil }
	code, r := record(t, context.Background(), `{"steps":[{"open":"http://localhost/"}]}`)
	if code != exitEnv || r.Error.Code != "disk" || !strings.Contains(r.Error.Msg, "50 MB") {
		t.Fatalf("exit %d %+v", code, r.Error)
	}
}

func TestMissingChineseFont(t *testing.T) {
	needBrowser(t)
	if runtime.GOOS != "linux" {
		t.Skip("only Linux can hide its fonts from one program")
	}
	dir := t.TempDir()
	latin := "/usr/share/fonts/truetype/dejavu"
	if _, err := os.Stat(latin); err != nil {
		t.Skip("needs DejaVu")
	}
	conf := filepath.Join(dir, "fonts.conf")
	os.WriteFile(conf, []byte(`<?xml version="1.0"?><!DOCTYPE fontconfig SYSTEM "fonts.dtd"><fontconfig><dir>`+latin+`</dir><cachedir>`+dir+`</cachedir></fontconfig>`), 0o600)
	t.Setenv("FONTCONFIG_FILE", conf)
	code, r := record(t, context.Background(), `{"steps":[{"open":"http://127.0.0.1:1/","say":"中文"}]}`)
	if code != exitEnv || r.Error.Code != "font_missing" || !strings.Contains(r.Error.Hint, "--font") {
		t.Fatalf("exit %d %+v", code, r.Error)
	}
}
