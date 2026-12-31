package herdr

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

func TestHerdrCoreNativeFinishedPrompt(t *testing.T) {
	hc := newFakeHC(t)
	h := hcHost(hc)
	hc.setTerminals(map[string]any{"address": "t1", "state": "finished"})
	if err := h.Prompt(context.Background(), host.PaneRef{Kind: host.HerdrCore, ID: "t1"}, "must not run"); err == nil {
		t.Fatal("sent into exited program")
	}
	if len(hc.trace("terminal.send")) != 0 {
		t.Fatal("sent after exit")
	}
}

func TestHerdrCoreNativeDialogKeys(t *testing.T) {
	hc := newFakeHC(t)
	h := hcHost(hc)
	hc.setScreen("t1", "No selected")
	hc.handle("terminal.keys", func(p map[string]any) any {
		keys := p["keys"].([]any)
		if len(keys) != 1 {
			t.Errorf("batched keys: %v", keys)
		}
		if keys[0] == "down" {
			hc.setScreen("t1", "Yes selected")
		}
		return map[string]any{}
	})
	if err := h.SendKeys(context.Background(), host.PaneRef{Kind: host.HerdrCore, ID: "t1"}, "down", "enter"); err != nil {
		t.Fatal(err)
	}
	calls := hc.trace("terminal.keys")
	if len(calls) != 2 || !strings.Contains(calls[0], `"down"`) || !strings.Contains(calls[1], `"enter"`) {
		t.Fatal(calls)
	}
}
