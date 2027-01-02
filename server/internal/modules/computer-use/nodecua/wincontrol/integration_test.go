package wincontrol

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modules/computer-use/nodecua"
	"github.com/nwverse/persona/server/internal/proto"
)

func callNativeControl(t *testing.T, params string) proto.PersonaControlResult {
	t.Helper()
	res, err := nodecua.NativeCall(context.Background(), json.RawMessage(params))
	if err != nil {
		t.Fatalf("NativeCall(%s): %v", params, err)
	}
	if res == nil || len(res.Output) == 0 {
		t.Fatalf("NativeCall(%s) returned no output", params)
	}
	var out proto.PersonaControlResult
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatalf("decode NativeCall(%s): %v", params, err)
	}
	return out
}

func TestNodecuaWindowsAdapterIntegration(t *testing.T) {
	platform := newFakePlatform()
	platform.setTree(treeSnapshot{
		App: "TextEdit",
		Roots: []rawNode{
			{
				Role: "password text", Name: "Password", Identifier: "pw", Value: "top-secret-password", Enabled: true,
				X: 10, Y: 20, Width: 200, Height: 30,
				Children: []rawNode{{Role: "text", Name: "child-secret", Value: "child-secret", Enabled: true}},
			},
			{Role: "push button", Name: "Save", Identifier: "save", Enabled: true, X: 10, Y: 80, Width: 80, Height: 24},
			{Role: "text", Name: "Name", Identifier: "name", Enabled: true, Focused: true, X: 10, Y: 120, Width: 200, Height: 24},
		},
	}, nil)
	nodecua.SetControlDialer(newHostWithPlatform(platform))
	t.Cleanup(func() { nodecua.SetControlDialer(nil) })

	status := callNativeControl(t, `{"tool":"status","args":{}}`)
	if !status.OK || status.Status == nil || !status.Status.Available || status.Status.Backend != backendName ||
		status.Status.ProtocolVersion != protocolVersion || status.Status.Accessibility != "granted" ||
		status.Status.DisplayBackend != "windows-uia" || status.Status.Consent != "not_required" {
		t.Fatalf("windows status = %+v", status)
	}

	lease := callNativeControl(t, `{"tool":"open_lease","args":{"session":"s1","app":"TextEdit","approval_revision":1}}`)
	if !lease.OK || lease.LeaseEpoch != 1 {
		t.Fatalf("open_lease = %+v", lease)
	}
	tree := callNativeControl(t, `{"tool":"tree","args":{"session":"s1","app":"TextEdit"}}`)
	if !tree.OK || tree.Tree == nil || len(tree.Tree.Elements) != 4 {
		t.Fatalf("tree = %+v", tree)
	}
	raw, _ := json.Marshal(tree.Tree)
	if strings.Contains(string(raw), "top-secret-password") || strings.Contains(string(raw), "child-secret") {
		t.Fatalf("integration tree leaked password text: %s", raw)
	}
	secureCount := 0
	for _, el := range tree.Tree.Elements {
		if !strings.HasPrefix(el.Ref, "e_") {
			t.Fatalf("element ref = %q", el.Ref)
		}
		if el.Secure {
			secureCount++
		}
	}
	if secureCount != 2 {
		t.Fatalf("secure elements = %d, want password node and child", secureCount)
	}

	batchParams := `{"tool":"batch","args":{"session":"s1","app":"TextEdit","batch":{` +
		`"approval_revision":1,"lease_epoch":1,"tree_revision":` + strconv.FormatInt(tree.Tree.Revision, 10) + `,"total_timeout_ms":5000,"steps":[` +
		`{"kind":"find","id":"save","query":"Save","role":"push button","timeout_ms":1000},` +
		`{"kind":"act","action":{"op":"click","ref":"$save"}},` +
		`{"kind":"assert","assertion":"exists","ref":"$save"}]}}}`
	batchRes := callNativeControl(t, batchParams)
	if !batchRes.OK || batchRes.Batch == nil || !batchRes.Batch.OK || batchRes.Batch.Halted {
		t.Fatalf("batch = %+v", batchRes)
	}
	events := strings.Join(platform.inputEvents(), " ")
	if !strings.Contains(events, "move:50,92") || !strings.Contains(events, "buttondown:left") || !strings.Contains(events, "buttonup:left") {
		t.Fatalf("batch did not click via Windows input: %s", events)
	}

	down := callNativeControl(t, `{"tool":"act","args":{"session":"s1","app":"TextEdit","lease_epoch":1,"approval_revision":1,"action":{"op":"key_down","key":"ctrl","modifiers":["ctrl"]}}}`)
	if !down.OK {
		t.Fatalf("key_down = %+v", down)
	}
	if keys, _ := platform.inputDown(); strings.Join(keys, ",") != "ctrl" {
		t.Fatalf("held keys before preempt = %v", keys)
	}
	preempt := callNativeControl(t, `{"tool":"preempt","args":{"session":"s1"}}`)
	if !preempt.OK || !preempt.SafeReleased || strings.Join(preempt.ReleasedModifiers, ",") != "ctrl" {
		t.Fatalf("preempt = %+v", preempt)
	}
	if keys, buttons := platform.inputDown(); len(keys) != 0 || len(buttons) != 0 {
		t.Fatalf("sticky input after preempt: %v %v", keys, buttons)
	}

	protectedApp := callNativeControl(t, `{"tool":"open_lease","args":{"session":"s2","app":"consent.exe","approval_revision":1}}`)
	if protectedApp.OK || protectedApp.Code != codeProtected {
		t.Fatalf("protected app open_lease = %+v", protectedApp)
	}

	platform.setScreen(screenSnapshot{
		Windows: []proto.PersonaControlScreenWindow{{AppName: "consent.exe", Title: "User Account Control", OnScreen: true}},
	}, nil)
	protectedScreen := callNativeControl(t, `{"tool":"open_lease","args":{"session":"s3","app":"TextEdit","approval_revision":2}}`)
	if protectedScreen.OK || protectedScreen.Code != codeProtected {
		t.Fatalf("protected screen open_lease = %+v", protectedScreen)
	}

	_, _ = nodecua.NativeCall(context.Background(), json.RawMessage(`{"tool":"close","args":{"session":"s3"}}`))
	if backend, ok := platform.input.(*fakeInputBackend); ok {
		backend.mu.Lock()
		closed := backend.closed
		backend.mu.Unlock()
		if !closed {
			t.Fatal("close did not close the Windows input session")
		}
	} else {
		t.Fatal("missing fake input backend")
	}
}
