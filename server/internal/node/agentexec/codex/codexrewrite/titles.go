package codexrewrite

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
)

const maxThreadTitleLine = 1 << 20

// ReadThreadTitleIndex parses Codex's session_index.jsonl, returning each
// thread's latest title and any earlier titles it had before being renamed.
func ReadThreadTitleIndex(path string, open func(string) (*os.File, error)) (map[string]string, map[string][]string) {
	titles, former := map[string]string{}, map[string][]string{}
	if open == nil {
		open = os.Open
	}
	f, err := open(path)
	if err != nil {
		return titles, former
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 64<<10)
	var buf []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		if !errors.Is(err, bufio.ErrBufferFull) {
			if err != nil && !errors.Is(err, io.EOF) {
				return titles, former
			}
			if len(chunk) > 0 {
				recordThreadTitleLine(chunk, titles, former)
			}
			if errors.Is(err, io.EOF) {
				return titles, former
			}
			continue
		}
		// Line exceeds reader buffer: assemble up to maxThreadTitleLine,
		// otherwise drain until the next newline without retaining more bytes.
		buf = append(buf[:0], chunk...)
		tooLong := len(buf) > maxThreadTitleLine
		for errors.Is(err, bufio.ErrBufferFull) {
			chunk, err = reader.ReadSlice('\n')
			if tooLong {
				continue
			}
			part := chunk
			if err == nil {
				part = bytes.TrimSuffix(chunk, []byte("\n"))
			}
			if len(buf)+len(part) > maxThreadTitleLine {
				buf = buf[:0]
				tooLong = true
				continue
			}
			buf = append(buf, part...)
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return titles, former
		}
		if !tooLong && len(buf) > 0 {
			recordThreadTitleLine(buf, titles, former)
		}
		if errors.Is(err, io.EOF) {
			return titles, former
		}
	}
}

func recordThreadTitleLine(line []byte, titles map[string]string, former map[string][]string) {
	var e struct {
		ID   string `json:"id"`
		Name string `json:"thread_name"`
	}
	if json.Unmarshal(line, &e) == nil && e.ID != "" && strings.TrimSpace(e.Name) != "" {
		name := strings.TrimSpace(e.Name)
		if last, ok := titles[e.ID]; ok && last != name {
			former[e.ID] = append(former[e.ID], last)
		}
		titles[e.ID] = name
	}
}
