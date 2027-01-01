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
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Assembled at run time: a secret scanner should not trip over a made-up value.
var fakeToken = "ghp" + "_" + "FAKEfake0123456789FAKEfake012345"

func TestAddressesLeaveSecretsOut(t *testing.T) {
	for raw, want := range map[string]string{
		"http://127.0.0.1:3000/?token=" + fakeToken:        "http://127.0.0.1:3000/",
		"http://127.0.0.1:3000/app#access_token=x":         "http://127.0.0.1:3000/app",
		"http://h/reset/" + fakeToken + "/go":              "http://h/reset/ghp_***/go",
		"http://h/reset/%67hp_" + fakeToken[4:]:            "http://h/reset/ghp_***",
		"http://h/u/li.si%40example.com":                   "http://h/u/l***@example.com",
		"http://h/r/9f8b7c6d5e4f3a2b1c0d9e8f":              "http://h/r/9f8b***",
		"http://h/docs/getting-started-with-recording":     "http://h/docs/getting-started-with-recording",
		"/index.html?key=abcd1234":                         "/index.html",
		"http://h/" + strings.Repeat("a/", 60) + fakeToken: "http://h/" + strings.Repeat("a/", 45) + "a…",
	} {
		if got := string(showURL(raw)); got != want {
			t.Errorf("%s: %s, want %s", raw, got, want)
		}
	}
	if got := quote("Your key "+strings.Repeat("x ", 20)+fakeToken, 60); strings.Contains(got, "FAKE") {
		t.Errorf("cut before masking: %s", got)
	}
}

func TestShortSecretsShowOneCharacter(t *testing.T) {
	for text, want := range map[string]string{"password: hunter2": "h***", "password: hunter2hunter": "hunt***", "password: abcdefghijkl": "a***"} {
		if got := ScanText(text, 1); len(got) != 1 || got[0].Text != want {
			t.Errorf("%s: %+v, want %s", text, got, want)
		}
	}
}

func TestScriptWarnsAboutItsOwnSecrets(t *testing.T) {
	parse := func(steps string) *Script {
		s, err := ParseScript([]byte(`{"steps":[{"open":"http://localhost/"},` + steps + `]}`))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, steps := range []string{`{"open":"http://localhost/?token=` + fakeToken + `"}`, `{"open":"http://localhost/?session=abcd1234"}`,
		`{"open":"http://localhost/#x=` + fakeToken + `"}`, `{"open":"http://localhost/reset/` + fakeToken + `"}`,
		`{"type":"whatever","into":"#password"}`, `{"type":"li.si@example.com","into":"#q"}`} {
		w := parse(steps).Warnings()
		if len(w) != 1 || !strings.HasPrefix(w[0], "第 2 步") || strings.Contains(w[0], "FAKE") {
			t.Errorf("%s: %v", steps, w)
		}
	}
	if w := parse(`{"open":"http://localhost/list?page=2&author=robin"},{"type":"Spring plan","into":"#name"}`).Warnings(); len(w) != 0 {
		t.Errorf("false alarm: %v", w)
	}
}

func TestCheckMasksAddresses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	os.WriteFile(path, []byte(`{"steps":[{"open":"http://127.0.0.1:3000/?token=`+fakeToken+`","say":"key `+fakeToken+`"},{"click":"text=`+fakeToken+`"}]}`), 0o600)
	for _, args := range [][]string{{"check", path}, {"check", "--json", path}} {
		var out, errs bytes.Buffer
		if code := run(context.Background(), args, &out, &errs); code != 0 {
			t.Fatal(errs.String())
		}
		if strings.Contains(out.String()+errs.String(), "FAKE") || !strings.Contains(out.String(), "第 1 步") {
			t.Errorf("%v:\n%s%s", args, out.String(), errs.String())
		}
	}
}

