package hub

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A message that the manager answered beside the conversation goes to no node, and its app is told so. Only an app that
// says it shows such an answer gets one, and a caller cannot claim it.
func TestMessageAnsweredBesideTheConversation(t *testing.T) {
	row := proto.Session{SessionID: "s1", Agent: "claude", Launcher: "claude", Cwd: "/home/me/.persona/assistant", Assistant: true, Status: proto.StatusWorking}
	for name, tc := range map[string]struct {
		features, body string
		asked, taken   bool
	}{
		"an app that shows it":  {featureAgentMessageHold + "," + featureFrontLane, `{"text":"How many?","client_msg_id":"m-1"}`, true, true},
		"an older app":          {featureAgentMessageHold, `{"text":"How many?","client_msg_id":"m-2"}`, false, false},
		"a shared page":         {featureFrontLane, `{"text":"How many?","client_msg_id":"m-3","via":"share"}`, false, false},
		"a claim of the caller": {featureAgentMessageHold, `{"text":"How many?","client_msg_id":"m-4","front_lane_taken":true}`, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			h, m, k := holdHub(t, row)
			k.answers = true
			w := sendFrom(h, m, ownerPhone, "", tc.features, "s1", "en", tc.body)
			if got := w.Code == http.StatusOK && strings.Contains(w.Body.String(), `"front_lane":"answer"`); got != tc.taken {
				t.Errorf("answer: %d %s", w.Code, w.Body)
			}
			if len(k.params) != 1 || k.params[0].FrontLane != tc.asked || k.params[0].Params["front_lane_taken"] != nil {
				t.Errorf("the manager was asked %+v", k.params)
			}
			if delivered := len(k.calls) > 0; delivered == tc.taken {
				t.Errorf("went to the node: %v", k.calls)
			}
			if !tc.taken {
				return
			}
			if again := sendFrom(h, m, ownerPhone, "", tc.features, "s1", "en", tc.body); again.Body.String() != w.Body.String() || len(k.calls) != 0 {
				t.Errorf("a retry got %d %s, %d calls", again.Code, again.Body, len(k.calls))
			}
		})
	}
}
