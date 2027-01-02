//go:build linux

package nodescreen

import (
	"bytes"
	"errors"
	"testing"

	"pgregory.net/rapid"
)

// rapidRTCH264NALs builds a valid Annex B stream from generated NAL units with explicit start codes. Payloads
// contain no zero bytes so start code boundaries are unambiguous and the expected access units stay exact.
func rapidRTCH264Generate(rt *rapid.T) ([]byte, [][]byte) {
	count := rapid.IntRange(1, 8).Draw(rt, "nal_count")
	nals := make([][]byte, 0, count)
	var stream bytes.Buffer
	for i := 0; i < count; i++ {
		startCode := rapid.SampledFrom([][]byte{
			{0, 0, 1},
			{0, 0, 0, 1},
			{0, 0, 0, 0, 1},
		}).Draw(rt, "start_code")
		nalType := rapid.SampledFrom([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}).Draw(rt, "nal_type")
		nal := []byte{nalType}
		if nalType == 1 || nalType == 5 {
			switch rapid.IntRange(0, 2).Draw(rt, "slice_head") {
			case 0:
			case 1:
				nal = append(nal, 0x80)
			case 2:
				nal = append(nal, 0x10)
			}
		}
		payload := rapid.IntRange(0, 6).Draw(rt, "payload_len")
		for j := 0; j < payload; j++ {
			nal = append(nal, rapid.SampledFrom([]byte{0x02, 0x03, 0x10, 0x41, 0x65, 0x80, 0xaa, 0xff}).Draw(rt, "payload_byte"))
		}
		stream.Write(startCode)
		stream.Write(nal)
		nals = append(nals, nal)
	}
	return stream.Bytes(), nals
}

// rapidRTCH264ExpectedAUs is an independent model of the parser's access unit boundaries: an AUD starts a new
// access unit, a picture-starting slice starts a new access unit after a VCL NAL, and parameter sets start a new
// access unit after a VCL NAL. Every emitted access unit carries a four-byte start code before each NAL.
func rapidRTCH264ExpectedAUs(nals [][]byte) [][]byte {
	var units [][]byte
	var current []byte
	hasAU := false
	auHasVCL := false
	flush := func() {
		if !hasAU {
			return
		}
		units = append(units, append([]byte(nil), current...))
		current = nil
		hasAU = false
		auHasVCL = false
	}
	for _, nal := range nals {
		nalType := nal[0] & 0x1f
		if hasAU {
			boundary := false
			switch nalType {
			case 9:
				boundary = true
			case 1, 5:
				if auHasVCL {
					isZero := len(nal) >= 2 && nal[1]&0x80 != 0
					ok := len(nal) >= 2
					boundary = !ok || isZero
				}
			case 6, 7, 8:
				boundary = auHasVCL
			}
			if boundary {
				flush()
			}
		}
		current = append(current, 0, 0, 0, 1)
		current = append(current, nal...)
		hasAU = true
		if nalType == 1 || nalType == 5 {
			auHasVCL = true
		}
	}
	flush()
	return units
}

func rapidRTCH264ChunkSizes(rt *rapid.T, n int) []int {
	switch rapid.IntRange(0, 2).Draw(rt, "chunk_mode") {
	case 0:
		return []int{n}
	case 1:
		sizes := make([]int, n)
		for i := range sizes {
			sizes[i] = 1
		}
		return sizes
	default:
		return rapid.SliceOfN(rapid.IntRange(0, 17), 0, 24).Draw(rt, "chunk_sizes")
	}
}

func rapidRTCH264ParseWhole(data []byte, maxSample int) ([][]byte, error) {
	parser := newRTCH264Parser(maxSample)
	units, err := parser.Feed(data)
	if err != nil {
		return nil, err
	}
	tail, err := parser.Flush()
	if err != nil {
		return nil, err
	}
	return append(units, tail...), nil
}

func rapidRTCH264ParseChunked(data []byte, maxSample int, sizes []int) ([][]byte, error) {
	parser := newRTCH264Parser(maxSample)
	var units [][]byte
	offset := 0
	for _, size := range sizes {
		if size > len(data)-offset {
			size = len(data) - offset
		}
		got, err := parser.Feed(data[offset : offset+size])
		if err != nil {
			return units, err
		}
		units = append(units, got...)
		offset += size
	}
	if offset < len(data) {
		got, err := parser.Feed(data[offset:])
		if err != nil {
			return units, err
		}
		units = append(units, got...)
	}
	tail, err := parser.Flush()
	if err != nil {
		return units, err
	}
	return append(units, tail...), nil
}

