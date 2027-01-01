package demo

import (
	"context"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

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
