package modelswitch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestReplyAfterLineScanAndBounds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	initial := `{"type":"user","message":{"role":"user","content":"hi"}}` + "\n"
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	markSize := int64(len(initial))
	scanned := markSize

	// No new bytes: no reply.
	if ReplyAfter(path, markSize, &scanned) {
		t.Fatal("unchanged file reported reply")
	}

	appendRaw := func(s string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}

	// API errors (synthetic or naming a model) and sidechain replies do not count as a real reply.
	appendRaw(`{"type":"assistant","isApiErrorMessage":true,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"err"}]}}` + "\n")
	appendRaw(`{"type":"assistant","isApiErrorMessage":true,"message":{"role":"assistant","model":"fallback-model","content":[{"type":"text","text":"err"}]}}` + "\n")
	appendRaw(`{"type":"assistant","isSidechain":true,"message":{"role":"assistant","model":"fallback-model","content":[{"type":"text","text":"side"}]}}` + "\n")
	if ReplyAfter(path, markSize, &scanned) {
		t.Fatal("API error or sidechain line counted as a real reply")
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if scanned != st.Size() {
		t.Fatalf("scanned = %d, want %d after whole non-reply lines", scanned, st.Size())
	}

	// A half-written assistant reply does not count until the newline arrives, and scanned stays at the prior offset.
	reply := `{"type":"assistant","message":{"role":"assistant","model":"configured-model","content":[{"type":"text","text":"ok"}]}}`
	half := len(reply) / 2
	beforePartial := scanned
	appendRaw(reply[:half])
	if ReplyAfter(path, markSize, &scanned) {
		t.Fatal("partial reply line ended restore mark")
	}
	if scanned != beforePartial {
		t.Fatalf("partial line advanced scanned from %d to %d", beforePartial, scanned)
	}

	// Completing the line makes ReplyAfter detect the real reply and advance scanned.
	appendRaw(reply[half:] + "\n")
	if !ReplyAfter(path, markSize, &scanned) {
		t.Fatal("completed real reply did not end restore mark")
	}

	// Truncation (size < markSize) ends the mark.
	if err := os.Truncate(path, markSize-1); err != nil {
		t.Fatal(err)
	}
	if !ReplyAfter(path, markSize, &scanned) {
		t.Fatal("truncated transcript did not end restore mark")
	}

	// Exceeding the scan bound ends the mark without claiming a reply.
	bigPath := filepath.Join(dir, "big.jsonl")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(restoreReplyScan + 10); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	bigScanned := int64(0)
	if !ReplyAfter(bigPath, 0, &bigScanned) {
		t.Fatal("oversized growth past restoreReplyScan did not end restore mark")
	}
}

func TestFallbackErrorAndErrRestoreBusyCodes(t *testing.T) {
	t.Parallel()
	if err := FallbackError(&proto.ModelRefusal{FallbackModel: "m"}, false); err != nil {
		t.Fatalf("active fallback returned error: %v", err)
	}
	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{"bgWait unknown", FallbackError(nil, true), RestoreUnknown},
		{"no fallback", FallbackError(nil, false), RestoreNothing},
		{"busy", ErrRestoreBusy(), RestoreBusy},
	} {
		re, ok := tc.err.(*rpc.Error)
		if !ok || re.Code != tc.code {
			t.Errorf("%s: got %#v, want rpc.Error code %q", tc.name, tc.err, tc.code)
		}
		if !strings.Contains(string(re.Data), `"delivered":"none"`) {
			t.Errorf("%s: data %s missing delivered=none", tc.name, re.Data)
		}
	}
}
