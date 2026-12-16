package osproc

import (
	"fmt"
	"strings"
)

// BoundedOutput keeps the first HeadMost bytes written to it and the last TailMost; what is between is counted, not
// kept.
type BoundedOutput struct {
	HeadMost, TailMost int
	head, tail         []byte
	dropped            int64
}

func (k *BoundedOutput) Write(p []byte) (int, error) {
	n := len(p)
	if room := k.HeadMost - len(k.head); room > 0 {
		take := min(room, len(p))
		k.head = append(k.head, p[:take]...)
		p = p[take:]
	}
	if len(k.tail)+len(p) > 2*k.TailMost { // slide now and then, not on every write
		cut := max(0, len(k.tail)+len(p)-k.TailMost)
		if cut >= len(k.tail) {
			k.dropped += int64(len(k.tail))
			cut -= len(k.tail)
			k.tail = k.tail[:0]
			k.dropped += int64(cut)
			p = p[cut:]
		} else {
			k.dropped += int64(cut)
			k.tail = k.tail[:copy(k.tail, k.tail[cut:])]
		}
	}
	if need := len(k.tail) + len(p); need > cap(k.tail) { // doubling, up to what the tail ever holds
		grown := make([]byte, len(k.tail), min(max(need, 2*cap(k.tail), 4<<10), 2*k.TailMost))
		copy(grown, k.tail)
		k.tail = grown
	}
	k.tail = append(k.tail, p...)
	return n, nil
}

// String is what was kept, with a line saying how much was left out between the start and the end.
func (k *BoundedOutput) String() string {
	tail, dropped := k.tail, k.dropped
	if len(tail) > k.TailMost {
		dropped += int64(len(tail) - k.TailMost)
		tail = tail[len(tail)-k.TailMost:]
	}
	gap := ""
	if dropped > 0 {
		gap = fmt.Sprintf("\n… (%d bytes left out)\n", dropped)
	}
	var b strings.Builder
	b.Grow(len(k.head) + len(gap) + len(tail))
	b.Write(k.head)
	b.WriteString(gap)
	b.Write(tail)
	return b.String()
}
