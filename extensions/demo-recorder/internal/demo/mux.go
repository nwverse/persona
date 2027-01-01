package demo

import (
	"bytes"
	"encoding/binary"
	"math"
)

// sample is one encoded frame, in order; every frame lasts 1/fps seconds.
type sample struct {
	data []byte
	key  bool
}

type track struct {
	width, height int
	fps           int
	codec         string // avc1.… or vp09.…
	config        []byte // avcC contents for H.264
	fullRange     bool   // colour range the encoder used
	matrix        int    // colour matrix, as in ISO/IEC 23091-2
	samples       []sample
}

func be(vals ...any) []byte {
	var b bytes.Buffer
	for _, v := range vals {
		switch x := v.(type) {
		case []byte:
			b.Write(x)
		case string:
			b.WriteString(x)
		case int:
			binary.Write(&b, binary.BigEndian, uint32(x))
		default:
			binary.Write(&b, binary.BigEndian, x)
		}
	}
	return b.Bytes()
}

func box(name string, parts ...any) []byte {
	body := be(parts...)
	return be(len(body)+8, name, body)
}

// muxMP4 writes an H.264 track with the index first, so a player can start before it has the whole file.
func muxMP4(t track) []byte {
	const timescale = 1000
	n := len(t.samples)
	dur := int(math.Round(float64(n) * timescale / float64(t.fps)))
	mediaDur := n * 512
	matrix := be(0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000)
	var sizes, keys, mdat []byte
	nkeys := 0
	for i, s := range t.samples {
		sizes = append(sizes, be(len(s.data))...)
		if s.key {
			keys = append(keys, be(i+1)...)
			nkeys++
		}
		mdat = append(mdat, s.data...)
	}
	// Chunks of one second, so a player reads the file in small steps.
	perChunk := t.fps
	chunks := (n + perChunk - 1) / perChunk
	stsc := be(0, 1, 1, perChunk, 1)
	if last := n % perChunk; last != 0 {
		if chunks == 1 {
			stsc = be(0, 1, 1, last, 1)
		} else {
			stsc = be(0, 2, 1, perChunk, 1, chunks, last, 1)
		}
	}
	colourRange := uint8(0)
	if t.fullRange {
		colourRange = 0x80
	}
	avc1 := box("avc1", make([]byte, 6), uint16(1), make([]byte, 16), uint16(t.width), uint16(t.height),
		0x480000, 0x480000, 0, uint16(1), make([]byte, 32), uint16(24), uint16(0xffff),
		box("avcC", t.config), box("colr", "nclx", uint16(1), uint16(13), uint16(t.matrix), colourRange))
	// The container must name the same colour range as the stream, or players show washed-out or crushed colours.
	ftyp := box("ftyp", "isom", 512, "isomiso2avc1mp41")
	moov := func(base int) []byte {
		var stco []byte
		off := base
		for i, s := range t.samples {
			if i%perChunk == 0 {
				stco = append(stco, be(off)...)
			}
			off += len(s.data)
		}
		stbl := box("stbl", box("stsd", 0, 1, avc1), box("stts", 0, 1, n, 512), box("stss", 0, nkeys, keys),
			box("stsc", stsc), box("stsz", 0, 0, n, sizes), box("stco", 0, chunks, stco))
		minf := box("minf", box("vmhd", 1, make([]byte, 8)), box("dinf", box("dref", 0, 1, box("url ", 1))), stbl)
		mdia := box("mdia", box("mdhd", 0, 0, 0, t.fps*512, mediaDur, uint16(0x55c4), uint16(0)),
			box("hdlr", 0, 0, "vide", make([]byte, 12), "VideoHandler\x00"), minf)
		tkhd := box("tkhd", 3, 0, 0, 1, 0, dur, make([]byte, 8), 0, 0, matrix, t.width<<16, t.height<<16)
		mvhd := box("mvhd", 0, 0, 0, timescale, dur, 0x10000, uint16(0x100), make([]byte, 10), matrix, make([]byte, 24), 2)
		return box("moov", mvhd, box("trak", tkhd, mdia))
	}
	size := len(moov(0))
	return be(ftyp, moov(len(ftyp)+size+8), len(mdat)+8, "mdat", mdat)
}

