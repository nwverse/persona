package workspace

import (
	"archive/zip"
	"context"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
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

// ZipFolder writes the folder real into zw, every entry under top: its files and folders, never through a link, and
// without what blocked names, links, special files and what cannot be read, which skip hears of. It answers how many
// files and bytes it wrote and refuses more than maxFiles or maxBytes.
func ZipFolder(ctx context.Context, zw *zip.Writer, real, top string, maxFiles int, maxBytes int64, blocked func(path, rel string) bool, skip func(rel string)) (files int, bytes int64, err error) {
	err = filepath.WalkDir(real, func(path string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		rel, _ := filepath.Rel(real, path)
		if err != nil {
			if path == real {
				return err
			}
			skip(rel)
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if path != real && blocked(path, filepath.ToSlash(rel)) {
			skip(rel)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			skip(rel)
			return nil
		}
		inZip := top
		if path != real {
			inZip = top + "/" + filepath.ToSlash(rel)
		}
		switch {
		case info.IsDir():
			hd, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			hd.Name, hd.Method = inZip+"/", zip.Store
			_, err = zw.CreateHeader(hd)
			return err
		case !info.Mode().IsRegular(): // links, sockets, devices, pipes
			skip(rel)
			return nil
		}
		if files++; files > maxFiles {
			return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d files to send", maxFiles)}
		}
		if bytes += info.Size(); bytes > maxBytes {
			return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d GB to send", maxBytes>>30)}
		}
		f, err := os.Open(path)
		if err != nil {
			files--
			bytes -= info.Size()
			skip(rel)
			return nil
		}
		defer f.Close()
		if st, err := f.Stat(); err != nil || !os.SameFile(st, info) { // replaced by something else since it was listed
			files--
			bytes -= info.Size()
			skip(rel)
			return nil
		}
		hd, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hd.Name, hd.Method = inZip, zip.Deflate
		w, err := zw.CreateHeader(hd)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, ContextReader(ctx, f))
		return err
	})
	return files, bytes, err
}
