//go:build darwin

package nodescreen

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"testing"

	"github.com/nwverse/persona/server/internal/node/screenport"
)

// rtcDarwinBenchJPEG renders one representative preview JPEG frame for the encoder input benchmark.
func rtcDarwinBenchJPEG(b *testing.B, width, height int) []byte {
	b.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x*3 + y) & 0xff),
				G: uint8((y*5 + x/2) & 0xff),
				B: uint8((x + y*7) & 0xff),
				A: 0xff,
			})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 75}); err != nil {
		b.Fatalf("encode benchmark JPEG: %v", err)
	}
	return buf.Bytes()
}

// BenchmarkRTCDarwinFFmpegEncoderWriteFrame measures the per-frame hot path that hands a captured JPEG frame to the
// encoder stdin pipe, including the geometry check and pipe write.
func BenchmarkRTCDarwinFFmpegEncoderWriteFrame(b *testing.B) {
	const width, height = 1280, 720
	frameJPEG := rtcDarwinBenchJPEG(b, width, height)
	withRTCDarwinTestFFmpegCommand(b, rtcDarwinTestFFmpegCommand(b, "sink"))
	enc, err := startRTCDarwinFFmpeg(context.Background(), "/usr/bin/ffmpeg", rtcVideoEncoderVideoToolbox, defaultRTCVideoConfig())
	if err != nil {
		b.Fatalf("start encoder: %v", err)
	}
	defer func() {
		b.StopTimer()
		if err := enc.Close(); err != nil {
			b.Fatalf("close encoder: %v", err)
		}
	}()
	frame := screenport.PreviewVideoFrame{JPEG: frameJPEG, Width: width, Height: height}
	if err := enc.WriteFrame(frame); err != nil {
		b.Fatalf("warm-up WriteFrame: %v", err)
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(frameJPEG)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := enc.WriteFrame(frame); err != nil {
			b.Fatalf("WriteFrame %d: %v", i, err)
		}
	}
	b.StopTimer()
}

func rtcDarwinBenchAnnexBNAL(nalType byte, firstMBZero bool, payloadLen int) []byte {
	nal := make([]byte, payloadLen+2)
	nal[0] = nalType
	if firstMBZero {
		nal[1] = 0x80
	} else {
		nal[1] = 0x40
	}
	for i := 2; i < len(nal); i++ {
		// Non-zero payload bytes so no accidental start code splits the NAL.
		nal[i] = byte(1 + (i*37)%251)
	}
	return nal
}

func rtcDarwinBenchAppendNAL(buf *bytes.Buffer, nal []byte) {
	buf.Write([]byte{0, 0, 0, 1})
	buf.Write(nal)
}

// rtcDarwinBenchAnnexBStream builds an H.264 Annex B stream shaped like encoder output: a keyframe access unit with
// parameter sets, then predicted picture access units with access unit delimiters between them.
func rtcDarwinBenchAnnexBStream() ([]byte, int) {
	var buf bytes.Buffer
	const frames = 8
	for i := 0; i < frames; i++ {
		rtcDarwinBenchAppendNAL(&buf, []byte{0x09, 0xf0})
		if i == 0 {
			rtcDarwinBenchAppendNAL(&buf, rtcDarwinBenchAnnexBNAL(0x67, false, 24))
			rtcDarwinBenchAppendNAL(&buf, rtcDarwinBenchAnnexBNAL(0x68, false, 6))
			rtcDarwinBenchAppendNAL(&buf, rtcDarwinBenchAnnexBNAL(0x65, true, 28<<10))
		} else {
			rtcDarwinBenchAppendNAL(&buf, rtcDarwinBenchAnnexBNAL(0x41, true, 10<<10))
		}
	}
	return buf.Bytes(), frames
}

// BenchmarkRTCDarwinH264ParserFeed measures the Annex B hot path that splits encoder stdout chunks into access units
// and flushes the final access unit, fed in the same 32 KiB chunks as the output pump.
func BenchmarkRTCDarwinH264ParserFeed(b *testing.B) {
	stream, wantUnits := rtcDarwinBenchAnnexBStream()
	const chunk = 32 << 10
	// Validate the stream once before measuring.
	if got, err := rtcDarwinBenchParseAll(stream, chunk); err != nil || got != wantUnits {
		b.Fatalf("access units = %d, err = %v, want %d", got, err, wantUnits)
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(stream)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := rtcDarwinBenchParseAll(stream, chunk)
		if err != nil || got != wantUnits {
			b.Fatalf("access units = %d, err = %v, want %d", got, err, wantUnits)
		}
	}
	b.StopTimer()
}

func rtcDarwinBenchParseAll(stream []byte, chunk int) (int, error) {
	parser := newRTCDarwinH264Parser(rtcVideoMaxSampleBytes)
	units := 0
	for off := 0; off < len(stream); off += chunk {
		end := off + chunk
		if end > len(stream) {
			end = len(stream)
		}
		out, err := parser.Feed(stream[off:end])
		if err != nil {
			return 0, err
		}
		units += len(out)
	}
	flushed, err := parser.Flush()
	if err != nil {
		return 0, err
	}
	return units + len(flushed), nil
}
