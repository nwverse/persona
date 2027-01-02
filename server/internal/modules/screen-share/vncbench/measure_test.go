package main

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type failingWriter struct {
	err error
}

func (w failingWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func TestRecorderClose(t *testing.T) {
	t.Run("closes file when flush fails", func(t *testing.T) {
		f, err := os.CreateTemp(t.TempDir(), "vncrec-*")
		if err != nil {
			t.Fatalf("create temp file: %v", err)
		}
		t.Cleanup(func() { _ = f.Close() })

		flushErr := errors.New("flush failed")
		r := &recorder{
			f: f,
			w: bufio.NewWriter(failingWriter{err: flushErr}),
		}
		if _, err := r.w.WriteString("pending"); err != nil {
			t.Fatalf("buffer write: %v", err)
		}

		got := r.Close()
		if !errors.Is(got, flushErr) {
			t.Fatalf("Close() error = %v, want wrapped %v", got, flushErr)
		}
		if _, err := f.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("underlying file remained open after flush error: Write error = %v, want %v", err, os.ErrClosed)
		}
	})

	t.Run("joins flush and close errors", func(t *testing.T) {
		f, err := os.CreateTemp(t.TempDir(), "vncrec-*")
		if err != nil {
			t.Fatalf("create temp file: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("pre-close temp file: %v", err)
		}

		flushErr := errors.New("flush failed")
		r := &recorder{
			f: f,
			w: bufio.NewWriter(failingWriter{err: flushErr}),
		}
		if _, err := r.w.WriteString("pending"); err != nil {
			t.Fatalf("buffer write: %v", err)
		}

		got := r.Close()
		if !errors.Is(got, flushErr) || !errors.Is(got, os.ErrClosed) {
			t.Fatalf("Close() error = %v, want both %v and %v", got, flushErr, os.ErrClosed)
		}
	})

	t.Run("flushes and closes normally", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "rec.vncrec")
		r, err := newRecorder(path)
		if err != nil {
			t.Fatalf("newRecorder: %v", err)
		}
		r.init(4, 2, "test")
		if err := r.Close(); err != nil {
			t.Fatalf("Close() error = %v, want nil", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read recorded file: %v", err)
		}
		if string(data) != "VNCREC1 4 2\n" {
			t.Fatalf("recorded content = %q, want %q", string(data), "VNCREC1 4 2\n")
		}
		if _, err := r.f.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("underlying file remained open after Close(): Write error = %v, want %v", err, os.ErrClosed)
		}
	})
}
