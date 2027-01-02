package demo

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func site(t *testing.T, pages map[string]string) string {
	mux := http.NewServeMux()
	for path, body := range pages {
		mux.HandleFunc(path, page(body))
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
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

func TestElementInsideAFrame(t *testing.T) {
	t.Parallel()
	needBrowser(t)
	url := site(t, map[string]string{"/{$}": `<h1>o</h1><iframe src="/inner"></iframe>`, "/inner": `<button id=in>x</button>`})
	code, r := record(t, context.Background(), `{"scale":1,"steps":[{"open":"`+url+`/"},{"click":"#in","timeout":1}]}`)
	if code != exitStep || r.Error.Code != "in_frame" || r.Error.Step != 2 || !strings.Contains(r.Error.Msg, "内嵌页") {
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
