package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
)

const (
	// autoMemoryLine and noAutoMemoryLine are the instructions' memory line with assistant.auto_memory on (the
	// default, in the goldens) and off (#31570).
	autoMemoryLine   = "- 记住用户的偏好和长期有用的事实（auto memory）：用户纠正你、告诉你习惯、你踩坑找到正确做法时，写进记忆；用户能在 App 里看到和修改。\n"
	noAutoMemoryLine = "- Do not write memory: auto memory is off. When the user states a lasting preference or corrects how you work, propose adding it to the user's own collaboration rules instead (the user says where those live in Settings › Assistant › About me, or in their configuration).\n"
)

// With manager.json's assistant.auto_memory false the instructions differ from the default in the memory line alone,
// and every machine's node configuration says so, the assistant's own and another computer's.
func TestAutoMemoryOffSwapsTheMemoryLineAndReachesTheNodes(t *testing.T) {
	ctx := context.Background()
	f := claudeMDHub(Device{ID: "server", Name: "服务器", Kind: "local"})
	s := newTestService(t, f)
	s.knowledge = newKnowledge(s, &knowledge.Options{Dir: "<hub>/data"})
	on := s.claudeMD(ctx, "server", false)
	if strings.Count(on, autoMemoryLine) != 1 || strings.Contains(on, noAutoMemoryLine) {
		t.Fatal("the default instructions lost the memory line")
	}

	f.hello.Assistant.AutoMemoryOff = true
	off := s.claudeMD(ctx, "server", false)
	if want := strings.Replace(on, autoMemoryLine, noAutoMemoryLine, 1); off != want {
		t.Fatalf("with auto memory off the instructions changed beyond the memory line:\n%s", off)
	}

	p, _, ph, _ := privacyService(t)
	ph.hello.Assistant.AutoMemoryOff = true
	for _, machine := range []string{"server", "other"} {
		cfg, err := p.assistantLark(ctx, machine)
		if err != nil || !cfg.AutoMemoryOff {
			t.Fatalf("%s: node configuration %+v %v, want AutoMemoryOff", machine, cfg, err)
		}
	}
}
