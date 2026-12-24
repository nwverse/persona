package workspace

import (
	"context"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// packMaxAge: a folder's zip that file.pack.done never removed (the manager went away mid-way) is removed by the next
// file.pack once it is this old.
const packMaxAge = 6 * time.Hour

// RemovePack removes a folder's zip file.pack made in base, with its temporary folder; any other path is refused.
func RemovePack(base, p string) error {
	rel, err := filepath.Rel(base, filepath.Clean(p))
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if err != nil || !filepath.IsAbs(p) || len(parts) != 2 || !strings.HasPrefix(parts[0], "p-") {
		return fmt.Errorf("%s is not a zip file.pack made", p)
	}
	return os.RemoveAll(filepath.Join(base, parts[0]))
}

// CleanOldPacks removes the zips older than packMaxAge.
func CleanOldPacks(base string, now time.Time) {
	ents, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range ents {
		if info, err := e.Info(); err == nil && strings.HasPrefix(e.Name(), "p-") && now.Sub(info.ModTime()) > packMaxAge {
			_ = os.RemoveAll(filepath.Join(base, e.Name()))
		}
	}
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

// ContextReader is r until ctx ends, which stops a long read.
func ContextReader(ctx context.Context, r io.Reader) io.Reader { return contextReader{ctx: ctx, r: r} }

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

type hashingWriter struct {
	w io.Writer
	h hash.Hash
}

// HashingWriter writes to w and hashes what it wrote with h.
func HashingWriter(w io.Writer, h hash.Hash) io.Writer { return hashingWriter{w: w, h: h} }

func (hw hashingWriter) Write(p []byte) (int, error) {
	n, err := hw.w.Write(p)
	hw.h.Write(p[:n])
	return n, err
}
