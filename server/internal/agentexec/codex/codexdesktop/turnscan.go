package codexdesktop

import (
	"bufio"
	"io"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexlivetools"
)

// BackwardTurnStatus scans a cold, uncompressed rollout from EOF backward for
// the latest turn boundary. It returns the resulting status (initial when no
// boundary is found) and the byte offset just past the last complete line,
// where the next forward scan resumes.
func BackwardTurnStatus(f io.ReaderAt, size int64, maxLen int, initial string) (status string, off int64) {
	status = initial
	off = codexlivetools.BackwardLines(f, 0, size, maxLen, func(line []byte) bool {
		if next, ok := TurnLineStatus(line); ok {
			status = next
			return false
		}
		return true
	})
	return status, off
}

// TurnScan accumulates the latest turn-boundary status while scanning a rollout
// forward from a saved offset (or backward from EOF). The node owns opening and
// reading the rollout; this type owns the offset and status transitions,
// including the rule that an unfinished trailing line is retried at the same
// offset once the rollout grows.
type TurnScan struct {
	status     string
	offset     int64
	compressed bool
}

// NewTurnScan starts a scan at status/offset. Compressed rollouts have no
// seekable byte offset, so their offset stays zero.
func NewTurnScan(status string, offset int64, compressed bool) *TurnScan {
	return &TurnScan{status: status, offset: offset, compressed: compressed}
}

// Step observes one bounded line from ReadBoundedLine and reports whether the
// scan must stop. A line is counted toward the offset only for uncompressed
// reads, and only complete (non-skipped) lines update the status.
func (s *TurnScan) Step(line []byte, nBytes int64, skipped, eof bool) bool {
	// An uncompressed EOF without a newline is an unfinished line: keep its
	// offset so the next pass retries it. A compressed EOF with no bytes is the
	// same signal.
	if eof && (!s.compressed || nBytes == 0) {
		return true
	}
	if !s.compressed {
		s.offset += nBytes
	}
	if !skipped {
		if next, ok := TurnLineStatus(line); ok {
			s.status = next
		}
	}
	return eof
}

// Status returns the latest classified turn status.
func (s *TurnScan) Status() string { return s.status }

// Offset returns the byte offset after the consumed complete lines.
func (s *TurnScan) Offset() int64 { return s.offset }

// Scan drains reader with bounded lines until the scan stops (an unfinished
// trailing line or EOF) or reading fails. The caller owns the reader and the
// decompression/limit setup and maps a read error to its cache policy.
func (s *TurnScan) Scan(reader *bufio.Reader, maxLen int) error {
	var lineBuf []byte
	for {
		line, nBytes, skipped, eof, err := ReadBoundedLine(reader, maxLen, &lineBuf)
		if err != nil {
			return err
		}
		if s.Step(line, nBytes, skipped, eof) {
			return nil
		}
	}
}
