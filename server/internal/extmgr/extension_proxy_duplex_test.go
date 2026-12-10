package extmgr

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit"
)

// A request with a body that the hub relays to an extension (a voice extension's /speak) gets the extension's whole
// answer even when the proxy's transport is slow to finish with the body. The transport reads a body up to its length
// and then once more to see it end; on a busy machine the extension's answer could come in between, and the relay
// stream's HTTP/1 server (relayServer) closed the body as the answer's first bytes went out. The second read failed, the
// transport dropped its connection to the extension and the phone heard the audio cut off. testkit.HoldBodyEnd makes
// that order certain: before the fix every request here failed.
func TestRelayedBodyOutlivesTheAnswer(t *testing.T) {
	h, _ := callerTestManager(t)
	h.routes() // the manager's routes on h.apiMux
	srv := httptest.NewUnstartedServer(nil)
	srv.Config = h.relayServer()
	srv.Config.Handler = testkit.HoldBodyEnd(srv.Config.Handler)
	srv.Start()
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	const size = 640 << 10 // more than one flush, as /speak's audio
	for i := range 3 {
		url := fmt.Sprintf("%s/api/v1/extensions/callee/stream?n=%d", srv.URL, size)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"text":"Good morning"}`))
		req.Header = relayedFromPhone(ctx, url).Header
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || err != nil || !bytes.Equal(b, relayBody(size)) {
			t.Fatalf("request %d: %d, %d of %d bytes, %v", i, res.StatusCode, len(b), size, err)
		}
	}
}
