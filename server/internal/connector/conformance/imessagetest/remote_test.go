package imessagetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	ID           = imessagewire.ID
	KeepContacts = imessagewire.KeepContacts
)

var (
	ErrNoChat       = imessagewire.ErrNoChat
	ErrNoPermission = imessagewire.ErrNoPermission
	ErrOffline      = imessagewire.ErrOffline
	ErrNodeTooOld   = imessagewire.ErrNodeTooOld
)

func personKey(handle string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(handle))))
	return hex.EncodeToString(sum[:6])
}

// Remote drives the standalone extensions/imessage hub binary alongside host-owned unfiltered
// owner pages against the same scripted Mac node.
type Remote struct {
	*proc.Conn
	proc *host.Proc
	imessagewire.OwnerPages
	machineID string
	poke      func()
}

func newRemote(t *testing.T, id, name string, call imessagewire.Caller) *Remote {
	t.Helper()
	return newRemoteWithGate(t, id, name, call, nil)
}

func newRemoteWithGate(t *testing.T, id, name string, call imessagewire.Caller, handed *atomic.Bool) *Remote {
	t.Helper()
	var c *proc.Conn
	var p *host.Proc
	c, p = StartWithHandler(t, id, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "machines.status" {
			return map[string]any{"machine_id": id, "name": name, "exists": true, "online": true, "node_online": true}, nil
		}
		if method != "nodes.call" {
			return nil, &rpc.Error{Code: "unknown_method", Message: "unexpected host call " + method}
		}
		var req struct {
			Machine string          `json:"machine"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if handed != nil && !handed.Load() && req.Method != imessagewire.MethodList {
			return nil, &rpc.Error{Code: "not_handed", Message: "Hand to Persona is not on"}
		}
		var params map[string]any
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		var out json.RawMessage
		err := call(ctx, req.Method, params, &out)
		if err != nil {
			switch {
			case errors.Is(err, ErrOffline):
				return nil, &rpc.Error{Code: "offline", Message: err.Error()}
			case errors.Is(err, ErrNodeTooOld):
				return nil, &rpc.Error{Code: "unknown_method", Message: err.Error()}
			case errors.Is(err, ErrNoPermission):
				return nil, &rpc.Error{Code: "no_permission", Message: err.Error()}
			case errors.Is(err, ErrNoChat):
				return nil, &rpc.Error{Code: "no_chat", Message: err.Error()}
			}
			return nil, err
		}
		return out, nil
	})
	poke := func() { c.MachineOnline(id) }
	return &Remote{Conn: c, proc: p, OwnerPages: imessagewire.NewOwnerPages(call, poke), machineID: id, poke: poke}
}

func (r *Remote) checkSync(t *testing.T) connectorwire.Status {
	t.Helper()
	// connector.status calls Conn.Check synchronously in the standalone hub binary.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var st connectorwire.Status
	if err := r.proc.Call(ctx, "connector.status", map[string]string{"contribution": ID}, &st); err != nil {
		t.Fatalf("connector.status: %v", err)
	}
	return st
}

// node answers the connector's calls the way a Mac's node would, from list (connector.list) or with err.
type node struct {
	mu    sync.Mutex
	list  string
	err   error
	calls []string
}

func (n *node) set(list string, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.list, n.err = list, err
}

func (n *node) call(_ context.Context, method string, params, out any) error {
	raw, _ := json.Marshal(params)
	n.mu.Lock()
	n.calls = append(n.calls, method+" "+string(raw))
	list, err := n.list, n.err
	n.mu.Unlock()
	if err != nil {
		return err
	}
	switch method {
	case "connector.list":
		return json.Unmarshal([]byte(list), out)
	case "connector.chats":
		return json.Unmarshal([]byte(`{"chats":[{"id":"imessage-0123456789ab","name":"张三","members":[],"services":["iMessage"],"last":"2026-10-30T08:00:00Z"}]}`), out)
	}
	return json.Unmarshal([]byte(`{"chat":{"id":"imessage-0123456789ab","name":"张三","members":[],"services":[],"last":"2026-10-30T08:00:00Z"},"messages":[]}`), out)
}

func TestRemoteStatus(t *testing.T) {
	n := &node{list: `{"connectors":[{"id":"imessage","status":"ok","via":"ssh"}]}`}
	c := newRemote(t, "m1", "示例 Mac", n.call)
	st := c.checkSync(t)
	if st.State != connectorwire.StateOK || st.Account != "示例 Mac" || st.Via != "示例 Mac 上的「信息」" || st.LastSync.IsZero() {
		t.Errorf("ok: %+v", st)
	}

	n.set(`{"connectors":[{"id":"imessage","status":"no_permission","error":"macOS 不让 Persona 读","guide":["一","二","三"],"via":"launchd"}]}`, nil)
	st = c.checkSync(t)
	if st.State != connectorwire.StateNoPermission || len(st.Guide) != 3 || st.Account != "示例 Mac" {
		t.Errorf("no permission: %+v", st)
	}

	for err, want := range map[error]string{
		ErrOffline:             "示例 Mac 不在线",
		ErrNodeTooOld:          "示例 Mac 上的 Persona 太旧，更新后才能读「信息」",
		errors.New("whatever"): "读不了 示例 Mac 上的「信息」：whatever",
	} {
		n.set("", err)
		st = c.checkSync(t)
		if st.State != connectorwire.StateError || st.Error != want {
			t.Errorf("%v: %+v", err, st)
		}
		if len(st.Guide) != 0 {
			t.Errorf("%v: guide %v", err, st.Guide)
		}
	}
	n.set(`{"connectors":[]}`, nil)
	st = c.checkSync(t)
	if st.State != connectorwire.StateNotConfigured {
		t.Errorf("not a Mac: %+v", st)
	}
}

func TestRemoteReads(t *testing.T) {
	ctx := context.Background()
	n := &node{list: `{"connectors":[{"id":"imessage","status":"ok","via":"ssh"}]}`}
	c := newRemote(t, "m1", "示例 Mac", n.call)
	page, err := c.Chats(ctx, 20, "123.imessage-0123456789ab")
	if err != nil || len(page.Chats) != 1 || page.Chats[0].Name != "张三" {
		t.Fatalf("chats %+v %v", page, err)
	}
	if _, err := c.Messages(ctx, "imessage-0123456789ab", 30, "5.7"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`connector.chats {"before":"123.imessage-0123456789ab","id":"imessage","limit":20}`,
		`connector.older {"before":"5.7","chat":"imessage-0123456789ab","id":"imessage","limit":30}`,
	}
	n.mu.Lock()
	gotCalls := append([]string(nil), n.calls...)
	n.mu.Unlock()
	if strings.Join(gotCalls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s", strings.Join(gotCalls, "\n"))
	}

	// Only conversation ids go to the Mac.
	for _, bad := range []string{"", "+15550100", "imessage-0123", "imessage-0123456789AB", "imessage-0123456789ab/../x"} {
		if _, err := c.Messages(ctx, bad, 30, ""); !errors.Is(err, ErrNoChat) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	n.mu.Lock()
	sentCount := len(n.calls)
	n.mu.Unlock()
	if sentCount != 2 {
		t.Errorf("sent %d calls", sentCount)
	}

	// A read refused for want of permission asks the Mac again for the status (and its steps).
	checks := make(chan struct{}, 8)
	runCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c = newRemote(t, "m1", "Mac", func(_ context.Context, method string, _, out any) error {
		if method == "connector.list" {
			select {
			case checks <- struct{}{}:
			default:
			}
			return json.Unmarshal([]byte(`{"connectors":[{"id":"imessage","status":"ok"}]}`), out)
		}
		return ErrNoPermission
	})
	_ = c.checkSync(t)
	// Drain initial check(s), then trigger a permission failure on Chats which pokes MachineOnline.
	for len(checks) > 0 {
		<-checks
	}
	if _, err := c.Chats(runCtx, 20, ""); !errors.Is(err, ErrNoPermission) {
		t.Fatal(err)
	}
	select {
	case <-checks:
	case <-runCtx.Done():
		t.Fatal("status was not refreshed after permission denial")
	}
}
