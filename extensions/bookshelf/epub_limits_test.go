package main

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

// spoofZipUncompressedSize patches the Central Directory (and local header when
// no data descriptor is used) so zip.NewReader reports fakeSize for targetName
// while the compressed deflate stream still expands to its real payload.
func spoofZipUncompressedSize(t *testing.T, raw []byte, targetName string, fakeSize uint32) []byte {
	t.Helper()
	out := append([]byte(nil), raw...)

	eocd := bytes.LastIndex(out, []byte("PK\x05\x06"))
	if eocd < 0 || eocd+22 > len(out) {
		t.Fatalf("missing EOCD in test zip")
	}
	cdSize := int(binary.LittleEndian.Uint32(out[eocd+12 : eocd+16]))
	cdOffset := int(binary.LittleEndian.Uint32(out[eocd+16 : eocd+20]))
	if cdOffset < 0 || cdOffset+cdSize > len(out) {
		t.Fatalf("invalid CD range: offset=%d size=%d len=%d", cdOffset, cdSize, len(out))
	}

	patched := false
	for pos := cdOffset; pos < cdOffset+cdSize; {
		if pos+46 > len(out) || !bytes.Equal(out[pos:pos+4], []byte("PK\x01\x02")) {
			t.Fatalf("corrupt CD entry at %d", pos)
		}
		nameLen := int(binary.LittleEndian.Uint16(out[pos+28 : pos+30]))
		extraLen := int(binary.LittleEndian.Uint16(out[pos+30 : pos+32]))
		commentLen := int(binary.LittleEndian.Uint16(out[pos+32 : pos+34]))
		name := string(out[pos+46 : pos+46+nameLen])
		if name == targetName {
			binary.LittleEndian.PutUint32(out[pos+24:pos+28], fakeSize)
			lhOff := int(binary.LittleEndian.Uint32(out[pos+42 : pos+46]))
			if lhOff+30 <= len(out) && bytes.Equal(out[lhOff:lhOff+4], []byte("PK\x03\x04")) {
				flags := binary.LittleEndian.Uint16(out[lhOff+6 : lhOff+8])
				if flags&0x08 == 0 {
					binary.LittleEndian.PutUint32(out[lhOff+22:lhOff+26], fakeSize)
				}
			}
			patched = true
		}
		pos += 46 + nameLen + extraLen + commentLen
	}
	if !patched {
		t.Fatalf("target entry %q not found in test zip", targetName)
	}

	zr, err := zip.NewReader(bytes.NewReader(out), int64(len(out)))
	if err != nil {
		t.Fatalf("zip.NewReader after spoof: %v", err)
	}
	for _, f := range zr.File {
		if f.Name == targetName {
			if f.UncompressedSize64 != uint64(fakeSize) {
				t.Fatalf("spoof failed for %q: got UncompressedSize64=%d, want %d", targetName, f.UncompressedSize64, fakeSize)
			}
			return out
		}
	}
	t.Fatalf("target entry %q missing after spoof", targetName)
	return nil
}

// buildCustomEPUB builds a minimal valid EPUB 3 archive from custom chapters,
// spine itemrefs, and optional extra zip entries (including nav.xhtml or toc.ncx).
func buildCustomEPUB(t *testing.T, chapters map[string]string, spine []string, extras map[string]string) []byte {
	t.Helper()
	var manifest strings.Builder
	var spineXML strings.Builder
	files := map[string]string{
		"mimetype":               "application/epub+zip",
		"META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
	}
	for id, body := range chapters {
		href := id + ".xhtml"
		fmt.Fprintf(&manifest, `<item id="%s" href="%s" media-type="application/xhtml+xml"/>`, id, href)
		files["OEBPS/"+href] = body
	}
	for _, id := range spine {
		fmt.Fprintf(&spineXML, `<itemref idref="%s"/>`, id)
	}
	for name, body := range extras {
		files[name] = body
	}
	if _, hasNav := files["OEBPS/nav.xhtml"]; hasNav {
		manifest.WriteString(`<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>`)
	}
	if _, hasNCX := files["OEBPS/toc.ncx"]; hasNCX {
		manifest.WriteString(`<item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/>`)
	}
	files["OEBPS/content.opf"] = fmt.Sprintf(`<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="id">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Test Book</dc:title><dc:creator>Test Author</dc:creator></metadata>
<manifest>%s</manifest>
<spine>%s</spine>
</package>`, manifest.String(), spineXML.String())
	return zipOf(t, files)
}

