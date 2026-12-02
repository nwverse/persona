package hub

import (
	"errors"
	"io"
	"testing"
	"time"
)

func TestChunkedFileReaderReadSeekAndValidation(t *testing.T) {
	content := []byte("0123456789abcdef")
	var r chunkedFileReader
	fetch := func(offset int64, length int) (fileChunkPayload, error) {
		return fileChunkPayload{
			Offset:   offset,
			Size:     int64(len(content)),
			Revision: "rev-1",
			Data:     content[offset : offset+int64(length)],
		}, nil
	}

	buf := make([]byte, 6)
	n, err := r.read(buf, int64(len(content)), 4, "rev-1", nil, fetch)
	if err != nil || n != 4 || string(buf[:n]) != "0123" {
		t.Fatalf("first read = (%d, %q, %v)", n, buf[:n], err)
	}
	pos, err := r.seek(-2, io.SeekEnd, int64(len(content)))
	if err != nil || pos != 14 {
		t.Fatalf("seek = (%d, %v)", pos, err)
	}
	n, err = r.read(buf, int64(len(content)), 4, "rev-1", nil, fetch)
	if err != nil || n != 2 || string(buf[:n]) != "ef" {
		t.Fatalf("tail read = (%d, %q, %v)", n, buf[:n], err)
	}
	if _, err := r.read(buf, int64(len(content)), 4, "rev-1", nil, fetch); !errors.Is(err, io.EOF) {
		t.Fatalf("eof read err = %v, want io.EOF", err)
	}

	// Mismatched revision must fail and record readFailure.
	var bad chunkedFileReader
	_, err = bad.read(make([]byte, 4), int64(len(content)), 4, "rev-2", nil, fetch)
	if err == nil || bad.failed.Load() == nil {
		t.Fatalf("expected mismatch failure, got err=%v failed=%v", err, bad.failed.Load())
	}
}

func TestChunkedFileReaderZeroLengthReadDoesNotFetch(t *testing.T) {
	var r chunkedFileReader
	called := false
	n, err := r.read(nil, 10, 4, "rev-1", func(time.Duration, time.Time) bool { return false },
		func(int64, int) (fileChunkPayload, error) {
			called = true
			return fileChunkPayload{}, nil
		})
	if err != nil || n != 0 || called {
		t.Fatalf("zero read = (%d, %v, called=%v)", n, err, called)
	}
}
