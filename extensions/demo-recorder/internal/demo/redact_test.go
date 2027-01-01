package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

// Every place of a script where a person may put a token by mistake, tried with each command that reads the script.
func TestNoScriptMistakePrintsAToken(t *testing.T) {
	const open = `{"open":"http://127.0.0.1:3000/"}`
	for name, script := range map[string]string{
		"allow is an address":         `{"allow":["http://127.0.0.1:3000/?token=TOKEN"],"steps":[` + open + `]}`,
		"allow is an address, plain":  `{"allow":["127.0.0.1:3000/?session=plainFAKEvalue"],"steps":[` + open + `]}`,
		"allow is a token":            `{"allow":["TOKEN"],"steps":[` + open + `]}`,
		"open without serve":          `{"steps":[{"open":"/index.html?token=TOKEN"}]}`,
		"open without serve, in path": `{"steps":[{"open":"/reset/TOKEN"}]}`,
		"open without serve, plain":   `{"steps":[{"open":"/?session=plainFAKEvalue"}]}`,
		"open without scheme":         `{"steps":[{"open":"127.0.0.1:3000/?token=TOKEN"}]}`,
		"open with user info":         `{"steps":[{"open":"http://u:TOKEN@127.0.0.1:3000/"}]}`,
		"unknown field":               `{"TOKEN":1,"steps":[` + open + `]}`,
		"unknown field of a step":     `{"steps":[{"open":"http://127.0.0.1:3000/","TOKEN":1}]}`,
		"lang":                        `{"lang":"TOKEN","steps":[` + open + `]}`,
		"theme":                       `{"theme":"TOKEN","steps":[` + open + `]}`,
		"size":                        `{"size":"TOKEN","steps":[` + open + `]}`,
		"scale":                       `{"scale":"TOKEN","steps":[` + open + `]}`,
		"serve":                       `{"serve":"TOKEN","steps":[` + open + `]}`,
		"press":                       `{"steps":[` + open + `,{"press":"TOKEN"}]}`,
		"press a combination":         `{"steps":[` + open + `,{"press":"TOKEN+K"}]}`,
		"type without into":           `{"steps":[` + open + `,{"type":"TOKEN"}]}`,
		"two actions":                 `{"steps":[` + open + `,{"click":"TOKEN","wait":"TOKEN"}]}`,
		"scroll":                      `{"steps":[` + open + `,{"scroll":["TOKEN"]}]}`,
		"broken JSON":                 `{"steps":[{"open":TOKEN}]}`,
		"trailing text":               `{"steps":[` + open + `]} TOKEN`,
	} {
		path := filepath.Join(t.TempDir(), "s.json")
		os.WriteFile(path, []byte(strings.ReplaceAll(script, "TOKEN", fakeToken)), 0o600)
		for _, args := range [][]string{{"check", path}, {"check", path, "--json"}, {"record", path}} {
			var out, errs bytes.Buffer
			code := run(context.Background(), args, &out, &errs)
			if said := out.String() + errs.String(); code != exitScript || strings.Contains(said, "FAKE") {
				t.Errorf("%s, %s: exit %d\n%s", name, args[0], code, said)
			}
		}
	}
	for _, args := range [][]string{{fakeToken}, {"record", "--" + fakeToken, "x"}, {"record", fakeToken + ".json"}, {"record", "x", "--browser", fakeToken}} {
		var out, errs bytes.Buffer
		if code := run(context.Background(), args, &out, &errs); code == 0 || strings.Contains(out.String()+errs.String(), "FAKE") {
			t.Errorf("%d words: exit %d\n%s", len(args), code, errs.String())
		}
	}
}

func TestMessagesAreMaskedUnlessAskedOtherwise(t *testing.T) {
	long := "/home/a/todo_816e6bb7c8acd071/li.si@example.com/x.mp4"
	for _, c := range []struct {
		arg  any
		want string
	}{
		{"key " + fakeToken, "key ghp_***"},
		{errors.New("key " + fakeToken), "key ghp_***"},
		{"see http://h/a?session=abc", "see http://h/a"},
		{"li.si@example.com", "l***@example.com"},
		{filePath(long), long},
		{filePath("/tmp/" + fakeToken + "/x"), "/tmp/ghp_***/x"},
		{error(&fs.PathError{Op: "open", Path: long, Err: fs.ErrNotExist}), "open " + long + ": file does not exist"},
		{showURL("http://db.internal/?token=x"), "http://db.internal/"}, // the host to add to allow
		{7, "7"},
	} {
		if f := fail(1, "x", "%v", c.arg).hint("%v", c.arg); f.Msg != c.want || f.Hint != c.want {
			t.Errorf("%v: %q, %q, want %q", c.arg, f.Msg, f.Hint, c.want)
		}
	}
}

func TestCoveringElementIsMasked(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	url := site(t, map[string]string{"/{$}": `<div style="position:relative;width:200px;height:60px"><button id=b style="width:200px;height:60px">x</button><div id="` + fakeToken + `" style="position:absolute;inset:0;background:#ccc"></div></div>`})
	code, r := record(t, context.Background(), `{"scale":1,"steps":[{"open":"`+url+`/"},{"click":"#b","timeout":1}]}`)
	if raw, _ := json.Marshal(r); code != exitStep || r.Error.Code != "covered" || !strings.Contains(r.Error.Msg, "div#ghp_***") || strings.Contains(string(raw), "FAKE") {
		t.Errorf("exit %d %+v", code, r.Error)
	}
}