func makeChapterHTML(title string, payloadBytes int) string {
	prefix := fmt.Sprintf(`<html><body><h1>%s</h1><p>`, title)
	suffix := `</p></body></html>`
	fill := payloadBytes - len(prefix) - len(suffix)
	if fill < 1 {
		fill = 1
	}
	return prefix + strings.Repeat("a", fill) + suffix
}

// countingRepeatReader emits an unbounded stream of 'a' bytes up to total and
// records how many bytes were actually pulled from it.
type countingRepeatReader struct {
	total int64
	read  int64
}

func (r *countingRepeatReader) Read(p []byte) (int, error) {
	if r.read >= r.total {
		return 0, io.EOF
	}
	rem := r.total - r.read
	n := len(p)
	if int64(n) > rem {
		n = int(rem)
	}
	for i := 0; i < n; i++ {
		p[i] = 'a'
	}
	r.read += int64(n)
	return n, nil
}

// TestReadBoundedEnforcesHardCaps verifies that readBounded rejects streams
// exceeding either the single-entry cap or remaining total budget instead of
// silently truncating, and never pulls unbounded bytes from the reader.
func TestReadBoundedEnforcesHardCaps(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		streamSize  int64
		entryMax    int64
		remaining   int64
		totalMax    int64
		wantErr     error
		maxPulled   int64
		wantDataLen int
	}{
		{
			name:        "exact_entry_limit_allowed",
			streamSize:  1024,
			entryMax:    1024,
			remaining:   4096,
			totalMax:    4096,
			maxPulled:   1024,
			wantDataLen: 1024,
		},
		{
			name:       "entry_limit_plus_one_rejected_not_truncated",
			streamSize: 1025,
			entryMax:   1024,
			remaining:  4096,
			totalMax:   4096,
			wantErr:    errEpubLimit,
			maxPulled:  1025,
		},
		{
			name:       "huge_bomb_stream_stops_at_entry_limit_plus_one",
			streamSize: 64 << 20,
			entryMax:   1024,
			remaining:  4096,
			totalMax:   4096,
			wantErr:    errEpubLimit,
			maxPulled:  1025,
		},
		{
			name:        "exact_remaining_budget_allowed",
			streamSize:  512,
			entryMax:    1024,
			remaining:   512,
			totalMax:    4096,
			maxPulled:   512,
			wantDataLen: 512,
		},
		{
			name:       "remaining_budget_plus_one_rejected_early",
			streamSize: 64 << 20,
			entryMax:   1024,
			remaining:  512,
			totalMax:   4096,
			wantErr:    errEpubLimit,
			maxPulled:  513,
		},
		{
			name:       "zero_remaining_budget_rejects_non_empty_stream",
			streamSize: 100,
			entryMax:   1024,
			remaining:  0,
			totalMax:   4096,
			wantErr:    errEpubLimit,
			maxPulled:  1,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := &countingRepeatReader{total: tc.streamSize}
			data, err := readBounded(src, "OEBPS/ch.xhtml", tc.entryMax, tc.remaining, tc.totalMax)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected %v, got dataLen=%d err=%v", tc.wantErr, len(data), err)
				}
				if src.read > tc.maxPulled {
					t.Fatalf("reader pulled %d bytes, want <= %d", src.read, tc.maxPulled)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(data) != tc.wantDataLen {
				t.Fatalf("got len %d, want %d", len(data), tc.wantDataLen)
			}
		})
	}
}