func TestLocalPagesNeedNamingNextToOutsideSites(t *testing.T) {
	policyOf := func(script string) *policy {
		s, err := ParseScript([]byte(script))
		if err != nil {
			t.Fatal(err)
		}
		return newPolicy(s)
	}
	out := policyOf(`{"steps":[{"open":"http://good.test/"}]}`)
	for _, raw := range []string{"http://127.0.0.1:8080/", "http://localhost/", "http://[::1]/", "http://2130706433/", "http://localhost.:3000/"} {
		if out.allowed(raw) {
			t.Errorf("an outside page may embed %s", raw)
		}
	}
	if p := policyOf(`{"allow":["127.0.0.1:8080","localhost"],"steps":[{"open":"http://good.test/"}]}`); !p.allowed("http://127.0.0.1:8080/x") ||
		p.allowed("http://127.0.0.1:8081/") || !p.allowed("http://localhost:3000/") {
		t.Error("named local addresses")
	}
	if p := policyOf(`{"steps":[{"open":"http://localhost:3000/"},{"open":"http://good.test/"}]}`); !p.allowed("http://localhost:3000/a") || p.allowed("http://localhost:3001/") {
		t.Error("an opened local address counts as named")
	}
}

func TestAddressesAreWrittenTheWayBrowsersDo(t *testing.T) {
	for in, want := range map[string]string{"Good.Test.": "good.test", "2130706433": "127.0.0.1", "0x7f.1": "127.0.0.1", "0300.0250.1.1": "192.168.1.1",
		"3232235777": "192.168.1.1", "127.1": "127.0.0.1", "1.2.3.4": "1.2.3.4", "999.1.1.1": "999.1.1.1", "4294967296": "4294967296", "example.com": "example.com", "[::1]": "::1"} {
		if got := plainHost(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	s, err := ParseScript([]byte(`{"steps":[{"open":"http://good.test./"},{"open":"http://3232235777/"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := newPolicy(s); !p.allowed("http://good.test./") || !p.allowed("http://192.168.1.1/") {
		t.Error("the script's own addresses are refused")
	}
}

func TestSizes(t *testing.T) {
	for size, want := range map[string]string{"phone": "390x844 @2 phone 780x1912", "390x844": "390x844 @2 phone 780x1912", "360x640": "360x640 @2 phone 720x1504",
		"480x932": "480x932 @2 phone 960x2088", "393x851": "393x851 @2 phone 786x1926", "1280x800": "1280x800 @1.5 desktop 1920x1344", "1920x1200": "1920x1200 @1 desktop 1920x1296"} {
		s, err := ParseScript([]byte(`{"size":"` + size + `","steps":[{"open":"http://localhost/"}]}`))
		if err != nil {
			t.Errorf("%s: %v", size, err)
			continue
		}
		w, h := s.videoSize()
		if got := fmt.Sprintf("%dx%d @%g %s %dx%d", s.Width, s.Height, s.Scale, map[bool]string{true: "phone", false: "desktop"}[s.Phone], w, h); got != want {
			t.Errorf("%s: %s, want %s", size, got, want)
		}
	}
	for _, c := range []string{`"size":"768x1024"`, `"size":"359x800"`, `"size":"390x933"`, `"size":"481x800"`, `"size":"1000x800"`} {
		_, err := ParseScript([]byte(`{` + c + `,"steps":[{"open":"http://localhost/"}]}`))
		if f := wantCode(t, err, "script_invalid"); !strings.Contains(f.Msg, "360 到 480") || !strings.Contains(f.Msg, "1280 到 1920") {
			t.Errorf("%s: %s", c, f.Msg)
		}
	}
	if _, err := ParseScript([]byte(`{"size":"phone","scale":1,"steps":[{"open":"http://localhost/"}]}`)); err == nil {
		t.Error("a phone at scale 1")
	}
	s, err := ParseScript([]byte(`{"size":"393x851","scale":3,"steps":[{"open":"http://localhost/"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if w, h := s.videoSize(); w%2 != 0 || h%2 != 0 || w < 1179 {
		t.Errorf("%dx%d", w, h)
	}
}

func TestLeftoversOfKilledRuns(t *testing.T) {
	parent, uid := t.TempDir(), os.Getuid()
	orphan := func(name string) string {
		dir := filepath.Join(parent, name)
		os.Mkdir(dir, 0o700)
		os.WriteFile(filepath.Join(dir, lockName), nil, 0o600)
		os.WriteFile(filepath.Join(dir, "frame-000001.jpg"), []byte("x"), 0o600)
		return dir
	}
	gone := orphan("demo-recorder-111")
	keep := []string{orphan("demo-recorder-notes"), orphan("my-demo-recorder-222"), orphan("demo-recorder-333x")}
	noLock := filepath.Join(parent, "demo-recorder-444")
	os.Mkdir(noLock, 0o700)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	os.Mkdir(elsewhere, 0o700)
	os.WriteFile(filepath.Join(elsewhere, lockName), nil, 0o600)
	link := filepath.Join(parent, "demo-recorder-555")
	os.Symlink(elsewhere, link)
	running, err := newWorkDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	keep = append(keep, noLock, elsewhere, link, running.path)
	if n := clearLeftovers(parent, uid+1); n != 0 {
		t.Fatalf("%d directories of another user removed", n)
	}
	if n := clearLeftovers(parent, uid); n != 1 {
		t.Errorf("removed %d, want 1", n)
	}
	if _, err := os.Stat(gone); err == nil {
		t.Error("the killed run's directory is still there")
	}
	for _, dir := range keep {
		if _, err := os.Lstat(dir); err != nil {
			t.Errorf("removed %s", filepath.Base(dir))
		}
	}
	// Its process ends without cleaning up: the lock goes, and so may the directory.
	running.lock.Close()
	if n := clearLeftovers(parent, uid); n != 1 {
		t.Errorf("removed %d after the process ended, want 1", n)
	}
}

func TestHelpWorksEverywhere(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"help"}, {"record", "--help"}, {"check", "-h"}, {"setup", "--help"}} {
		var out, errs bytes.Buffer
		if code := run(context.Background(), args, &out, &errs); code != 0 || !strings.Contains(out.String(), "demo-recorder record") {
			t.Errorf("%v: exit %d %s", args, code, errs.String())
		}
	}
}

func TestServedLinksToHiddenFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".env"), []byte("HIDDEN"), 0o600)
	os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("ok"), 0o600)
	os.Symlink(".env", filepath.Join(dir, "link-hidden"))
	os.Symlink("ok.txt", filepath.Join(dir, "link-in"))
	base, stop, err := serveDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for path, want := range map[string]int{"/link-hidden": 404, "/link-in": 200} {
		r, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != want {
			t.Errorf("%s: %d", path, r.StatusCode)
		}
	}
}

// ---- with a browser

func site(t *testing.T, pages map[string]string) string {
	mux := http.NewServeMux()
	for path, body := range pages {
		mux.HandleFunc(path, page(body))
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestNothingPrivateInReportsAndMessages(t *testing.T) {
	needBrowser(t)
	url := site(t, map[string]string{"/{$}": `<h1>home</h1>`, "/alert": `<button id=b onclick="alert('Your key ` + fakeToken + `')">go</button>`,
		"/mail": `<p>alice.example@example.com</p><p>password: hunter2</p>`})
	clean := func(t *testing.T, r result) {
		raw, _ := json.Marshal(r)
		if strings.Contains(string(raw), "FAKE") {
			t.Errorf("the token is spelled out: %s", raw)
		}
	}
	t.Run("address in the report", func(t *testing.T) {
		t.Parallel()
		code, r := record(t, context.Background(), `{"scale":1,"steps":[{"open":"`+url+`/?token=`+fakeToken+`","say":"key `+fakeToken+`"}]}`)
		clean(t, r)
		if code != 0 || len(r.Notes) == 0 || !strings.Contains(r.Notes[0], "令牌") || len(r.Sensitive) != 1 {
			t.Errorf("exit %d %+v", code, r.Report)
		}
	})
	t.Run("token in a path", func(t *testing.T) {
		t.Parallel()
		code, r := record(t, context.Background(), `{"scale":1,"steps":[{"open":"`+url+`/reset/`+fakeToken+`"}]}`)
		clean(t, r)
		if code != exitStep || !strings.Contains(r.Error.Msg, "/reset/ghp_***") {
			t.Errorf("exit %d %+v", code, r.Error)
		}
	})
	t.Run("dialog", func(t *testing.T) {
		t.Parallel()
		code, r := record(t, context.Background(), `{"scale":1,"steps":[{"open":"`+url+`/alert"},{"click":"#b"}]}`)
		clean(t, r)
		if code != exitStep || !strings.Contains(r.Error.Msg, "Your key ghp_***") {
			t.Errorf("exit %d %+v", code, r.Error)
		}
	})
	t.Run("picture of a failure", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "s.json")
		os.WriteFile(path, []byte(`{"scale":1,"steps":[{"open":"`+url+`/mail"},{"click":"#nope","timeout":1}]}`), 0o600)
		var out, errs bytes.Buffer
		if code := run(context.Background(), []string{"record", path}, &out, &errs); code != exitStep {
			t.Fatalf("exit %d", code)
		}
		if s := errs.String(); !strings.Contains(s, "疑似敏感") || !strings.Contains(s, "a***@example.com") || !strings.Contains(s, "h***\n") || strings.Contains(s, "hunter") {
			t.Error(s)
		}
	})
}

func TestReadsClosedComponentsAndStyleSheets(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	url := site(t, map[string]string{"/{$}": `<h1>c</h1><div id=h></div><style>#c::before{content:'css@example.com'} #d::after{content:attr(data-x)}
	 #bg{width:400px;height:80px;background:url("data:image/svg+xml,<svg xmlns='http://www.w3.org/2000/svg'/>")}</style><p id=c></p><p id=d data-x="attr@example.com"></p><div id=bg></div>
	 <iframe src="/inner"></iframe><script>h.attachShadow({mode:'closed'}).innerHTML='<p>shadow@example.com</p><button>按我</button>'</script>`,
		"/inner": `<div id=h></div><script>h.attachShadow({mode:'closed'}).innerHTML='<p>frame@example.com</p>'</script>`})
	code, r := record(t, context.Background(), `{"scale":1,"steps":[{"open":"`+url+`/"},{"click":"text=按我"}]}`)
	got := fmt.Sprint(r.Sensitive)
	if code != 0 || !strings.Contains(got, "s***@example.com") || !strings.Contains(got, "c***@") || !strings.Contains(got, "a***@") || !strings.Contains(got, "f***@") {
		t.Errorf("exit %d %+v %s", code, r.Error, got)
	}
	if !strings.Contains(strings.Join(r.Notes, ""), "背景图") {
		t.Errorf("no word about the background picture: %v", r.Notes)
	}
}

func TestOutsidePageCannotShowLocalOnes(t *testing.T) {
	needBrowser(t)
	local := site(t, map[string]string{"/{$}": "local"})
	hits := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Host != "good.test" {
			http.Error(w, "no", 502)
			return
		}
		hits++
		page(`<h1>good</h1><iframe src="`+local+`/"></iframe>`)(w, q)
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("http_proxy", proxy.URL)
	t.Setenv("no_proxy", "127.0.0.1,localhost")
	wrapper := proxyBrowser(t, proxy.URL)
	code, r := record(t, context.Background(), `{"scale":1,"steps":[{"open":"http://good.test/"},{"pause":1}]}`, "--browser", wrapper)
	if code != exitStep || r.Error.Code != "local_not_allowed" || !strings.Contains(r.Error.Hint, strings.TrimPrefix(local, "http://")) || hits == 0 {
		t.Errorf("exit %d %+v", code, r.Error)
	}
	code, r = record(t, context.Background(), `{"scale":1,"allow":["`+strings.TrimPrefix(local, "http://")+`"],"steps":[{"open":"http://good.test./"},{"pause":1}]}`, "--browser", wrapper)
	if code != 0 && r.Error.Code != "http_status" { // the proxy does not know the dotted name; being let through is the point
		t.Errorf("exit %d %+v", code, r.Error)
	}
}

// proxyBrowser wraps the browser so that it uses a proxy on every system: on a Mac it ignores http_proxy.
func proxyBrowser(t *testing.T, proxy string) string {
	p := filepath.Join(t.TempDir(), "browser")
	os.WriteFile(p, []byte("#!/bin/sh\nexec '"+findBrowsers()[0].Path+"' --proxy-server="+proxy+" \"$@\"\n"), 0o700)
	return p
}

func TestElementInsideAFrame(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	url := site(t, map[string]string{"/{$}": `<h1>o</h1><iframe src="/inner"></iframe>`, "/inner": `<button id=in>x</button>`})
	code, r := record(t, context.Background(), `{"scale":1,"steps":[{"open":"`+url+`/"},{"click":"#in","timeout":1}]}`)
	if code != exitStep || r.Error.Code != "in_frame" || r.Error.Step != 2 || !strings.Contains(r.Error.Msg, "内嵌页") {
		t.Errorf("exit %d %+v", code, r.Error)
	}
}

// A page that reports to the test what it noticed, because the recorder itself only sees pictures and text.
func TestPhone(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	said := make(chan string, 64)
	mux := http.NewServeMux()
	mux.HandleFunc("/said", func(_ http.ResponseWriter, q *http.Request) { said <- q.URL.RawQuery })
	body := `<body style="margin:0;font:18px sans-serif"><button id=b style="margin:60px">tap</button><input id=i><div style="height:1500px"></div><p id=far hidden>confirmed@example.com</p><div style="height:900px"></div>
	<script>const say=s=>fetch('/said?'+s);say(['layout',innerWidth,devicePixelRatio,matchMedia('(pointer: coarse)').matches,matchMedia('(hover: none)').matches,navigator.maxTouchPoints>0,/Mobile/.test(navigator.userAgent),navigator.userAgentData?.mobile??'-'].join());
	b.addEventListener('click',e=>{say('click,'+e.pointerType);setTimeout(()=>far.hidden=false,300)});addEventListener('touchstart',()=>say('touch'),{once:true});addEventListener('scroll',()=>say('scroll'),{once:true})</script>`
	mux.HandleFunc("/{$}", page(`<meta name=viewport content="width=device-width,initial-scale=1">`+body))
	mux.HandleFunc("/wide", page(body)) // without a viewport line a phone shows the page smaller
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	code, r := record(t, context.Background(), `{"size":"phone","lang":"en","steps":[{"open":"`+srv.URL+`/","say":"A caption that needs more than one line on a narrow phone screen, and then some."},
	 {"click":"#b"},{"wait":"#far"},{"press":"Ctrl+Shift+k"},{"scroll":-600},{"type":"hi","into":"#i"},{"open":"`+srv.URL+`/wide"},{"click":"#b"},{"scroll":900}]}`)
	if code != 0 {
		t.Fatalf("exit %d %+v", code, r.Error)
	}
	if r.Width != 780 || r.Height != 1912 {
		t.Errorf("%dx%d", r.Width, r.Height)
	}
	got := ""
	for len(said) > 0 {
		got += <-said + " "
	}
	for _, want := range []string{"layout,390,2,true,true,true,true", "touch", "click,touch", "scroll", "layout,980,2,true"} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is missing: %s", want, got)
		}
	}
	if n := strings.Count(got, "click,touch"); n != 2 {
		t.Errorf("%d taps arrived: %s", n, got)
	}
	// It appears far below the window and is read only if wait brought it there.
	if len(r.Sensitive) != 1 || r.Sensitive[0].Step != 3 {
		t.Errorf("wait did not bring the element on screen: %+v", r.Sensitive)
	}
	f, err := os.Open(r.Sheet)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if c, err := jpeg.DecodeConfig(f); err != nil || c.Height < c.Width {
		t.Errorf("the sheet is not upright: %+v %v", c, err)
	}
}

