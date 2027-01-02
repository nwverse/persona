package metadata

import (
	"crypto/sha256"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/transcript"
)

// adoptBgScans gives n the quick metas and scans the last connection's Node handed over. Called before Serve.
func (n Reader) Adopt(c *transcriptindex.Carry[Meta, *Scan]) {
	c.Adopt(func(sc *Scan) { // each scan's lock without n.mu: n.mu is never held while taking a Scan's lock
		sc.mu.Lock()
		sc.seen.carried = true
		sc.mu.Unlock()
	}, func(metas map[string]Meta, scans map[string]*Scan) {
		n.mu.Lock()
		defer n.mu.Unlock()
		// Zero readAt so a file modified across reconnect is re-read immediately instead of hitting MinInterval.
		n.cache.Metas().MergeMissing(metas, func(m Meta) Meta { m.readAt = time.Time{}; return m })
		n.cache.Scans().MergeMissing(scans) // the new Node's own entries win
	})
}

// handOverBgScans leaves n's quick metas and scans for the next connection's Node once Serve has returned.
func (n Reader) HandOver(c *transcriptindex.Carry[Meta, *Scan]) {
	n.mu.Lock()
	defer n.mu.Unlock()
	c.HandOver(n.cache)
}

// HeadLen: how many of a transcript's first bytes a scan hashes to know the file again on the next connection.
const HeadLen = 4 << 10

// bgSeen is the file a scan read, to tell on a later connection whether the path still holds it.
type bgSeen struct {
	carried bool        // handed over from the last connection's Node and not checked since
	file    os.FileInfo // the file read, from its open handle (os.SameFile)
	headLen int64       // min(offset, HeadLen): how many of its first bytes head is of
	head    [sha256.Size]byte
}

// note records f (st its Stat) as the file a scan has read up to off. It reads the file's head only when that is not
// the same file, or the scan's offset is still within the head; a scan that goes on adds nothing to read.
func (s *bgSeen) note(f *os.File, st os.FileInfo, off int64) {
	n := min(off, HeadLen)
	if s.file != nil && os.SameFile(s.file, st) && s.headLen == n {
		return
	}
	head, ok := headSum(f, n)
	if !ok {
		s.file, s.headLen = nil, 0 // not known again: the next connection starts the scan over
		return
	}
	s.file, s.headLen, s.head = st, n, head
}

func (s *bgSeen) matches(f *os.File, st os.FileInfo, off int64) bool {
	if f == nil || st == nil || s.file == nil || !os.SameFile(s.file, st) || st.Size() < off {
		return false
	}
	head, ok := headSum(f, s.headLen)
	return ok && head == s.head
}

// checkCarried is a carried scan's first use on the new connection (caller holds sc.mu): it keeps its offset and meta
// only when f, the path opened now (st its Stat), is the file it read, not shorter than what it read, and starts with
// the same bytes. f nil: the path could not be read. A scan whose big first read still runs is checked once it is done.
func (sc *Scan) checkCarried(f *os.File, st os.FileInfo) {
	if !sc.seen.carried || sc.pending {
		return
	}
	sc.seen.carried = false
	if sc.seen.matches(f, st, sc.off) {
		return
	}
	sc.off, sc.meta, sc.seen = 0, transcript.Meta{}, bgSeen{}
}

// headSum hashes the first n bytes of f (at most HeadLen); false when f has fewer.
func headSum(f *os.File, n int64) ([sha256.Size]byte, bool) {
	var buf [HeadLen]byte
	if n > HeadLen {
		n = HeadLen
	}
	if got, _ := f.ReadAt(buf[:n], 0); int64(got) != n {
		return [sha256.Size]byte{}, false
	}
	return sha256.Sum256(buf[:n]), true
}
