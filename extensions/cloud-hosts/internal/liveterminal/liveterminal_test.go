package liveterminal

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/core"
	"github.com/nwverse/persona-extensions/extensions/cloud-hosts/internal/coretest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const token = "test-liveterminal-token-0001"

// fakeMCP is the documented MCP server with one VPS. Field names are this fake's: the documentation gives none.
type fakeMCP struct {
	mu     sync.Mutex
	read   bool // the token has the read role
	sse    bool // answers as an event stream
	state  string
	onList func() // called when vps_list is asked
	list   any    // vps_list's answer when set
	calls  []string
	keys   []string
}

func (f *fakeMCP) vps() map[string]any {
	return map[string]any{"id": "vps_1", "name": "first-box", "state": f.state, "vcpus": 2, "memoryGib": 4, "rootDiskGib": 15, "ipv6": "2001:db8::1"}
}

func (f *fakeMCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "Bearer "+token {
		w.WriteHeader(401)
		fmt.Fprint(w, `{"status":401,"code":"unauthenticated","detail":"Provide a valid bearer credential."}`)
		return
	}
	var q struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&q)
	if q.Method == "initialize" {
		w.Header().Set("Mcp-Session-Id", "s1")
	} else if r.Header.Get("Mcp-Session-Id") != "s1" {
		w.WriteHeader(400)
		return
	}
	var result any
	text := func(v any) any {
		b, _ := json.Marshal(v)
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(b)}}}
	}
	switch q.Method {
	case "notifications/initialized":
		w.WriteHeader(202)
		return
	case "initialize":
		result = map[string]any{"protocolVersion": protocolVersion}
	case "tools/list":
		var tools []any
		add := func(name string) {
			tools = append(tools, map[string]any{"name": name, "inputSchema": map[string]any{
				"properties": map[string]any{"vpsId": map[string]any{"type": "string"}, "idempotencyKey": map[string]any{"type": "string"}}}})
		}
		for _, n := range []string{"vps_list", "vps_get", "snapshot_list"} {
			add(n)
		}
		if !f.read {
			for _, n := range []string{"vps_start", "vps_stop", "vps_delete"} {
				add(n)
			}
		}
		result = map[string]any{"tools": tools}
	case "tools/call":
		f.calls = append(f.calls, q.Params.Name)
		if k, _ := q.Params.Arguments["idempotencyKey"].(string); k != "" {
			f.keys = append(f.keys, k)
		}
		id, _ := q.Params.Arguments["vpsId"].(string)
		switch {
		case q.Params.Name == "vps_list" && f.list != nil:
			result = text(f.list)
		case q.Params.Name == "vps_list":
			if f.onList != nil {
				f.onList()
			}
			result = map[string]any{"structuredContent": map[string]any{"vpss": []any{f.vps()}}}
		case id != "vps_1":
			result = map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": `{"code":"not_found","detail":"No such VPS."}`}}}
		case q.Params.Name == "vps_get":
			result = text(map[string]any{"vps": f.vps()})
		case q.Params.Name == "vps_start":
			f.state = "starting"
			result = text(map[string]any{"operation": map[string]any{"id": "op_1"}})
		case q.Params.Name == "vps_stop":
			result = map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": `{"code":"vps_busy","detail":"Busy with ` + token + `"}`}}}
		case q.Params.Name == "snapshot_list":
			result = text(map[string]any{"snapshots": []any{map[string]any{"id": "snap_1", "name": "before-migrate", "state": "ready", "createdAt": "2026-12-01T07:00:00Z"}}})
		}
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result})
	if f.sse {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\nevent: message\ndata: %s\n\n", b)
		return
	}
	w.Write(b)
}