func ebml(id []byte, body []byte) []byte {
	n := uint64(len(body)) | 1<<56 // eight-byte length
	return be(id, n, body)
}

func ebmlUint(id []byte, v uint64) []byte { return ebml(id, be(v)) }

// muxWebM writes a VP9 track with a cue for every cluster. It is used when the browser has no H.264 encoder.
func muxWebM(t track) []byte {
	ms := func(i int) uint64 { return uint64(math.Round(float64(i) * 1000 / float64(t.fps))) }
	dur := float64(len(t.samples)) * 1000 / float64(t.fps)
	info := ebml([]byte{0x15, 0x49, 0xa9, 0x66}, be(
		ebmlUint([]byte{0x2a, 0xd7, 0xb1}, 1000000),
		ebml([]byte{0x44, 0x89}, be(math.Float64bits(dur))),
		ebml([]byte{0x4d, 0x80}, []byte("demo-recorder")), ebml([]byte{0x57, 0x41}, []byte("demo-recorder"))))
	video := ebml([]byte{0xe0}, be(ebmlUint([]byte{0xb0}, uint64(t.width)), ebmlUint([]byte{0xba}, uint64(t.height))))
	tracks := ebml([]byte{0x16, 0x54, 0xae, 0x6b}, ebml([]byte{0xae}, be(
		ebmlUint([]byte{0xd7}, 1), ebmlUint([]byte{0x73, 0xc5}, 1), ebmlUint([]byte{0x83}, 1),
		ebml([]byte{0x86}, []byte("V_VP9")), ebmlUint([]byte{0x23, 0xe3, 0x83}, uint64(1e9/float64(t.fps))), video)))
	var clusters [][]byte
	var starts []uint64
	var cur []byte
	flush := func() {
		if cur != nil {
			clusters = append(clusters, ebml([]byte{0x1f, 0x43, 0xb6, 0x75}, cur))
		}
	}
	for i, s := range t.samples {
		if s.key {
			flush()
			starts = append(starts, ms(i))
			cur = ebmlUint([]byte{0xe7}, ms(i))
		}
		flags := uint8(0)
		if s.key {
			flags = 0x80
		}
		rel := int16(ms(i) - starts[len(starts)-1])
		cur = append(cur, ebml([]byte{0xa3}, be(uint8(0x81), rel, flags, s.data))...)
	}
	flush()
	cues := func(base int) []byte {
		var body []byte
		pos := base
		for i, c := range clusters {
			body = append(body, ebml([]byte{0xbb}, be(ebmlUint([]byte{0xb3}, starts[i]),
				ebml([]byte{0xb7}, be(ebmlUint([]byte{0xf7}, 1), ebmlUint([]byte{0xf1}, uint64(pos))))))...)
			pos += len(c)
		}
		return ebml([]byte{0x1c, 0x53, 0xbb, 0x6b}, body)
	}
	base := len(info) + len(tracks) + len(cues(0))
	head := ebml([]byte{0x1a, 0x45, 0xdf, 0xa3}, be(ebmlUint([]byte{0x42, 0x86}, 1), ebmlUint([]byte{0x42, 0xf7}, 1),
		ebmlUint([]byte{0x42, 0xf2}, 4), ebmlUint([]byte{0x42, 0xf3}, 8), ebml([]byte{0x42, 0x82}, []byte("webm")),
		ebmlUint([]byte{0x42, 0x87}, 4), ebmlUint([]byte{0x42, 0x85}, 2)))
	return be(head, ebml([]byte{0x18, 0x53, 0x80, 0x67}, be(info, tracks, cues(base), bytes.Join(clusters, nil))))
}
