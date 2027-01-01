package demo

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"testing"
)

// The browser sends events while the recorder is still finding out which page they are about. Run with -race: each
// answer is followed by events, so nothing but the lock orders what the two sides do.
func TestEventsArriveWhilePreparing(t *testing.T) {
	s, err := ParseScript([]byte(`{"steps":[{"open":"http://localhost/"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	toR, toW := io.Pipe()
	fromR, fromW := io.Pipe()
	out := make(chan string, 10000)
	go func() {
		for m := range out {
			io.WriteString(fromW, m+"\x00")
		}
		fromW.Close()
	}()
	go func() {
		defer close(out)
		br, targets := bufio.NewReader(toR), 0
		for {
			raw, err := br.ReadBytes(0)
			if err != nil {
				return
			}
			var m struct {
				ID     int    `json:"id"`
				Method string `json:"method"`
			}
			json.Unmarshal(raw[:len(raw)-1], &m)
			result := `{}`
			switch m.Method {
			case "Target.createTarget":
				targets++
				result = fmt.Sprintf(`{"targetId":"t%d"}`, targets)
			case "Page.getFrameTree":
				result = `{"frameTree":{"frame":{"id":"main"}}}`
			case "Fetch.continueRequest", "Fetch.fulfillRequest", "Runtime.runIfWaitingForDebugger":
				continue // the recorder's own answers to events
			}
			out <- fmt.Sprintf(`{"id":%d,"result":%s}`, m.ID, result)
			if m.Method == "Target.createTarget" {
				out <- fmt.Sprintf(`{"method":"Target.attachedToTarget","params":{"sessionId":"s%d","targetInfo":{"targetId":"t%d","type":"page"}}}`, targets, targets)
			}
			for range 3 {
				out <- `{"method":"Page.frameStartedLoading","sessionId":"s2","params":{"frameId":"main"}}`
				out <- `{"method":"Fetch.requestPaused","sessionId":"s1","params":{"requestId":"r","request":{"url":"http://localhost/"}}}`
			}
		}
	}()
	r := newRecorder(context.Background(), s)
	ready := make(chan struct{})
	c := newConn(fromR, toW, func(e event) { <-ready; r.onEvent(e) })
	r.b = &browser{conn: c}
	close(ready)
	if err := r.prepare(); err != nil {
		t.Fatal(err)
	}
	if err := r.preparePage(); err != nil {
		t.Fatal(err)
	}
	toW.Close()
	<-c.closed
	if !r.isLoading() || r.fault != nil {
		t.Errorf("the page's events were not taken in: loading %v, fault %v", r.isLoading(), r.fault)
	}
}
