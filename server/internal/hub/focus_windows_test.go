//go:build focuslab && windows

package hub

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestFocusLoopback(t *testing.T) {
	q, restart, post := newPrivateLoopback(t)
	status := `{"action":"status"}`
	v := post(roleFull, status, true)
	run := func(action, id string, ok bool) {
		body := map[string]string{"action": action, "revision": v.Revision}
		if id != "" {
			body["id"] = id
		}
		if action == "hold" {
			body["text"] = "sensitive"
		}
		payload, _ := json.Marshal(body)
		next := post(roleFull, string(payload), ok)
		if ok {
			v = next
		}
	}
	run("disable", "", true)
	if v.Enabled {
		t.Fatal("still enabled")
	}
	run("hold", "x", false)
	run("enable", "", true)
	run("hold", "m", true)
	old := fmt.Sprintf(`{"action":"release-once","id":"m","revision":"%s"}`, v.Revision)
	run("hold", "lost", true)
	post(roleFull, old, false)
	run("disable", "", false)
	run("release-once", "lost", false)
	run("cancel", "m", true)
	restart()
	v = post(roleFull, status, true)
	if len(v.Rows) != 2 || v.Rows[0].State != "cancelled" || v.Rows[1].State != "held" {
		t.Fatal(v)
	}
	run("release-once", "lost", false)
	restart()
	v = post(roleFull, status, true)
	if v.Rows[1].State != "unknown" {
		t.Fatal(v)
	}
	run("release-once", "lost", false)
	run("check", "lost", true)
	run("cancel", "lost", false)
	run("disable", "", false)
	if q.calls.Load() != 1 || v.Rows[1].State != "unknown" {
		t.Fatal("replayed")
	}
}
