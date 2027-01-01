package codexdesktop

import (
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/transcript"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexlivetools"
	"github.com/nwverse/persona/server/internal/proto"
)

type codexTurnMark struct {
	size        int64
	status      string
	interrupted bool
	offset      int64
	mtime       time.Time
}

const codexDesktopTurnLineMax = 1 << 20

// codexDesktopTurnZstMax caps total decompressed bytes Scanned from a .jsonl.zst rollout.
const codexDesktopTurnZstMax = 64 << 20

// TurnStatus follows turn boundaries across the rollout. Cold uncompressed reads scan backward from EOF
// until the latest task boundary; subsequent reads scan only appended complete lines from the saved offset.
func TurnStatus(path string) string {
	s, _, _ := TurnInfo(path)
	return s
}

// TurnInfo follows turn boundaries across the rollout and reports whether the latest
// completed turn ended as interrupted (`turn_aborted`), and the size of the rollout it read: -1 when it could not. The
// cache is shared with the listing, so a caller that needs both takes them from one look.
func TurnInfo(path string) (status string, interrupted bool, read int64) {
	c, ok := codexTurnMarks.Load(path)
	var off, size int64
	var mtime time.Time
	var store bool
	status, interrupted, off, size, mtime, store = ScanRolloutTurn(
		path, ok, c.size, c.mtime, c.status, c.interrupted, c.offset,
		proto.StatusWorking, proto.StatusDone, proto.StatusUnknown,
		codexDesktopTurnLineMax, codexDesktopTurnZstMax, codexlivetools.BackwardLines, transcript.OpenRollout,
	)
	if store {
		codexTurnMarks.Store(path, codexTurnMark{size: size, status: status, interrupted: interrupted, offset: off, mtime: mtime})
	} else if size = -1; ok {
		size = c.size
	}
	return status, interrupted, size
}

type codexTurnCache struct {
	mu  sync.Mutex
	lru *lru[string, codexTurnMark]
}

func (c *codexTurnCache) Load(path string) (codexTurnMark, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lru == nil {
		return codexTurnMark{}, false
	}
	return c.lru.get(path)
}

func (c *codexTurnCache) Store(path string, mark codexTurnMark) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lru == nil {
		c.lru = newLRU[string, codexTurnMark](1024)
	}
	c.lru.put(path, mark)
}

func (c *codexTurnCache) Delete(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lru != nil {
		c.lru.delete(path)
	}
}

var codexTurnMarks codexTurnCache

func TurnRunning(path string, open bool) bool {
	if open {
		return true
	}
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	if err != nil || time.Since(st.ModTime()) >= Recent {
		return false
	}
	return TurnStatus(path) == proto.StatusWorking
}

// codexDesktopChat identifies an App chat independently of whether the App still exposes its control bus.
// An unavailable bus must not turn an App chat into a CLI session or invite a second writer.