func TestParseEPUBLimitGuards(t *testing.T) {
	t.Parallel()

	tight := epubLimits{
		maxEntries:    12,
		maxEntry:      4096,
		maxTotal:      8192,
		maxSpineItems: 8,
	}

	cases := []struct {
		name      string
		build     func(t *testing.T) []byte
		limits    epubLimits
		wantLimit bool
		wantSpoof bool
	}{
		{
			name: "valid_epub3_within_limits",
			build: func(t *testing.T) []byte {
				return makeEPUB3(t)
			},
			limits: defaultEpubLimits,
		},
		{
			name: "valid_epub2_within_limits",
			build: func(t *testing.T) []byte {
				return makeEPUB2(t)
			},
			limits: defaultEpubLimits,
		},
		{
			name: "zip_entries_at_exact_limit_allowed",
			build: func(t *testing.T) []byte {
				extras := map[string]string{}
				// Base files: mimetype, container.xml, content.opf, c1.xhtml = 4 entries; add 8 extras = 12.
				for i := 0; i < 8; i++ {
					extras[fmt.Sprintf("OEBPS/extra-%d.txt", i)] = "ok"
				}
				return buildCustomEPUB(t, map[string]string{"c1": makeChapterHTML("Ch1", 64)}, []string{"c1"}, extras)
			},
			limits: tight,
		},
		{
			name: "zip_entries_exceed_limit_rejected",
			build: func(t *testing.T) []byte {
				extras := map[string]string{}
				// 4 base entries + 9 extras = 13 > 12.
				for i := 0; i < 9; i++ {
					extras[fmt.Sprintf("OEBPS/extra-%d.txt", i)] = "ok"
				}
				return buildCustomEPUB(t, map[string]string{"c1": makeChapterHTML("Ch1", 64)}, []string{"c1"}, extras)
			},
			limits:    tight,
			wantLimit: true,
		},
		{
			name: "entry_at_exact_limit_allowed",
			build: func(t *testing.T) []byte {
				return buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 4096), // exactly maxEntry
				}, []string{"c1"}, nil)
			},
			limits: tight,
		},
		{
			name: "declared_entry_too_large_not_swallowed_by_spine_loop",
			build: func(t *testing.T) []byte {
				return buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 128),
					"c2": makeChapterHTML("Ch2", 5000), // > 4096
				}, []string{"c1", "c2"}, nil)
			},
			limits:    tight,
			wantLimit: true,
		},
		{
			name: "spoofed_uncompressed_size_zero_exceeds_entry_limit",
			build: func(t *testing.T) []byte {
				raw := buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 128),
					"c2": makeChapterHTML("Ch2", 5000), // > 4096, valid c1 precedes it
				}, []string{"c1", "c2"}, nil)
				return spoofZipUncompressedSize(t, raw, "OEBPS/c2.xhtml", 0)
			},
			limits:    tight,
			wantSpoof: true,
		},
		{
			name: "spoofed_uncompressed_size_small_exceeds_entry_limit",
			build: func(t *testing.T) []byte {
				raw := buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 4097), // maxEntry + 1
				}, []string{"c1"}, nil)
				return spoofZipUncompressedSize(t, raw, "OEBPS/c1.xhtml", 16)
			},
			limits:    tight,
			wantSpoof: true,
		},
		{
			name: "spoofed_nav_exceeds_entry_limit_not_swallowed",
			build: func(t *testing.T) []byte {
				nav := `<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><body><nav epub:type="toc"><ol><li><a href="c1.xhtml">` +
					strings.Repeat("x", 5000) + `</a></li></ol></nav></body></html>`
				raw := buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 128),
				}, []string{"c1"}, map[string]string{"OEBPS/nav.xhtml": nav})
				return spoofZipUncompressedSize(t, raw, "OEBPS/nav.xhtml", 0)
			},
			limits:    tight,
			wantSpoof: true,
		},
		{
			name: "spoofed_ncx_exceeds_entry_limit_not_swallowed",
			build: func(t *testing.T) []byte {
				ncx := `<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/"><navMap><navPoint id="n1"><navLabel><text>` +
					strings.Repeat("x", 5000) + `</text></navLabel><content src="c1.xhtml"/></navPoint></navMap></ncx>`
				raw := buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 128),
				}, []string{"c1"}, map[string]string{"OEBPS/toc.ncx": ncx})
				return spoofZipUncompressedSize(t, raw, "OEBPS/toc.ncx", 0)
			},
			limits:    tight,
			wantSpoof: true,
		},
		{
			name: "declared_nav_exceeds_entry_limit_not_swallowed",
			build: func(t *testing.T) []byte {
				nav := `<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><body><nav epub:type="toc"><ol><li><a href="c1.xhtml">` +
					strings.Repeat("x", 5000) + `</a></li></ol></nav></body></html>`
				return buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 128),
				}, []string{"c1"}, map[string]string{"OEBPS/nav.xhtml": nav})
			},
			limits:    tight,
			wantLimit: true,
		},
		{
			name: "declared_ncx_exceeds_entry_limit_not_swallowed",
			build: func(t *testing.T) []byte {
				ncx := `<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/"><navMap><navPoint id="n1"><navLabel><text>` +
					strings.Repeat("x", 5000) + `</text></navLabel><content src="c1.xhtml"/></navPoint></navMap></ncx>`
				return buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 128),
				}, []string{"c1"}, map[string]string{"OEBPS/toc.ncx": ncx})
			},
			limits:    tight,
			wantLimit: true,
		},
		{
			name: "multi_chapter_total_uncompressed_exceeds_limit",
			build: func(t *testing.T) []byte {
				return buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 3000),
					"c2": makeChapterHTML("Ch2", 3000),
					"c3": makeChapterHTML("Ch3", 3000), // 9000 + metadata > 8192
				}, []string{"c1", "c2", "c3"}, nil)
			},
			limits:    tight,
			wantLimit: true,
		},
		{
			name: "multi_chapter_spoofed_headers_total_exceeds_limit",
			build: func(t *testing.T) []byte {
				raw := buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 3000),
					"c2": makeChapterHTML("Ch2", 3000),
					"c3": makeChapterHTML("Ch3", 3000),
				}, []string{"c1", "c2", "c3"}, nil)
				raw = spoofZipUncompressedSize(t, raw, "OEBPS/c1.xhtml", 0)
				raw = spoofZipUncompressedSize(t, raw, "OEBPS/c2.xhtml", 0)
				raw = spoofZipUncompressedSize(t, raw, "OEBPS/c3.xhtml", 0)
				return raw
			},
			limits:    tight,
			wantSpoof: true,
		},
		{
			name: "repeated_spine_ref_exceeds_total_limit",
			build: func(t *testing.T) []byte {
				return buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 3000),
				}, []string{"c1", "c1", "c1"}, nil) // 3 * 3000 = 9000 > 8192
			},
			limits:    tight,
			wantLimit: true,
		},
		{
			name: "repeated_spine_ref_spoofed_header_exceeds_total_limit",
			build: func(t *testing.T) []byte {
				raw := buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 3000),
				}, []string{"c1", "c1", "c1"}, nil)
				return spoofZipUncompressedSize(t, raw, "OEBPS/c1.xhtml", 0)
			},
			limits:    tight,
			wantSpoof: true,
		},
		{
			name: "spine_items_exceed_limit_rejected",
			build: func(t *testing.T) []byte {
				// 9 spine items > tight.maxSpineItems (8), even though each read is tiny.
				return buildCustomEPUB(t, map[string]string{
					"c1": makeChapterHTML("Ch1", 64),
				}, []string{"c1", "c1", "c1", "c1", "c1", "c1", "c1", "c1", "c1"}, nil)
			},
			limits:    tight,
			wantLimit: true,
		},
		{
			name: "missing_optional_spine_chapter_still_skipped",
			build: func(t *testing.T) []byte {
				// Manifest references missing.xhtml which is absent from the zip; valid c1 should still parse.
				files := map[string]string{
					"mimetype":               "application/epub+zip",
					"META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf"/></rootfiles></container>`,
					"OEBPS/content.opf": `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Partial</dc:title></metadata>
<manifest><item id="missing" href="missing.xhtml" media-type="application/xhtml+xml"/><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/></manifest>
<spine><itemref idref="missing"/><itemref idref="c1"/></spine></package>`,
					"OEBPS/c1.xhtml": makeChapterHTML("Ch1", 128),
				}
				return zipOf(t, files)
			},
			limits: tight,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := tc.build(t)
			book, err := parseEPUB(bytes.NewReader(raw), int64(len(raw)), tc.limits)
			if tc.wantLimit {
				if !errors.Is(err, errEpubLimit) {
					t.Fatalf("expected errEpubLimit, got book=%+v err=%v", book, err)
				}
				return
			}
			if tc.wantSpoof {
				if !errors.Is(err, errEpubLimit) && !errors.Is(err, zip.ErrFormat) {
					t.Fatalf("expected errEpubLimit or zip.ErrFormat for spoofed entry, got book=%+v err=%v", book, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if book == nil || len(book.Chapters) == 0 {
				t.Fatalf("expected non-empty parsed book, got %+v", book)
			}
		})
	}
}

func TestEpubMetaLimitGuards(t *testing.T) {
	t.Parallel()

	tight := epubLimits{
		maxEntries:    6,
		maxEntry:      1024,
		maxTotal:      1536,
		maxSpineItems: 8,
	}

	cases := []struct {
		name      string
		build     func(t *testing.T) []byte
		limits    epubLimits
		wantLimit bool
		wantSpoof bool
	}{
		{
			name: "valid_meta_allowed",
			build: func(t *testing.T) []byte {
				return makeEPUB3(t)
			},
			limits: defaultEpubLimits,
		},
		{
			name: "entries_exceed_limit",
			build: func(t *testing.T) []byte {
				extras := map[string]string{}
				for i := 0; i < 4; i++ {
					extras[fmt.Sprintf("OEBPS/e%d.txt", i)] = "x"
				}
				return buildCustomEPUB(t, map[string]string{"c1": makeChapterHTML("Ch1", 64)}, []string{"c1"}, extras)
			},
			limits:    tight,
			wantLimit: true,
		},
		{
			name: "spoofed_container_exceeds_entry_limit",
			build: func(t *testing.T) []byte {
				pad := strings.Repeat(" ", 1200)
				files := map[string]string{
					"mimetype":               "application/epub+zip",
					"META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><!--` + pad + `--><rootfiles><rootfile full-path="OEBPS/content.opf"/></rootfiles></container>`,
					"OEBPS/content.opf":      `<package xmlns="http://www.idpf.org/2007/opf"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>T</dc:title></metadata></package>`,
				}
				raw := zipOf(t, files)
				return spoofZipUncompressedSize(t, raw, "META-INF/container.xml", 0)
			},
			limits:    tight,
			wantSpoof: true,
		},
		{
			name: "spoofed_opf_exceeds_entry_limit",
			build: func(t *testing.T) []byte {
				pad := strings.Repeat(" ", 1200)
				files := map[string]string{
					"mimetype":               "application/epub+zip",
					"META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf"/></rootfiles></container>`,
					"OEBPS/content.opf":      `<package xmlns="http://www.idpf.org/2007/opf"><!--` + pad + `--><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>T</dc:title></metadata></package>`,
				}
				raw := zipOf(t, files)
				return spoofZipUncompressedSize(t, raw, "OEBPS/content.opf", 0)
			},
			limits:    tight,
			wantSpoof: true,
		},
		{
			name: "container_plus_opf_exceeds_total_limit",
			build: func(t *testing.T) []byte {
				files := map[string]string{
					"mimetype":               "application/epub+zip",
					"META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><!--` + strings.Repeat(" ", 800) + `--><rootfiles><rootfile full-path="OEBPS/content.opf"/></rootfiles></container>`,
					"OEBPS/content.opf":      `<package xmlns="http://www.idpf.org/2007/opf"><!--` + strings.Repeat(" ", 800) + `--><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>T</dc:title></metadata></package>`,
				}
				return zipOf(t, files)
			},
			limits:    tight,
			wantLimit: true,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := tc.build(t)
			title, _, err := epubMeta(bytes.NewReader(raw), int64(len(raw)), tc.limits)
			if tc.wantLimit {
				if !errors.Is(err, errEpubLimit) {
					t.Fatalf("expected errEpubLimit, got title=%q err=%v", title, err)
				}
				return
			}
			if tc.wantSpoof {
				if !errors.Is(err, errEpubLimit) && !errors.Is(err, zip.ErrFormat) {
					t.Fatalf("expected errEpubLimit or zip.ErrFormat, got title=%q err=%v", title, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if title == "" {
				t.Fatal("expected non-empty title")
			}
		})
	}
}

