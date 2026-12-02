package hub

import (
	"errors"
	"io"
	"sync/atomic"
	"time"
)

// readFailure records where a chunked download read failed and the underlying error.
type readFailure struct {
	at  int64
	err error
}

// fileChunkPayload holds the fields checked on each downloaded chunk before buffering bytes.
type fileChunkPayload struct {
	Offset   int64
	Size     int64
	Revision string
	Data     []byte
}

// chunkedFileReader streams a remote file via bounded chunk fetches and implements io.ReadSeeker for http.ServeContent.
type chunkedFileReader struct {
	pos    int64
	buf    []byte
	failed atomic.Pointer[readFailure]
}

func (f *chunkedFileReader) read(
	p []byte,
	size int64,
	chunkBytes int,
	revision string,
	back func(pause time.Duration, until time.Time) bool,
	fetch func(offset int64, length int) (fileChunkPayload, error),
) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if f.pos >= size {
		return 0, io.EOF
	}
	if len(f.buf) == 0 {
		offset := f.pos
		length := int(min(int64(chunkBytes), size-f.pos))
		chunk, err := fetchChunkWithRetry(offset, length, back, fetch)
		if err == nil && (chunk.Offset != offset || chunk.Size != size || chunk.Revision != revision || len(chunk.Data) != length) {
			err = errors.New("file chunk does not match the download")
		}
		if err != nil {
			f.failed.Store(&readFailure{at: offset, err: err})
			return 0, err
		}
		f.buf = chunk.Data
	}
	n := copy(p, f.buf)
	f.buf = f.buf[n:]
	f.pos += int64(n)
	return n, nil
}

func (f *chunkedFileReader) seek(offset int64, whence int, size int64) (int64, error) {
	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = f.pos + offset
	case io.SeekEnd:
		target = size + offset
	default:
		return 0, errors.New("invalid seek origin")
	}
	if target < 0 || target > size {
		return 0, errors.New("seek outside the file")
	}
	if target != f.pos {
		f.pos, f.buf = target, nil
	}
	return f.pos, nil
}

// fetchChunkWithRetry retries nodeAway errors within downloadRetryWindow using capped exponential backoff.
func fetchChunkWithRetry(
	offset int64,
	length int,
	back func(pause time.Duration, until time.Time) bool,
	fetch func(offset int64, length int) (fileChunkPayload, error),
) (fileChunkPayload, error) {
	var until time.Time
	pause := downloadRetryPoll
	for {
		c, err := fetch(offset, length)
		if err == nil || back == nil || !nodeAway(err) {
			return c, err
		}
		if until.IsZero() {
			until = time.Now().Add(downloadRetryWindow)
		}
		if !back(pause, until) {
			return fileChunkPayload{}, err
		}
		pause = min(2*pause, downloadRetryMax)
	}
}
