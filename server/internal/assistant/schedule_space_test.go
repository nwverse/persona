//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"testing"
)

// An input-context preview with a topic_policy that is not one is refused as a bad request (400), not as the node's
// failure (502).
func TestTaskInputContextBadTopicPolicy(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	setTasks(s)
	for _, body := range []string{`{"topic_policy":"sometimes"}`, `{"topic_policy":1}`} {
		if w := request(s, "POST", "/api/v1/assistant/tasks/input-context", body); w.Code != 400 {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
}