func TestBarsDoNotHideWhatTheCaptionIsAbout(t *testing.T) {
	needBrowser(t)
	url := site(t, map[string]string{"/{$}": `<body style="margin:0"><div style="height:740px"></div><button id=b onclick="this.textContent='pressed@example.com'" style="display:block;height:40px">go</button><div style="height:600px"></div>
	 <nav style="position:fixed;inset:auto 0 0;height:90px;background:#ccc"></nav><p id=toast style="position:fixed;bottom:20px;left:0">saved</p><div style="position:fixed;inset:auto 0 0;height:60px"></div>`})
	for name, step := range map[string]string{"click": `{"click":"#b","timeout":4}`, "wait": `{"wait":"#b","timeout":4},{"click":"#b","timeout":1}`, "fixed itself": `{"wait":"#toast","timeout":4},{"click":"#b","timeout":4}`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			code, r := record(t, context.Background(), `{"scale":1,"steps":[{"open":"`+url+`/"},`+step+`]}`)
			if code != 0 || len(r.Sensitive) != 1 {
				t.Errorf("exit %d %+v %v", code, r.Error, r.Sensitive)
			}
		})
	}
}

func TestPhoneCaptionThatDoesNotFit(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	code, r := record(t, context.Background(), `{"size":"phone","steps":[{"open":"http://127.0.0.1:1/","say":"`+strings.Repeat("很长的字幕", 14)+`"}]}`)
	if code != exitScript || r.Error.Code != "caption_too_long" || !strings.Contains(r.Error.Msg, "3 行") {
		t.Fatalf("exit %d %+v", code, r.Error)
	}
}

