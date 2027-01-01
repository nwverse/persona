package demo

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// conn speaks the DevTools protocol over the browser's pipes: JSON messages ended by a zero byte.
type conn struct {
	w       io.Writer
	wmu     sync.Mutex
	mu      sync.Mutex
	next    int
	pending map[int]chan reply
	closed  chan struct{}
	onEvent func(event) // called in order from the reading goroutine; it must not wait for a reply
}

type reply struct {
	Result json.RawMessage
	Err    *protocolError
}

type protocolError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *protocolError) Error() string { return e.Message }

type event struct {
	Method  string          `json:"method"`
	Session string          `json:"sessionId"`
	Params  json.RawMessage `json:"params"`
}

var errBrowserGone = errors.New("浏览器中途退出了")

func newConn(r io.Reader, w io.Writer, onEvent func(event)) *conn {
	c := &conn{w: w, pending: map[int]chan reply{}, closed: make(chan struct{}), onEvent: onEvent}
	go c.read(r)
	return c
}

func (c *conn) read(r io.Reader) {
	defer close(c.closed)
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		raw, err := br.ReadBytes(0)
		if err != nil {
			return
		}
		var m struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *protocolError  `json:"error"`
			event
		}
		if json.Unmarshal(raw[:len(raw)-1], &m) != nil {
			continue
		}
		if m.ID == 0 {
			c.onEvent(m.event)
			continue
		}
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- reply{m.Result, m.Error}
		}
	}
}

func (c *conn) send(session, method string, params any, ch chan reply) (int, error) {
	c.mu.Lock()
	c.next++
	id := c.next
	if ch != nil {
		c.pending[id] = ch
	}
	c.mu.Unlock()
	if params == nil {
		params = struct{}{}
	}
	raw, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return id, err
	}
	if session != "" {
		raw = append(raw[:len(raw)-1], fmt.Sprintf(`,"sessionId":%q}`, session)...)
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if _, err = c.w.Write(append(raw, 0)); err != nil {
		return id, errBrowserGone
	}
	return id, nil
}

// post sends a command and does not wait for its answer.
func (c *conn) post(session, method string, params any) { c.send(session, method, params, nil) }

func (c *conn) call(ctx context.Context, session, method string, params, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	ch := make(chan reply, 1)
	id, err := c.send(session, method, params, ch)
	if err != nil {
		return err
	}
	select {
	case r := <-ch:
		if r.Err != nil {
			return fmt.Errorf("%s: %w", method, r.Err)
		}
		if out != nil {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	case <-c.closed:
		return errBrowserGone
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("%s: %w", method, ctx.Err())
	}
}

// eval calls a JavaScript function with JSON arguments and decodes what it returns. contextID 0 is the page's own.
func (c *conn) eval(ctx context.Context, session string, contextID int, out any, fn string, args ...any) error {
	expr := "(" + fn + ")("
	for i, a := range args {
		raw, err := json.Marshal(a)
		if err != nil {
			return err
		}
		if i > 0 {
			expr += ","
		}
		expr += string(raw)
	}
	params := map[string]any{"expression": expr + ")", "awaitPromise": true, "returnByValue": true}
	if contextID != 0 {
		params["contextId"] = contextID
	}
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := c.call(ctx, session, "Runtime.evaluate", params, &r); err != nil {
		return err
	}
	if r.Exception != nil {
		return fmt.Errorf("%s %s", r.Exception.Text, r.Exception.Exception.Description)
	}
	if out == nil || len(r.Result.Value) == 0 {
		return nil
	}
	return json.Unmarshal(r.Result.Value, out)
}
