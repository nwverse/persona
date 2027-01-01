package machinecards

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRemoteBrowserCookiesProjection(t *testing.T) {
	cases := []struct {
		name  string
		proto int
		caps  []string
		want  bool
	}{
		{"pre-handshake node listing the capability", 0, []string{nodeproto.RemoteBrowserCookiesV1}, false},
		{"handshake without the capability", nodeproto.Version, []string{nodeproto.PreviewURL}, false},
		{"capability advertised", nodeproto.Version, []string{nodeproto.RemoteBrowserCookiesV1}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RemoteBrowserCookies(tc.proto, tc.caps); got != tc.want {
				t.Fatalf("RemoteBrowserCookies = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("wire omits false and carries true", func(t *testing.T) {
		without, err := json.Marshal(proto.Machine{ID: "m1"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(without), "remote_browser_cookies") {
			t.Fatalf("false must be omitted: %s", without)
		}
		with, err := json.Marshal(proto.Machine{ID: "m1", RemoteBrowserCookies: true})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(with), `"remote_browser_cookies":true`) {
			t.Fatalf("true must project remote_browser_cookies: %s", with)
		}
	})
}