// TestChild is the program itself, for tests that kill it.
func TestChild(t *testing.T) {
	if os.Getenv("DEMO_RECORDER_CHILD") == "" {
		t.Skip("only runs as a child")
	}
	os.Exit(Main(strings.Split(os.Getenv("DEMO_RECORDER_CHILD"), "\n"), os.Stdout, os.Stderr))
}

func child(tmp string, args ...string) *exec.Cmd {
	c := exec.Command(os.Args[0], "-test.run=^TestChild$")
	c.Env = append(os.Environ(), "TMPDIR="+tmp, "DEMO_RECORDER_CHILD="+strings.Join(args, "\n"))
	return c
}

// shortTemp is for the browser's own sockets, whose paths may not be long.
func shortTemp(t *testing.T) string {
	dir, err := os.MkdirTemp("/tmp", "dr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func workDirs(tmp string) []string {
	out, _ := filepath.Glob(filepath.Join(tmp, "demo-recorder-*"))
	return out
}

func TestKilledRunIsClearedByTheNextOne(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	tmp, dir := shortTemp(t), t.TempDir()
	url := site(t, map[string]string{"/{$}": "x"})
	script := filepath.Join(dir, "s.json")
	os.WriteFile(script, []byte(`{"scale":1,"steps":[{"open":"`+url+`/"},{"pause":20}]}`), 0o600)
	start := func(args ...string) *exec.Cmd {
		c := child(tmp, args...)
		var said bytes.Buffer
		c.Stdout, c.Stderr = &said, &said
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		for range 100 {
			if f, _ := filepath.Glob(filepath.Join(tmp, "demo-recorder-*", "frame-*")); len(f) > 0 {
				return c
			}
			time.Sleep(100 * time.Millisecond)
		}
		c.Process.Kill()
		c.Wait()
		t.Fatalf("no frame was ever stored: %s", said.String())
		return nil
	}
	c := start("record", script)
	c.Process.Kill()
	c.Wait()
	if len(workDirs(tmp)) != 1 {
		t.Fatalf("expected one orphan: %v", workDirs(tmp))
	}
	orphan := workDirs(tmp)[0]
	time.Sleep(time.Second) // its browser notices and leaves
	if out, err := child(tmp, "record", filepath.Join(dir, "none.json")).CombinedOutput(); err == nil {
		t.Fatalf("%s", out)
	}
	if _, err := os.Stat(orphan); err == nil {
		t.Error("the next start left the killed run's frames")
	}
	// Ctrl+\ is an ordinary way to stop.
	c = start("record", script)
	c.Process.Signal(syscall.SIGQUIT)
	c.Wait()
	if c.ProcessState.ExitCode() != 130 || len(workDirs(tmp)) != 0 {
		t.Errorf("SIGQUIT: exit %d, left %v", c.ProcessState.ExitCode(), workDirs(tmp))
	}
}

func TestClosedPipe(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	tmp, dir := shortTemp(t), t.TempDir()
	url := site(t, map[string]string{"/{$}": "x"})
	script := filepath.Join(dir, "s.json")
	os.WriteFile(script, []byte(`{"scale":1,"steps":[{"open":"`+url+`/"}]}`), 0o600)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	c := child(tmp, "record", script)
	c.Stdout, c.Stderr = w, w
	r.Close() // whoever was reading has left
	if err := c.Run(); err != nil {
		t.Errorf("a closed pipe broke the recording: %v", err)
	}
	w.Close()
	if _, err := os.Stat(filepath.Join(dir, "s.mp4")); err != nil || len(workDirs(tmp)) != 0 {
		t.Errorf("video: %v, left behind: %v", err, workDirs(tmp))
	}
}

func TestForceTouchesOnlyItsOwnName(t *testing.T) {
	needBrowser(t)
	dir := t.TempDir()
	script, other := filepath.Join(dir, "s.json"), filepath.Join(dir, "movie.webm")
	url := site(t, map[string]string{"/{$}": "x"})
	os.WriteFile(script, []byte(`{"scale":1,"steps":[{"open":"`+url+`/"}]}`), 0o600)
	os.WriteFile(other, []byte("mine"), 0o600)
	var out, errs bytes.Buffer
	if code := run(context.Background(), []string{"record", script, "-o", filepath.Join(dir, "movie.mp4"), "--force"}, &out, &errs); code != 0 {
		t.Fatal(errs.String())
	}
	if b, _ := os.ReadFile(other); string(b) != "mine" {
		t.Error("movie.webm is gone")
	}
	os.Mkdir(filepath.Join(dir, "folder.mp4"), 0o700)
	if code := run(context.Background(), []string{"record", script, "-o", filepath.Join(dir, "folder.mp4"), "--force"}, &out, &errs); code != exitScript {
		t.Errorf("a folder was replaced: exit %d", code)
	}
	if code := run(context.Background(), []string{"record", script, "-o", other, "--force"}, &out, &errs); code != 0 {
		t.Fatal(errs.String())
	}
	if b, _ := os.ReadFile(other); string(b) == "mine" || len(b) < 1000 {
		t.Error("-o movie.webm did not make a webm")
	}
}

func TestDownloadLeftoversAreCleared(t *testing.T) {
	home := t.TempDir()
	body := makeZip(t, map[string]string{"d/chrome-headless-shell": "#!/bin/sh\n"})
	srv, f := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { w.Write(body) })
	half, err := newWorkDir(home)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(half.path, "download-1"), make([]byte, 1000), 0o600)
	half.lock.Close() // killed half way
	t.Setenv("DEMO_RECORDER_HOME", home)
	var out, errs bytes.Buffer
	run(context.Background(), []string{"setup"}, &out, &errs)
	if left, _ := os.ReadDir(home); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
	if _, err := installBrowser(context.Background(), f, testPin(srv.URL+"/a.zip", body), home); err != nil {
		t.Fatal(err)
	}
	if left := workDirs(home); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}
