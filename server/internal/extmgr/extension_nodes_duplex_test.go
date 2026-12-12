package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/testkit"
)

// An app's request with a body to a program on another computer gets the program's whole answer even when the
// proxy's transport is slow to finish with the body. The transport reads a body up to its length and then once more to
// see it end; the relay stream's HTTP/1 server closed the body as the answer started, the second read failed and the
// answer was cut off (#28469). testkit.HoldBodyEnd makes that order certain, on the handler relayServer serves.
func TestNodeProgramBodyOutlivesTheAnswer(t *testing.T) {
	ctx := context.Background()
	h, _ := extensionTestHub(t)
	h.routes() // the manager's routes on h.apiMux
	const size = 640 << 10
	program := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body := relayBody(size)
		w.WriteHeader(http.StatusOK)
		for len(body) > 0 {
			piece := body[:min(len(body), 16<<10)]
			body = body[len(piece):]
			if _, err := w.Write(piece); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(program.Close)
	extensionHTTPNode(t, h, "box", program.Listener.Addr().String())

	pkg := helperPackage(t)
	raw, _ := os.ReadFile(filepath.Join(pkg, extension.ManifestFile))
	_ = os.WriteFile(filepath.Join(pkg, extension.ManifestFile), []byte(strings.Replace(string(raw), `"machines": "computers"`, `"machines": "computers", "http": true`, 1)), 0o644)
	reg := h.extensions.reg
	pv, err := reg.Preview(ctx, "dir:"+pkg, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Install(ctx, pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetConfig(ctx, "example-helper", json.RawMessage(`{"computers": ["box"]}`), "test"); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewUnstartedServer(nil)
	srv.Config = h.relayServer()
	srv.Config.Handler = testkit.HoldBodyEnd(srv.Config.Handler)
	srv.Start()
	t.Cleanup(srv.Close)
	rctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	url := srv.URL + "/api/v1/plugins/example-helper/-/machines/box/stream"
	for i := range 3 {
		req, _ := http.NewRequestWithContext(rctx, http.MethodPost, url, strings.NewReader(`{"text":"Good morning"}`))
		req.Header = relayedFromPhone(rctx, url).Header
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