// TestParseEPUBDefaultLimitsRealZipBomb exercises the exported ParseEPUB and
// EpubMeta entry points against real high-compression zip-bomb payloads using
// production default limits.
func TestParseEPUBDefaultLimitsRealZipBomb(t *testing.T) {
	t.Run("spoofed_33MiB_chapter_rejected", func(t *testing.T) {
		raw := buildCustomEPUB(t, map[string]string{
			"c1": makeChapterHTML("Bomb", maxEntry+(1<<20)),
		}, []string{"c1"}, nil)
		raw = spoofZipUncompressedSize(t, raw, "OEBPS/c1.xhtml", 0)
		if _, err := ParseEPUB(bytes.NewReader(raw), int64(len(raw))); !errors.Is(err, errEpubLimit) && !errors.Is(err, zip.ErrFormat) {
			t.Fatalf("expected errEpubLimit or zip.ErrFormat for spoofed 33 MiB chapter, got %v", err)
		}
	})

	t.Run("repeated_30MiB_spine_ref_exceeds_128MiB_total", func(t *testing.T) {
		// Pad inside an XML comment so each decompression is a real 30 MiB
		// chapter without spending 30+ seconds running cleanParagraph under -race.
		body := `<html><body><!--` + strings.Repeat("a", 30<<20) + `--><h1>Big</h1><p>hi</p></body></html>`
		raw := buildCustomEPUB(t, map[string]string{
			"c1": body,
		}, []string{"c1", "c1", "c1", "c1", "c1"}, nil) // 5 * 30 MiB = 150 MiB > 128 MiB
		if _, err := ParseEPUB(bytes.NewReader(raw), int64(len(raw))); !errors.Is(err, errEpubLimit) {
			t.Fatalf("expected errEpubLimit for repeated 30 MiB spine refs, got %v", err)
		}
	})

	t.Run("too_many_spine_items_rejected", func(t *testing.T) {
		spine := make([]string, maxSpineItems+1)
		for i := range spine {
			spine[i] = "c1"
		}
		raw := buildCustomEPUB(t, map[string]string{
			"c1": makeChapterHTML("Tiny", 64),
		}, spine, nil)
		if _, err := ParseEPUB(bytes.NewReader(raw), int64(len(raw))); !errors.Is(err, errEpubLimit) {
			t.Fatalf("expected errEpubLimit for %d spine items, got %v", len(spine), err)
		}
	})

	t.Run("too_many_zip_entries_rejected", func(t *testing.T) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for i := 0; i <= maxEpubEntries; i++ {
			if _, err := zw.CreateHeader(&zip.FileHeader{
				Name:   fmt.Sprintf("f/%d", i),
				Method: zip.Store,
			}); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		raw := buf.Bytes()
		if _, err := ParseEPUB(bytes.NewReader(raw), int64(len(raw))); !errors.Is(err, errEpubLimit) {
			t.Fatalf("ParseEPUB: expected errEpubLimit for %d zip entries, got %v", maxEpubEntries+1, err)
		}
		if _, _, err := EpubMeta(bytes.NewReader(raw), int64(len(raw))); !errors.Is(err, errEpubLimit) {
			t.Fatalf("EpubMeta: expected errEpubLimit for %d zip entries, got %v", maxEpubEntries+1, err)
		}
	})
}
