package codehandoff

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

	wire "github.com/nwverse/persona/server/internal/repositorywire"
)

// A package is a gzipped tar of numbered blobs ("0", "1", …) in the order its list names them, then the list itself.
// No path is an archive name, so unpacking cannot be led anywhere: only a checked list turns a number into a path.

const (
	listName    = "list.json"
	maxListSize = 16 << 20
)

type archiveWriter struct {
	file *os.File
	hash io.Writer
	sum  func() string
	size func() int64
	gz   *gzip.Writer
	tar  *tar.Writer
	next int
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

func newArchive(path string) (*archiveWriter, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	h, n := sha256.New(), &countWriter{}
	w := &archiveWriter{file: f, sum: func() string { return hex.EncodeToString(h.Sum(nil)) }, size: func() int64 { return n.n }}
	w.gz, _ = gzip.NewWriterLevel(io.MultiWriter(f, h, n), gzip.BestSpeed)
	w.tar = tar.NewWriter(w.gz)
	return w, nil
}

func (w *archiveWriter) entry(name string, data []byte) error {
	if err := w.tar.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Format: tar.FormatPAX}); err != nil {
		return err
	}
	_, err := w.tar.Write(data)
	return err
}

func (w *archiveWriter) blob(data []byte) error {
	w.next++
	return w.entry(strconv.Itoa(w.next-1), data)
}

// finish writes the list and makes the file durable.
func (w *archiveWriter) finish(list any) (size int64, sum string, err error) {
	defer w.file.Close()
	raw, err := json.Marshal(list)
	if err != nil {
		return 0, "", err
	}
	if err := errors.Join(w.entry(listName, raw), w.tar.Close(), w.gz.Close(), w.file.Sync()); err != nil {
		return 0, "", err
	}
	return w.size(), w.sum(), nil
}

func (w *archiveWriter) abort() {
	w.file.Close()
	os.Remove(w.file.Name())
}

// walkArchive calls blob for each numbered entry and returns the list's bytes. A nil blob only looks for the list. It
// unpacks at most limit bytes of files, whatever the package claims to hold, and stops with ctx.
func walkArchive(ctx context.Context, path string, limit int64, blob func(i int, size int64, r io.Reader) error) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, badPackage(err)
	}
	// Room for the list and for a tar header, its padding and a long name with each file.
	tr := tar.NewReader(&boundedReader{ctx: ctx, r: gz, left: limit + maxListSize + 4096*(wire.CodeHandoffMaxFiles+2)})
	for i := 0; ; i++ {
		h, err := tr.Next()
		if err != nil {
			return nil, badPackage(err)
		}
		if h.Typeflag != tar.TypeReg || i > wire.CodeHandoffMaxFiles {
			return nil, badPackage(errors.New("unexpected entry"))
		}
		if h.Name == listName {
			if h.Size > maxListSize {
				return nil, badPackage(errors.New("the list is too long"))
			}
			raw, err := io.ReadAll(tr)
			if err == nil && (bytes.Count(raw, []byte("{")) > 4*wire.CodeHandoffMaxFiles+16 || bytes.Count(raw, []byte(",")) > 16*wire.CodeHandoffMaxFiles+64) { // before it becomes far more memory
				err = badPackage(errors.New("the list has too many entries"))
			}
			return raw, err
		}
		if h.Size > limit {
			return nil, refuse(wire.CodeHandoffTooLarge, "a file in the package is over the size limit")
		}
		if h.Name != strconv.Itoa(i) {
			return nil, badPackage(errors.New("entries out of order"))
		}
		if blob != nil {
			if err := blob(i, h.Size, tr); err != nil {
				return nil, err
			}
		}
	}
}

type boundedReader struct {
	ctx  context.Context
	r    io.Reader
	left int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if b.left <= 0 {
		return 0, refuse(wire.CodeHandoffTooLarge, "the package unpacks to more than its limit")
	}
	n, err := b.r.Read(p[:min(int64(len(p)), b.left)])
	b.left -= int64(n)
	return n, err
}

func badPackage(err error) error {
	if refusalCode(err) != "" || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return refuse(wire.CodeHandoffMismatch, "the package does not read: %v", err)
}

// readList decodes a package's list strictly: a field this build does not know is a format it does not know.
func readList(ctx context.Context, path string, limit int64, out any) error {
	raw, err := walkArchive(ctx, path, limit, nil)
	if err != nil {
		return err
	}
	return decodeStrict(raw, out)
}

// copyBlob writes one blob to w and checks its size and hash.
func copyBlob(w io.Writer, r io.Reader, size int64, want wire.CodeHandoffFile) error {
	if size != want.Size {
		return refuse(wire.CodeHandoffMismatch, "%q does not have the size that was announced", want.Path)
	}
	h := sha256.New()
	if n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(r, size)); err != nil {
		return err
	} else if n != size {
		return badPackage(io.ErrUnexpectedEOF)
	}
	if hex.EncodeToString(h.Sum(nil)) != want.SHA256 {
		return refuse(wire.CodeHandoffMismatch, "%q does not match its hash", want.Path)
	}
	return nil
}

func hashFile(path string) (size int64, sum string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	size, err = io.Copy(h, f)
	return size, hex.EncodeToString(h.Sum(nil)), err
}

func hashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// checkIncoming proves that the received package is whole and the one that was announced.
func checkIncoming(path string, r *record, sum string) error {
	size, got, err := hashFile(path)
	if err != nil {
		return refuse(wire.CodeHandoffMismatch, "the package has not arrived")
	}
	if got != sum || got != r.InSHA256 || size != r.InSize {
		if size >= r.InSize { // all of it came and it is wrong: the next transfer starts over
			os.Remove(path)
		}
		return refuse(wire.CodeHandoffMismatch, "the package does not match the hash that was announced")
	}
	return nil
}

func decodeStrict(raw []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return badPackage(fmt.Errorf("its list: %w", err))
	}
	return nil
}
