//go:build !persona_without_voice && !persona_core_only

package all

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/modules/voice"
	"github.com/nwverse/persona/server/internal/proto"
)

// The avatar's video socket as an app reaches it (docs/assistant/voice.md 5.13 "Video socket"): through the extension
// manager's route and its proxy to the voice extension's own socket, the way the call's /ws goes, with what the hub
// leaves of the query (the hub takes its own credentials, ?token= and ?sig=, and the manager takes ?token= again).
// ?call=<ready.avatar.token> names the call and opens the socket; a ?token= never reaches the extension, so it names
// none. Neither the manager's log nor the extension's carries the call's token.
func TestAvatarVideoSocketThroughTheManager(t *testing.T) {
	logs := &lockedLog{}
	cfg, err := voice.Merge(voice.Sources{HubJSON: []byte(`{"providers":[{"id":"dev","dialect":"fake"}]}`),
		// An avatar set up whose room is nowhere: the session does not start, and the call's video socket is there all
		// the same (its video would come once the avatar is live).
		Form:             []byte(`{"avatar_url":"http://127.0.0.1:1/launch","avatar_room_url":"ws://127.0.0.1:1"}`),
		AvatarRoomAPIKey: "lk-key", AvatarRoomAPISecret: "lk-secret"})
	if err != nil || !cfg.HasAvatar() {
		t.Fatalf("config: %v, avatar %v", err, cfg.HasAvatar())
	}
	pl := voice.New(cfg, sessionHub(t).URL, "hub-token", log.New(logs, "voice: ", 0))
	// A unix socket path stays short: t.TempDir() on macOS is past the about 104 bytes bind accepts.
	dir := t.TempDir()
	if runtime.GOOS != "windows" {
		short, err := os.MkdirTemp("/tmp", "av-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(short) })
		dir = short
	}
	sock := filepath.Join(dir, "voice.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	vs := &http.Server{Handler: pl.Handler()}
	go func() { _ = vs.Serve(ln) }()
	t.Cleanup(func() { _ = vs.Close() })

	// The manager, with the extension served at its socket as a hub.json entry is (the built-in voice program is one
	// the manager starts on a socket of its own: the same proxy).
	ext := extmgr.New(extmgr.Options{Dir: t.TempDir(), Logf: func(f string, a ...any) { fmt.Fprintf(logs, "manager: "+f+"\n", a...) },
		Config: &extmgr.Config{Extensions: []extmgr.ExtensionConfig{{ID: "talk", Kind: "voice", Socket: sock}}}})
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { defer close(ran); _ = ext.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-ran })
	<-ext.Started()
	// The hub's relay: the caller it found, in the manager's headers (hub/extensions_link.go).
	mgr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(extwire.HeaderDevice, "dev_phone")
		r.Header.Set(extwire.HeaderRole, "full")
		r.Header.Set(extwire.HeaderLang, "en")
		ext.ServeHTTP(w, r)
	}))
	t.Cleanup(mgr.Close)
	base := "ws" + strings.TrimPrefix(mgr.URL, "http") + "/api/v1/extensions/talk"
	dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer dcancel()

	// The call, through the manager as an app's: its ready names the call's video socket.
	var conn *websocket.Conn
	for conn == nil { // the extension is up once the manager has seen its socket
		c, _, err := websocket.Dial(dctx, base+"/ws", nil)
		switch {
		case err == nil:
			conn = c
		case dctx.Err() != nil:
			t.Fatalf("the call's socket never opened: %v", err)
		default:
			<-time.After(20 * time.Millisecond)
		}
	}
	defer conn.CloseNow()
	if err := wsjson.Write(dctx, conn, map[string]any{"type": "start", "protocol": 2, "target": map[string]any{"machine_id": "m", "session_id": "a1"},
		"avatar": map[string]any{"video": []string{"h264"}, "audio": []string{"opus"}}}); err != nil {
		t.Fatal(err)
	}
	call := ""
	for call == "" {
		var f struct {
			Type   string `json:"type"`
			Avatar struct {
				Token string `json:"token"`
			} `json:"avatar"`
		}
		typ, b, err := conn.Read(dctx)
		if err != nil {
			t.Fatalf("no ready: %v", err)
		}
		if typ == websocket.MessageText && json.Unmarshal(b, &f) == nil && f.Type == "ready" {
			if call = f.Avatar.Token; len(call) != 32 {
				t.Fatalf("ready %s", b)
			}
		}
	}

	// ?call= names it: the socket opens, the hub's ?token= beside it dropped on the way.
	v, res, err := websocket.Dial(dctx, base+"/avatar/ws?call="+call+"&token=device-secret", nil)
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("the video socket did not open: %v", err)
	}
	_ = v.Close(websocket.StatusNormalClosure, "")

	// ?token= (what the socket was first written with) never reaches the extension: no call is named. Nor is one that
	// is not the call's.
	httpBase := mgr.URL + "/api/v1/extensions/talk/avatar/ws?"
	for _, q := range []string{"token=" + call, "call=" + strings.Repeat("0", 32), ""} {
		res, err := http.Get(httpBase + q)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.NewDecoder(res.Body).Decode(&body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNotFound || body["code"] != "avatar_not_found" {
			t.Fatalf("?%s: %d %v", q, res.StatusCode, body)
		}
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
	if strings.Contains(logs.String(), call) || strings.Contains(logs.String(), "device-secret") {
		t.Fatalf("a log carries the call's token or the credential:\n%s", logs.String())
	}
}

// sessionHub is a hub with one idle agent session (m/a1) and nothing else: enough for a call bound to it to start.
func sessionHub(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []proto.Session{{MachineID: "m", SessionID: "a1",
				Status: "idle", State: "idle", Agent: "claude", Title: "t"}}})
		case "/api/v1/machines":
			_ = json.NewEncoder(w).Encode(map[string]any{"machines": []proto.Machine{{ID: "m", Name: "box", Online: true}}})
		case "/api/v1/sessions/m/a1/items":
			_, _ = io.WriteString(w, `{"items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// lockedLog is a log written from many goroutines (and shown with VOICE_TEST_LOG).
type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if os.Getenv("VOICE_TEST_LOG") != "" {
		_, _ = os.Stderr.Write(p)
	}
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
