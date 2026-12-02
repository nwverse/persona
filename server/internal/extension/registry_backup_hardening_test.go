package extension

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func setupBackupRestoreFixture(t *testing.T) (*Registry, string, string) {
	t.Helper()
	r := NewRegistry(t.TempDir(), nil, nil, 1)
	data := r.DataDir("example")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "keep"), []byte("as is"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(r.BackupDir("example"), 0o700); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(r.BackupDir("example"), "20261124T182400.000000000Z-1.0.0.tar.gz")
	return r, data, archive
}

func assertKeepUnchanged(t *testing.T, data string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(data, "keep"))
	if err != nil || string(b) != "as is" {
		t.Fatalf("existing data modified: %q %v", b, err)
	}
}

func writeCustomBackupTarGz(t *testing.T, path string, write func(tw *tar.Writer, gz *gzip.Writer)) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	write(tw, gz)
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreDataRefusesEscapingSymlinks(t *testing.T) {
	cases := []struct {
		name  string
		write func(tw *tar.Writer)
	}{
		{
			name: "absolute_symlink",
			write: func(tw *tar.Writer) {
				_ = tw.WriteHeader(&tar.Header{Name: "leak", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Mode: 0o777})
			},
		},
		{
			name: "relative_parent_symlink",
			write: func(tw *tar.Writer) {
				_ = tw.WriteHeader(&tar.Header{Name: "sub/leak", Typeflag: tar.TypeSymlink, Linkname: "../../outside", Mode: 0o777})
			},
		},
		{
			name: "chained_symlink_escape",
			write: func(tw *tar.Writer) {
				_ = tw.WriteHeader(&tar.Header{Name: "a/", Typeflag: tar.TypeDir, Mode: 0o700})
				_ = tw.WriteHeader(&tar.Header{Name: "a/up", Typeflag: tar.TypeSymlink, Linkname: "..", Mode: 0o777})
				_ = tw.WriteHeader(&tar.Header{Name: "escape", Typeflag: tar.TypeSymlink, Linkname: "a/up/..", Mode: 0o777})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, data, archive := setupBackupRestoreFixture(t)
			writeCustomBackupTarGz(t, archive, func(tw *tar.Writer, _ *gzip.Writer) {
				tc.write(tw)
				_ = tw.Close()
			})
			if err := r.RestoreData("example", archive); err == nil {
				t.Fatalf("RestoreData accepted %s, want error", tc.name)
			}
			assertKeepUnchanged(t, data)
		})
	}
}

func TestRestoreDataVerifiesGzipTrailerAndRejectsPostEOFBomb(t *testing.T) {
	t.Run("corrupted_gzip_trailer", func(t *testing.T) {
		r, data, _ := setupBackupRestoreFixture(t)
		backup, _, err := r.BackupData("example", "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(backup)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) < 8 {
			t.Fatalf("backup unexpectedly short: %d", len(raw))
		}
		// Flip a bit in the gzip CRC32 trailer (last 8 bytes are CRC32 + ISIZE).
		raw[len(raw)-6] ^= 0xff
		if err := os.WriteFile(backup, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := r.RestoreData("example", backup); err == nil {
			t.Fatal("RestoreData accepted backup with corrupted gzip CRC32 trailer")
		}
		assertKeepUnchanged(t, data)
	})

	t.Run("post_tar_eof_decompression_bomb", func(t *testing.T) {
		r, data, archive := setupBackupRestoreFixture(t)
		writeCustomBackupTarGz(t, archive, func(tw *tar.Writer, gz *gzip.Writer) {
			_ = tw.WriteHeader(&tar.Header{Name: "ok.txt", Typeflag: tar.TypeReg, Mode: 0o600, Size: 2})
			_, _ = tw.Write([]byte("ok"))
			_ = tw.Close()
			// Append 2 MiB of compressed zeros after the tar EOF marker.
			zeros := make([]byte, 64<<10)
			for range 32 {
				_, _ = gz.Write(zeros)
			}
		})
		if err := r.RestoreData("example", archive); err == nil {
			t.Fatal("RestoreData accepted backup with >1 MiB post-EOF gzip padding bomb")
		}
		assertKeepUnchanged(t, data)
	})
}

func TestRestoreDataRejectsOversizedTarEntryBeforeExtracting(t *testing.T) {
	r, data, archive := setupBackupRestoreFixture(t)

	// Build a minimal valid 512-byte ustar header claiming a 2 GiB file without writing 2 GiB.
	var hdr [512]byte
	copy(hdr[0:100], "bomb.bin")
	copy(hdr[100:108], "0000600\x00")
	copy(hdr[108:116], "0000000\x00")
	copy(hdr[116:124], "0000000\x00")
	copy(hdr[124:136], fmt.Sprintf("%011o\x00", int64(2<<30)))
	copy(hdr[136:148], "00000000000\x00")
	for i := 148; i < 156; i++ {
		hdr[i] = ' '
	}
	hdr[156] = tar.TypeReg
	copy(hdr[257:263], "ustar\x00")
	copy(hdr[263:265], "00")
	var sum int
	for _, b := range hdr {
		sum += int(b)
	}
	copy(hdr[148:156], fmt.Sprintf("%06o\x00 ", sum))

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write(hdr[:])
	_, _ = gz.Write(make([]byte, 512))
	_ = gz.Close()
	if err := os.WriteFile(archive, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	err := r.RestoreData("example", archive)
	if err == nil {
		t.Fatal("RestoreData accepted 2 GiB tar entry, want size limit error")
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("RestoreData tried to extract 2 GiB entry until EOF instead of rejecting by size budget: %v", err)
	}
	assertKeepUnchanged(t, data)
}
