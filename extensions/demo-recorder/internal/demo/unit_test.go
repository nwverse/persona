package demo

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wantCode(t *testing.T, err error, code string) *Failure {
	t.Helper()
	var f *Failure
	if !errors.As(err, &f) || f.Code != code {
		t.Fatalf("got %v, want code %s", err, code)
	}
	return f
}

func TestScriptParses(t *testing.T) {
	s, err := ParseScript([]byte(`{"title":"t","allow":["*.example.com"],"steps":[
	 {"open":"https://example.com/a","say":"先打开"},{"click":"text=保存"},{"type":"abc","into":"#n","say":""},
	 {"press":"Ctrl+Shift+k"},{"scroll":300},{"scroll":"#x"},{"wait":"#done","timeout":20},{"pause":2.5}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if s.Width != 1280 || s.Height != 800 || s.Scale != 1.5 || s.Lang != "zh" || s.Theme != "light" {
		t.Fatalf("defaults: %+v", s)
	}
	if s.Steps[1].Caption != "先打开" || s.Steps[2].Caption != "" {
		t.Fatal("an absent say keeps the caption, an empty one removes it")
	}
	if k := s.Steps[3].Keys; len(k) != 3 || k[2].Code != "KeyK" || k[0].Modifier != 2 {
		t.Fatalf("keys: %+v", k)
	}
	if s.Steps[4].ScrollBy != 300 || s.Steps[5].Target != "#x" || s.Steps[6].Timeout != 20 || s.Steps[7].Planned() != 2.5 {
		t.Fatalf("steps: %+v", s.Steps)
	}
}

func TestScriptRefusesMistakes(t *testing.T) {
	open := `{"open":"http://localhost/"}`
	for name, c := range map[string]struct {
		script string
		step   int
		says   string
	}{
		"unknown field":    {`{"steps":[` + open + `,{"clik":"#a"}]}`, 0, "clik"},
		"two actions":      {`{"steps":[` + open + `,{"click":"#a","wait":"#b"}]}`, 2, "一件事"},
		"no action":        {`{"steps":[` + open + `,{"say":"x"}]}`, 2, "一件事"},
		"no steps":         {`{"steps":[]}`, 0, "steps"},
		"first not open":   {`{"steps":[{"click":"#a"}]}`, 0, "open"},
		"small window":     {`{"size":"800x600","steps":[` + open + `]}`, 0, "1280 到 1920"},
		"file address":     {`{"steps":[{"open":"file:///etc/passwd"}]}`, 1, "http"},
		"password in url":  {`{"steps":[{"open":"https://u:p@example.com/"}]}`, 1, "密码"},
		"path no serve":    {`{"steps":[{"open":"/index.html"}]}`, 1, "serve"},
		"protocol rel":     {`{"serve":"x","steps":[{"open":"//example.com/"}]}`, 1, "http"},
		"type no into":     {`{"steps":[` + open + `,{"type":"a"}]}`, 2, "into"},
		"bad key":          {`{"steps":[` + open + `,{"press":"Hyper+K"}]}`, 2, "Hyper"},
		"allow everything": {`{"allow":["*"],"steps":[` + open + `]}`, 0, "allow"},
		"allow com":        {`{"allow":["*.com"],"steps":[` + open + `]}`, 0, "allow"},
		"allow url":        {`{"allow":["https://example.com/"],"steps":[` + open + `]}`, 0, "allow"},
		"too long":         {`{"steps":[` + open + strings.Repeat(`,{"pause":30}`, 7) + `]}`, 0, "最长"},
		"trailing":         {`{"steps":[` + open + `]} {}`, 0, "多余"},
		"caption newline":  {`{"steps":[{"open":"http://localhost/","say":"a\nb"}]}`, 1, "换行"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseScript([]byte(c.script))
			f := wantCode(t, err, "script_invalid")
			if f.Exit != exitScript || f.Step != c.step || !strings.Contains(f.Msg, c.says) {
				t.Fatalf("step %d exit %d: %s", f.Step, f.Exit, f.Msg)
			}
		})
	}
	_, err := ParseScript([]byte("{\n\"steps\": [\n  {\"open\": }\n]}"))
	if f := wantCode(t, err, "script_invalid"); !strings.Contains(f.Msg, "第 3 行") {
		t.Fatal(f.Msg)
	}
}

func TestCaptionsStayLongEnoughToRead(t *testing.T) {
	say := "这一句一共有二十个汉字，观众要能够读得完。"
	s, err := ParseScript([]byte(`{"steps":[{"open":"http://localhost/","say":"` + say + `"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := s.Steps[0].Planned(); p < 4.5 || p > 6 {
		t.Fatalf("planned %.1f s", p)
	}
	if ReadingTime("") != 0 || ReadingTime("Open the project page and wait") < 3 {
		t.Fatal("English reading time")
	}
}

func TestAddressPolicy(t *testing.T) {
	s, err := ParseScript([]byte(`{"allow":["*.example.org","api.test:8443"],"steps":[{"open":"https://www.example.com/x"},{"open":"http://dev.test:3000/"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	p := newPolicy(s)
	for raw, want := range map[string]bool{
		"https://www.example.com/other": true, "https://WWW.EXAMPLE.COM./": true, "http://dev.test:3000/a": true, "https://a.b.example.org/": true,
		"https://api.test:8443/": true, "about:blank": true, "blob:http://localhost/1": true,
		"https://example.com/": false, "https://www.example.com.evil.test/": false, "https://evil.test/?www.example.com": false,
		"https://www.example.com@evil.test/": false, "https://www.example.com:444/": false, "http://dev.test/": false, "https://api.test/": false,
		"https://example.org/": false, "https://badexample.org/": false, "http://192.168.1.1/": false, "http://localhost.evil.test/": false,
		"http://0.0.0.0/": false, "file:///etc/passwd": false, "chrome://version/": false, "ftp://localhost/": false,
	} {
		if got := p.allowed(raw); got != want {
			t.Errorf("%s: allowed %v, want %v", raw, got, want)
		}
	}
	// A script about this computer only may show every address of it.
	if s, err = ParseScript([]byte(`{"steps":[{"open":"http://localhost:3000/"}]}`)); err != nil {
		t.Fatal(err)
	}
	p = newPolicy(s)
	for raw, want := range map[string]bool{"http://localhost:3001/": true, "http://127.0.0.1/": true, "http://127.8.8.8:1/": true,
		"http://[::1]:8080/": true, "http://app.localhost/": true, "http://192.168.1.1/": false, "https://example.com/": false} {
		if got := p.allowed(raw); got != want {
			t.Errorf("local script, %s: allowed %v, want %v", raw, got, want)
		}
	}
}

func TestScanFindsPrivateText(t *testing.T) {
	// Assembled at run time: a secret scanner should not trip over made-up values.
	gh, aws := "ghp"+"_"+strings.Repeat("Ab1", 12), "AKIA"+"ABCDEFGHIJ234567"
	for text, kind := range map[string]string{
		"联系 zhang.san@example.com 处理": "邮箱", "token " + gh: "令牌", aws: "令牌",
		"Authorization: Bearer abcDEF123456.xyz-789": "令牌", "sk-" + strings.Repeat("a1B2", 8): "令牌",
		"手机13800138000，微信同号": "手机号", "+86 138-0013-8000": "手机号", "call (415) 555-0132 now": "电话号码",
		"证件 11010519491231002X": "身份证号", "服务在 10.1.2.3:8080 上": "内网地址", "http://192.168.1.20/": "内网地址", "100.100.3.4": "内网地址",
		"wiki.corp": "内网地址", "db-1.prod.internal": "内网地址", "密码：hunter2hunter": "密码或密钥", `api_key = "qwerty123"`: "密码或密钥",
		"d41d8cd98f00b204e9800998ecf8427e": "像令牌的长串", "-----BEGIN RSA PRIVATE KEY-----": "私钥",
	} {
		got := ScanText(text, 3)
		if len(got) == 0 || got[0].Kind != kind || got[0].Step != 3 {
			t.Errorf("%q: %+v, want %s", text, got, kind)
		}
		for _, f := range got {
			if kind != "私钥" && strings.Contains(text, f.Text) {
				t.Errorf("%q is not masked: %s", text, f.Text)
			}
		}
	}
	for _, text := range []string{"共 12 步，用时 74 秒，4.1 MB", "2026-12-31 15:42", "版本 1.10.1.2", "订单号 20261231001", "1920x1344",
		"8.8.8.8", "----------------------------------------", "一条命令，录一段网页演示", "price 1,380,013,800"} {
		if got := ScanText(text, 1); len(got) != 0 {
			t.Errorf("%q: false alarm %+v", text, got)
		}
	}
	if got := ScanText("a@example.com b@example.com 13800138000 13900139000", 1); len(got) != 4 {
		t.Errorf("neighbours: %+v", got)
	}
}

func TestScreenTextKeepsFirstStep(t *testing.T) {
	var s screenText
	s.add("a@example.com\nhello", 4)
	s.add("a@example.com", 2)
	if got := s.findings(); len(got) != 1 || got[0].Step != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestJudgeRefusesBrokenVideos(t *testing.T) {
	tr := track{width: 1920, height: 1344, fps: 30, samples: make([]sample, 300)}
	good := verdict{Width: 1920, Height: 1344, Duration: 10, Worst: 1}
	if err := judge(good, tr, nil); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(*verdict){
		"size": func(v *verdict) { v.Height = 1080 }, "short": func(v *verdict) { v.Duration = 8 },
		"no duration": func(v *verdict) { v.Duration = math.NaN() }, "other picture": func(v *verdict) { v.Worst = 40 },
	} {
		v := good
		f(&v)
		if err := judge(v, tr, []StepResult{{N: 1}}); err == nil {
			t.Errorf("%s was accepted", name)
		} else if f := wantCode(t, err, "check_failed"); f.Exit != exitCheck {
			t.Errorf("%s: exit %d", name, f.Exit)
		}
	}
}

func TestMP4Structure(t *testing.T) {
	tr := track{width: 16, height: 16, fps: 30, config: []byte{1, 2, 3}, matrix: 1}
	for i := range 65 {
		tr.samples = append(tr.samples, sample{bytes.Repeat([]byte{byte(i)}, i+1), i%60 == 0})
	}
	data := muxMP4(tr)
	boxes := map[string][]byte{}
	var walk func([]byte)
	walk = func(b []byte) {
		for len(b) >= 8 {
			n := int(binary.BigEndian.Uint32(b))
			if n < 8 || n > len(b) {
				t.Fatalf("bad box length %d of %d", n, len(b))
			}
			name := string(b[4:8])
			boxes[name] = b[8:n]
			if strings.Contains("moov trak mdia minf stbl", name) {
				walk(b[8:n])
			}
			b = b[n:]
		}
	}
	walk(data)
	stco := boxes["stco"]
	if n := binary.BigEndian.Uint32(stco[4:]); n != 3 {
		t.Fatalf("%d chunks", n)
	}
	// The second chunk starts at frame 30, whose bytes are all 30.
	if off := binary.BigEndian.Uint32(stco[12:]); data[off] != 30 || data[off-1] != 29 {
		t.Fatal("chunk offset points elsewhere")
	}
	if n := binary.BigEndian.Uint32(boxes["stss"][4:]); n != 2 {
		t.Fatalf("%d key frames", n)
	}
}

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range files {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(0o755)
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, body)
	}
	z.Close()
	return b.Bytes()
}

func testPin(url string, body []byte) pin {
	sum := sha256.Sum256(body)
	return pin{name: "chrome-headless-shell", dir: "d", url: url, sha256: hex.EncodeToString(sum[:]), size: int64(len(body)), unpacked: 1000}
}

func tlsServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, fetcher) {
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, fetcher{pool}
}

func TestSetupInstallsOnlyTheExactFile(t *testing.T) {
	body := makeZip(t, map[string]string{"d/chrome-headless-shell": "#!/bin/sh\n", "d/x/y.txt": "y"})
	srv, f := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { w.Write(body) })
	home := filepath.Join(t.TempDir(), "h")
	p := testPin(srv.URL+"/a.zip", body)
	wrong := p
	wrong.sha256 = strings.Repeat("0", 64)
	_, err := installBrowser(context.Background(), f, wrong, home)
	wantCode(t, err, "checksum")
	if left, _ := os.ReadDir(home); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	path, err := installBrowser(context.Background(), f, p, home)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode()&0o100 == 0 {
		t.Fatalf("%v %v", st, err)
	}
	if left, _ := os.ReadDir(home); len(left) != 1 {
		t.Fatalf("left behind: %v", left)
	}
	srv.Close()
	if _, err := installBrowser(context.Background(), f, p, home); err != nil {
		t.Fatalf("an installed browser is downloaded again: %v", err)
	}
}

func TestSetupSaysWhatWentWrong(t *testing.T) {
	srv, f := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 403) })
	p := testPin(srv.URL+"/a.zip", []byte("x"))
	_, err := download(context.Background(), f, p, t.TempDir())
	wantCode(t, err, "download_failed")
	_, err = download(context.Background(), fetcher{}, p, t.TempDir())
	wantCode(t, err, "offline") // a certificate nobody vouches for
	srv.Close()
	_, err = download(context.Background(), f, p, t.TempDir())
	wantCode(t, err, "offline")
	p.url = "http://127.0.0.1/a.zip"
	if _, err := download(context.Background(), f, p, t.TempDir()); err == nil {
		t.Fatal("plain http was accepted")
	}
	old := freeBytes
	defer func() { freeBytes = old }()
	freeBytes = func(string) (int64, error) { return 1e6, nil }
	_, err = installBrowser(context.Background(), f, p, t.TempDir())
	if f := wantCode(t, err, "disk"); f.Exit != exitEnv {
		t.Fatal(f.Exit)
	}
}

func TestUnzipStaysInside(t *testing.T) {
	for _, name := range []string{"../evil", "a/../../evil", "/evil"} {
		dir := t.TempDir()
		file := filepath.Join(dir, "a.zip")
		os.WriteFile(file, makeZip(t, map[string]string{name: "x"}), 0o600)
		out := filepath.Join(dir, "out")
		os.Mkdir(out, 0o700)
		if unzip(file, out, 1000) == nil {
			t.Errorf("%s was unpacked", name)
		}
	}
	file := filepath.Join(t.TempDir(), "big.zip")
	os.WriteFile(file, makeZip(t, map[string]string{"big": strings.Repeat("x", 5000)}), 0o600)
	if unzip(file, t.TempDir(), 1000) == nil {
		t.Error("a bomb was unpacked")
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.CreateRaw(&zip.FileHeader{Name: "liar", Method: zip.Store, CompressedSize64: 5000, UncompressedSize64: 10})
	if err != nil {
		t.Fatal(err)
	}
	w.Write(make([]byte, 5000))
	z.Close()
	file, dir := filepath.Join(t.TempDir(), "liar.zip"), t.TempDir()
	os.WriteFile(file, b.Bytes(), 0o600)
	if unzip(file, dir, 1000) == nil {
		t.Error("a file larger than it says was unpacked")
	}
	if st, err := os.Stat(filepath.Join(dir, "liar")); err == nil && st.Size() > 11 {
		t.Errorf("%d bytes of it were written", st.Size())
	}
}

func TestServedFolder(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(outside, []byte("secret"), 0o600)
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("<p>首页"), 0o600)
	os.WriteFile(filepath.Join(dir, ".env"), []byte("K=V"), 0o600)
	os.MkdirAll(filepath.Join(dir, "子 目录"), 0o700)
	os.WriteFile(filepath.Join(dir, "子 目录", "index.html"), []byte("sub"), 0o600)
	os.Symlink(outside, filepath.Join(dir, "link.txt"))
	base, stop, err := serveDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	get := func(path, host string) (int, string, string) {
		q, _ := http.NewRequest("GET", base+path, nil)
		if host != "" {
			q.Host = host
		}
		r, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b), r.Header.Get("Content-Type")
	}
	if c, b, k := get("/", ""); c != 200 || b != "<p>首页" || k != "text/html; charset=utf-8" {
		t.Fatal(c, b, k)
	}
	if c, b, _ := get("/%E5%AD%90%20%E7%9B%AE%E5%BD%95?x=1", ""); c != 200 || b != "sub" {
		t.Fatal(c, b)
	}
	for _, p := range []string{"/.env", "/%2eenv", "/link.txt", "/../secret.txt", "/%2e%2e/secret.txt", "/none"} {
		if c, b, _ := get(p, ""); c != 404 {
			t.Errorf("%s: %d %q", p, c, b)
		}
	}
	if c, _, _ := get("/", "evil.test"); c != 404 {
		t.Error("another host name reads the folder")
	}
}

func TestMessagesLeaveTokensOut(t *testing.T) {
	if got := showURL("https://u:p@example.com/cb?code=SECRET#t"); got != "https://example.com/cb" {
		t.Fatal(got)
	}
}

func TestSampleScriptIsGood(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s")
	var out, errs bytes.Buffer
	if code := run(context.Background(), []string{"sample", dir}, &out, &errs); code != 0 {
		t.Fatal(errs.String())
	}
	for name, limits := range map[string][2]float64{"demo.json": {60, 90}, "phone.json": {30, 60}} {
		out.Reset()
		if code := run(context.Background(), []string{"check", "--json", filepath.Join(dir, name)}, &out, &errs); code != 0 {
			t.Fatal(errs.String())
		}
		var r struct{ Seconds float64 }
		if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Seconds < limits[0] || r.Seconds > limits[1] {
			t.Fatalf("%s: %v %v", name, r, err)
		}
	}
	if run(context.Background(), []string{"sample", dir}, &out, &errs) == 0 {
		t.Fatal("wrote over an existing folder")
	}
}

func TestCommandLineMistakes(t *testing.T) {
	for _, args := range [][]string{{"recrod"}, {"record"}, {"record", "a", "b"}, {"record", "--nope", "a"}, {"record", "/nonexistent.json"}} {
		var out, errs bytes.Buffer
		if code := run(context.Background(), args, &out, &errs); code != exitScript || errs.Len() == 0 {
			t.Errorf("%v: exit %d, %q", args, code, errs.String())
		}
	}
}

func TestPictureIsRefreshedWhenMovementStops(t *testing.T) {
	var frames []frameRef
	for _, n := range []int{0, 15, 30, 45, 60, 75, 90, 105, 120, 135} { // a blinking cursor
		frames = append(frames, frameRef{n: n})
	}
	for n := 140; n < 165; n++ { // a scroll
		frames = append(frames, frameRef{n: n})
	}
	frames = append(frames, frameRef{n: 200})
	var got []int
	for i, f := range frames {
		if settles(frames, i) {
			got = append(got, f.n)
		}
	}
	if len(got) != 1 || got[0] != 164 {
		t.Fatalf("refreshed at %v", got)
	}
}