func rapidRTCH264EqualUnits(a, b [][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

func TestRapidRTCH264ParserChunkingInvarianceAndAccessUnits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		stream, nals := rapidRTCH264Generate(rt)
		sizes := rapidRTCH264ChunkSizes(rt, len(stream))
		maxSample := 1 << 20
		want := rapidRTCH264ExpectedAUs(nals)

		whole, err := rapidRTCH264ParseWhole(stream, maxSample)
		if err != nil {
			rt.Fatalf("whole parse of %x failed: %v", stream, err)
		}
		chunked, err := rapidRTCH264ParseChunked(stream, maxSample, sizes)
		if err != nil {
			rt.Fatalf("chunked parse of %x with sizes %v failed: %v", stream, sizes, err)
		}
		if !rapidRTCH264EqualUnits(whole, want) {
			rt.Fatalf("whole parse of %x = %x, want %x", stream, whole, want)
		}
		if !rapidRTCH264EqualUnits(chunked, whole) {
			rt.Fatalf("chunked parse of %x with sizes %v = %x, want %x", stream, sizes, chunked, whole)
		}
		for i, unit := range whole {
			if len(unit) == 0 || len(unit) > maxSample {
				rt.Fatalf("unit %d of %x has length %d, want within (0, %d]", i, stream, len(unit), maxSample)
			}
		}
	})
}

func TestRapidRTCH264ParserChunkingInvarianceForArbitraryBytes(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		data := rapid.SliceOfN(rapid.SampledFrom([]byte{0, 0, 1, 2, 0x09, 0x41, 0x65, 0x67, 0x68, 0x80, 0xff}), 0, 96).Draw(rt, "data")
		sizes := rapidRTCH264ChunkSizes(rt, len(data))
		maxSample := 4096

		whole, err := rapidRTCH264ParseWhole(data, maxSample)
		if err != nil {
			rt.Fatalf("whole parse of %x failed: %v", data, err)
		}
		chunked, err := rapidRTCH264ParseChunked(data, maxSample, sizes)
		if err != nil {
			rt.Fatalf("chunked parse of %x with sizes %v failed: %v", data, sizes, err)
		}
		if !rapidRTCH264EqualUnits(chunked, whole) {
			rt.Fatalf("chunked parse of %x with sizes %v = %x, want %x", data, sizes, chunked, whole)
		}
		for i, unit := range whole {
			if len(unit) == 0 || len(unit) > maxSample {
				rt.Fatalf("unit %d of %x has length %d, want within (0, %d]", i, data, len(unit), maxSample)
			}
			if len(unit) < 4 || !bytes.Equal(unit[:4], []byte{0, 0, 0, 1}) {
				rt.Fatalf("unit %d of %x = %x, want a four-byte Annex B start code", i, data, unit)
			}
		}
	})
}

func TestRapidRTCH264ParserSampleBounds(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		stream, nals := rapidRTCH264Generate(rt)
		sizes := rapidRTCH264ChunkSizes(rt, len(stream))
		maxSample := rapid.IntRange(1, 48).Draw(rt, "max_sample")
		want := rapidRTCH264ExpectedAUs(nals)
		oversized := false
		for _, unit := range want {
			if len(unit) > maxSample {
				oversized = true
				break
			}
		}

		whole, wholeErr := rapidRTCH264ParseWhole(stream, maxSample)
		if wholeErr == nil {
			if oversized {
				rt.Fatalf("parse of %x at maxSample %d accepted units %x exceeding the bound", stream, maxSample, whole)
			}
			if !rapidRTCH264EqualUnits(whole, want) {
				rt.Fatalf("whole parse of %x at maxSample %d = %x, want %x", stream, maxSample, whole, want)
			}
		} else if !oversized || !errors.Is(wholeErr, errRTCVideoSampleTooLarge) {
			rt.Fatalf("whole parse of %x at maxSample %d error = %v, oversized=%t", stream, maxSample, wholeErr, oversized)
		}

		chunked, chunkedErr := rapidRTCH264ParseChunked(stream, maxSample, sizes)
		if (wholeErr != nil) != (chunkedErr != nil) {
			rt.Fatalf("error mismatch for %x at maxSample %d sizes %v: whole=%v chunked=%v", stream, maxSample, sizes, wholeErr, chunkedErr)
		}
		if chunkedErr != nil && !errors.Is(chunkedErr, errRTCVideoSampleTooLarge) {
			rt.Fatalf("chunked parse of %x at maxSample %d error = %v, want sample-too-large", stream, maxSample, chunkedErr)
		}
		if chunkedErr == nil && !rapidRTCH264EqualUnits(chunked, whole) {
			rt.Fatalf("chunked parse of %x at maxSample %d sizes %v = %x, want %x", stream, maxSample, sizes, chunked, whole)
		}
		for i, unit := range chunked {
			if len(unit) == 0 || len(unit) > maxSample {
				rt.Fatalf("emitted unit %d of %x at maxSample %d has length %d", i, stream, maxSample, len(unit))
			}
		}
	})
}