func open(t *testing.T, f *fakeMCP, tok string) core.Adapter {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	a, err := New(Config{Tokens: tok, BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestReadRoleListsAndOffersNoPower(t *testing.T) {
	for _, sse := range []bool{false, true} {
		a := open(t, &fakeMCP{read: true, sse: sse, state: "running"}, token)
		l, problems, err := a.Instances(context.Background())
		if err != nil || len(l) != 1 || len(problems) != 0 {
			t.Fatalf("sse=%v: %v %v %v", sse, l, problems, err)
		}
		in := l[0]
		coretest.Valid(t, "cloud.instances", wire.CloudInstanceList{Instances: l})
		if in.State != wire.CloudInstanceStateRunning || in.Spec == nil || in.Spec.MemoryMb != 4096 || in.Spec.Cpu != 2 || in.Spec.DiskGb != 15 || in.PublicIps[0] != "2001:db8::1" {
			t.Errorf("instance %+v %+v", in, in.Spec)
		}
		if core.Offers(in.Actions, wire.CloudActionKindStop) || core.Offers(in.Actions, wire.CloudActionKindStart) {
			t.Errorf("a read token offers %v", in.Actions)
		}
		_, err = a.Action(context.Background(), core.Action{Ref: wire.CloudInstanceRef{Account: in.Account, ID: in.ID}, Kind: wire.CloudActionKindStop})
		if coretest.Code(err) != wire.CloudErrorCodeUnsupported {
			t.Errorf("stop with a read token: %v", err)
		}
	}
}

func TestStartStopAndSnapshots(t *testing.T) {
	f := &fakeMCP{state: "sleeping"}
	a := open(t, f, token)
	ref := wire.CloudInstanceRef{Account: core.DefaultAccount, ID: "vps_1"}
	in, err := a.Instance(context.Background(), ref)
	if err != nil || in.State != wire.CloudInstanceStateStopped || in.StateDetail == "" || !core.Offers(in.Actions, wire.CloudActionKindStart) {
		t.Fatalf("sleeping: %+v %v", in, err)
	}
	res, err := a.Action(context.Background(), core.Action{Ref: ref, Kind: wire.CloudActionKindStart, RequestID: "req-1"})
	if err != nil || res.Status != wire.CloudActionStatusAccepted {
		t.Fatalf("start: %+v %v", res, err)
	}
	if len(f.keys) != 1 || f.keys[0] != "req-1" {
		t.Errorf("idempotency keys %v", f.keys)
	}
	_, err = a.Action(context.Background(), core.Action{Ref: ref, Kind: wire.CloudActionKindStop})
	if coretest.Code(err) != wire.CloudErrorCodeInvalidState {
		t.Errorf("busy: %v", err)
	}
	coretest.NoLeak(t, err.Error(), token)
	snaps, err := a.Snapshots(context.Background(), ref)
	if err != nil || len(snaps) != 1 || snaps[0].Name != "before-migrate" || snaps[0].CreatedAt.IsZero() {
		t.Errorf("snapshots %+v %v", snaps, err)
	}
	for _, kind := range []wire.CloudActionKind{wire.CloudActionKindForceStop, wire.CloudActionKindSnapshotCreate, wire.CloudActionKindReboot} {
		if _, err := a.Action(context.Background(), core.Action{Ref: ref, Kind: kind}); coretest.Code(err) != wire.CloudErrorCodeUnsupported {
			t.Errorf("%s: %v", kind, err)
		}
	}
	if s := strings.Join(f.calls, " "); strings.Contains(s, "delete") {
		t.Errorf("calls %s", s)
	}
}

func TestFailures(t *testing.T) {
	_, _, err := open(t, &fakeMCP{}, "wrong-token").Instances(context.Background())
	if coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Errorf("wrong token: %v", err)
	}
	// A changed answer is an error, never an empty list.
	_, _, err = open(t, &fakeMCP{list: map[string]any{"machines": []any{}}}, token).Instances(context.Background())
	if coretest.Code(err) != wire.CloudErrorCodeFailed {
		t.Errorf("unknown shape: %v", err)
	}
	l, _, err := open(t, &fakeMCP{list: []any{}}, token).Instances(context.Background())
	if err != nil || len(l) != 0 {
		t.Errorf("empty: %v %v", l, err)
	}
	_, err = open(t, &fakeMCP{}, token).Instance(context.Background(), wire.CloudInstanceRef{Account: core.DefaultAccount, ID: "vps_2"})
	if coretest.Code(err) != wire.CloudErrorCodeNotFound {
		t.Errorf("gone: %v", err)
	}
	if _, err := New(Config{}); coretest.Code(err) != wire.CloudErrorCodeNotSignedIn {
		t.Errorf("no token: %v", err)
	}
}

// A slow account takes nothing from the others: each is read at the same time and is named when it fails.
func TestAccountsAreReadAtOnce(t *testing.T) {
	good := &fakeMCP{read: true, state: "running"}
	waiting, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer slow-token" {
			select {
			case <-waiting:
			default:
				close(waiting)
			}
			<-release
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		<-waiting // answered only once the slow account is being asked as well
		good.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	a, err := New(Config{Tokens: "slow=slow-token\nfast=" + token, BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	listed := make(chan struct{})
	good.onList = func() { close(listed) }
	go func() { <-listed; close(release) }() // the slow one ends only after the fast one was listed
	l, problems, err := a.Instances(context.Background())
	if err != nil || len(l) != 1 || l[0].Account != "fast" || len(problems) != 1 || problems[0] != "slow" {
		t.Fatalf("%v %v %v", l, problems, err)
	}
}
