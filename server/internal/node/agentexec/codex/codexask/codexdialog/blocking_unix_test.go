//go:build unix

package codexdialog

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestCodexStatusKeepsBlockedOnFirstSlowCardRead(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	var cards Cards
	result := make(chan bool, 1)
	go func() { result <- cards.HasBlockingAsk("slow", fifo) }()
	t.Cleanup(func() {
		f, err := os.OpenFile(fifo, os.O_RDWR, 0)
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		tail := cards.tail("slow", fifo)
		tail.mu.Lock()
		tail.mu.Unlock() // the pending OS read finished before the directory goes away
	})
	select {
	case blocked := <-result:
		if !blocked {
			t.Fatal("an unread rollout cleared the blocked state")
		}
	case <-time.After(time.Second):
		t.Fatal("the status check waited for the filesystem")
	}
}
