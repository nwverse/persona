package demo

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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

// answering is a browser that gives the same answer to every call of a method.
func answering(t *testing.T, answer func(method string, params map[string]any) string) *conn {
	toR, toW := io.Pipe()
	fromR, fromW := io.Pipe()
	go func() {
		br := bufio.NewReader(toR)
		for {
			raw, err := br.ReadBytes(0)
			if err != nil {
				fromW.Close()
				return
			}
			var m struct {
				ID     int            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			json.Unmarshal(raw[:len(raw)-1], &m)
			fmt.Fprintf(fromW, `{"id":%d,%s}%c`, m.ID, answer(m.Method, m.Params), 0)
		}
	}()
	t.Cleanup(func() { toW.Close() })
	return newConn(fromR, toW, func(event) {})
}

// A component can be gone between the listing and the reading. Only that one is skipped, and the gap is noted.
func TestVanishedNodesAreSkipped(t *testing.T) {
	var adopted []string
	c := answering(t, func(method string, params map[string]any) string {
		switch method {
		case "DOM.getDocument":
			closed := func(id int) string {
				return fmt.Sprintf(`{"backendNodeId":%d,"shadowRoots":[{"backendNodeId":%d,"shadowRootType":"closed"}]}`, id, id+1)
			}
			return `"result":{"root":{"children":[` + closed(10) + "," + closed(20) + "," + closed(30) + `]}}`
		case "DOM.resolveNode":
			if params["backendNodeId"] == 11.0 {
				return `"error":{"code":-32000,"message":"No node with given id found"}`
			}
			return fmt.Sprintf(`"result":{"object":{"objectId":"o%v"}}`, params["backendNodeId"])
		}
		if params["objectId"] == "o21" {
			return `"error":{"code":-32000,"message":"Cannot find context with specified id"}`
		}
		adopted = append(adopted, fmt.Sprint(params["objectId"]))
		return `"result":{}`
	})
	r := &recorder{ctx: context.Background(), b: &browser{conn: c}, mainFrame: "m"}
	if err := r.adoptClosed(r.ctx, map[string]int{"m": 1}); err != nil {
		t.Fatalf("one node that was gone ended the reading: %v", err)
	}
	if fmt.Sprint(adopted) != "[o31]" || !r.missed {
		t.Errorf("adopted %v, gap noted: %v", adopted, r.missed)
	}
	// A browser that is gone is another matter.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.adoptClosed(ctx, map[string]int{"m": 1}); err == nil {
		t.Error("a reading that never happened counts as done")
	}
}

// The same in a browser, with a page that settles after two seconds.
func TestPageThatReplacesComponents(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	url := site(t, map[string]string{"/{$}": `<div id=stay></div><div id=w></div><script>stay.attachShadow({mode:'closed'}).innerHTML='<p>stays@example.com</p>';
	 let left=20;const mk=()=>{w.replaceChildren();for(let i=0;i<8;i++){const d=document.createElement('div');d.attachShadow({mode:'closed'}).innerHTML='<span>'+i+' </span>';w.append(d)}if(--left)setTimeout(mk,100)};mk()</script>`})
	code, r := record(t, context.Background(), `{"scale":1,"steps":[{"open":"`+url+`/"},{"pause":1}]}`)
	if code != 0 || len(r.Sensitive) != 1 {
		t.Errorf("exit %d %+v %v", code, r.Error, r.Sensitive)
	}
}
