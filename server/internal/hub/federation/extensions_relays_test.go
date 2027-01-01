package federation

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// cloneRelayRequest must not mutate the caller's *http.Request and must normalize chunked ContentLength on the clone.
func TestCloneRelayRequestPreservesCallerRequest(t *testing.T) {
	const payload = `{"action":"save"}`
	req, _ := http.NewRequest("POST", "http://manager/api/v1/extensions/callee/-/ui/card", io.NopCloser(strings.NewReader(payload)))
	req.ContentLength = -1

	base, err := cloneRelayRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if req.GetBody != nil || req.ContentLength != -1 {
		t.Fatalf("caller request mutated: GetBody=%v ContentLength=%d", req.GetBody != nil, req.ContentLength)
	}
	if base.GetBody == nil || base.ContentLength != int64(len(payload)) {
		t.Fatalf("cloned request: GetBody=%v ContentLength=%d, want %d", base.GetBody != nil, base.ContentLength, len(payload))
	}
}

// HUB-MANAGER-RELAY-STALE-POOLED-POST (#12829). A retry body exists only for
// an eligible bounded POST and reading it leaves the first attempt identical.
func TestHubBusHistoryReplayablePost(t *testing.T) {
	for _, size := range []int{0, 1, 131, RelayRetryBodyLimit, RelayRetryBodyLimit + 1} {
		data := bytes.Repeat([]byte("f"), size)
		req := httptest.NewRequest("POST", "/extension", bytes.NewReader(data))
		req.GetBody = nil
		copy, err := cloneRelayRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(copy.Body)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatal(size, err)
		}
		if copy.GetBody != nil {
			again, err := copy.GetBody()
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(again)
			again.Close()
			if err != nil || !bytes.Equal(b, data) || size > RelayRetryBodyLimit {
				t.Fatal(size, err)
			}
		} else if size > 0 && size <= RelayRetryBodyLimit {
			t.Fatal("unwritten POST cannot replay", size)
		}
	}
}
