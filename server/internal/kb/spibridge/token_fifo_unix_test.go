//go:build !windows

package spibridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestTokenFileRejectsFIFOAndSymlinkWithoutBlocking(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	fifoPath := filepath.Join(dir, "token.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	// Reading a FIFO with no writer must fail immediately instead of hanging forever.
	done := make(chan error, 1)
	go func() {
		_, err := readTokenFile(fifoPath)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("readTokenFile accepted a FIFO, want error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("readTokenFile blocked on FIFO with no writer")
	}

	// Symlinks to token files must also be rejected (O_NOFOLLOW).
	realToken := writeTokenFile(t, "secret-token\n")
	linkPath := filepath.Join(dir, "token.link")
	if err := os.Symlink(realToken, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := readTokenFile(linkPath); err == nil {
		t.Fatal("readTokenFile followed a symlink, want error")
	}

	// Replacing a valid token_file with a FIFO after client construction must fail closed quickly on the next call.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	swapPath := filepath.Join(dir, "swap.token")
	if err := os.WriteFile(swapPath, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	codec, err := NewBlobCodec(kbwire.SPIEndpointConfig{Endpoint: srv.URL, TokenFile: swapPath, TimeoutMS: 1000})
	if err != nil {
		t.Fatalf("NewBlobCodec: %v", err)
	}
	t.Cleanup(codec.Close)

	if err := os.Remove(swapPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(swapPath, 0o600); err != nil {
		t.Fatalf("mkfifo swap: %v", err)
	}

	callDone := make(chan error, 1)
	go func() {
		_, callErr := codec.Seal(context.Background(), kbwire.ScopePersonal, nil, []byte("data"))
		callDone <- callErr
	}()
	select {
	case err := <-callDone:
		if err == nil {
			t.Fatal("Seal succeeded after token_file was replaced by FIFO")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Seal blocked after token_file was replaced by FIFO")
	}
}
