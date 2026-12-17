package codexdesktop

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/nwverse/persona/server/internal/proto"
)

// ReadBoundedLine reads one newline-delimited line up to maxLen bytes. Lines
// exceeding maxLen (large tool outputs or base64 blobs) are drained to the next
// newline in O(1) memory and reported as skipped without losing the exact byte
// count or following lines.
func ReadBoundedLine(r *bufio.Reader, maxLen int, buf *[]byte) (line []byte, n int64, skipped, eof bool, err error) {
	var multi bool
	for {
		frag, rerr := r.ReadSlice('\n')
		n += int64(len(frag))
		switch {
		case skipped:
			// Already draining an overlong line; discard bytes until newline or EOF.
		case rerr == nil && !multi:
			if len(frag) > maxLen {
				return nil, n, true, false, nil
			}
			return frag, n, false, false, nil
		case rerr == io.EOF && !multi:
			if len(frag) > maxLen {
				return nil, n, true, true, nil
			}
			return frag, n, false, true, nil
		default:
			if !multi {
				*buf = (*buf)[:0]
				multi = true
			}
			if len(*buf)+len(frag) > maxLen {
				*buf = (*buf)[:0]
				skipped = true
			} else {
				*buf = append(*buf, frag...)
			}
		}
		if rerr == nil {
			if skipped {
				return nil, n, true, false, nil
			}
			return *buf, n, false, false, nil
		}
		if errors.Is(rerr, bufio.ErrBufferFull) {
			continue
		}
		if rerr == io.EOF {
			if skipped {
				return nil, n, true, true, nil
			}
			return *buf, n, false, true, nil
		}
		return nil, n, false, false, rerr
	}
}

// TurnLineStatus classifies one rollout line as a task boundary, returning
// proto.StatusWorking for task_started and proto.StatusDone for
// task_complete/turn_aborted. It returns ("", false) for every other line.
func TurnLineStatus(line []byte) (string, bool) {
	if !bytes.Contains(line, []byte(`"event_msg"`)) ||
		(!bytes.Contains(line, []byte(`"task_started"`)) &&
			!bytes.Contains(line, []byte(`"task_complete"`)) &&
			!bytes.Contains(line, []byte(`"turn_aborted"`))) {
		return "", false
	}
	var e struct {
		Type    string `json:"type"`
		Payload struct {
			Type string `json:"type"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &e) != nil || e.Type != "event_msg" {
		return "", false
	}
	switch e.Payload.Type {
	case "task_started":
		return proto.StatusWorking, true
	case "task_complete", "turn_aborted":
		return proto.StatusDone, true
	}
	return "", false
}
