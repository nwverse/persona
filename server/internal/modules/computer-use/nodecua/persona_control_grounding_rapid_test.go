package nodecua

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"reflect"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/modules/computer-use/nodecua/grounding"
)

// TestRapidSoMAnnotateAndValidate checks deterministic Set-of-Marks generation, strict bounds and result validation
// against an independent oracle over random frame dimensions, pixels and grounder results.
func TestRapidSoMAnnotateAndValidate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		width := rapid.IntRange(1, 128).Draw(rt, "width")
		height := rapid.IntRange(1, 128).Draw(rt, "height")
		r := uint8(rapid.IntRange(0, 255).Draw(rt, "r"))
		g := uint8(rapid.IntRange(0, 255).Draw(rt, "g"))
		b := uint8(rapid.IntRange(0, 255).Draw(rt, "b"))
		img := image.NewRGBA(image.Rect(0, 0, width, height))
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				img.SetRGBA(x, y, color.RGBA{R: uint8(int(r) + x), G: uint8(int(g) + y), B: b, A: 0xff})
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			rt.Fatalf("encode frame: %v", err)
		}
		raw := buf.Bytes()
		ann, err := annotateSoMFrame(raw)
		if err != nil {
			rt.Fatalf("annotate %dx%d: %v", width, height, err)
		}
		if ann.Width != width || ann.Height != height || ann.MediaType != "image/png" {
			rt.Fatalf("annotation metadata = %+v for %dx%d", ann, width, height)
		}
		if len(ann.Marks) < 1 || len(ann.Marks) > groundingMaxMarks {
			rt.Fatalf("marks = %d for %dx%d", len(ann.Marks), width, height)
		}
		area := 0
		for i, mark := range ann.Marks {
			if mark.ID != i+1 {
				rt.Fatalf("mark %d id = %d", i, mark.ID)
			}
			if mark.X < 0 || mark.Y < 0 || mark.Width <= 0 || mark.Height <= 0 ||
				mark.X+mark.Width > width || mark.Y+mark.Height > height {
				rt.Fatalf("mark %+v outside %dx%d", mark, width, height)
			}
			if mark.CenterX < mark.X || mark.CenterX >= mark.X+mark.Width ||
				mark.CenterY < mark.Y || mark.CenterY >= mark.Y+mark.Height {
				rt.Fatalf("mark center %+v outside mark", mark)
			}
			area += mark.Width * mark.Height
		}
		if area != width*height {
			rt.Fatalf("marks cover %d pixels, want %d", area, width*height)
		}
		if len(ann.Frame) == 0 || len(ann.Frame) > groundingMaxAnnotatedBytes {
			rt.Fatalf("annotated frame length = %d", len(ann.Frame))
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(ann.Frame))
		if err != nil || format != "png" || cfg.Width != width || cfg.Height != height {
			rt.Fatalf("annotated frame config = %+v format=%q err=%v", cfg, format, err)
		}
		ann2, err := annotateSoMFrame(raw)
		if err != nil {
			rt.Fatalf("second annotate: %v", err)
		}
		if !bytes.Equal(ann.Frame, ann2.Frame) || !reflect.DeepEqual(ann.Marks, ann2.Marks) {
			rt.Fatal("annotation is not deterministic")
		}

		markID := rapid.IntRange(0, len(ann.Marks)+2).Draw(rt, "markID")
		usePoint := rapid.Bool().Draw(rt, "usePoint")
		px := rapid.IntRange(-3, width+3).Draw(rt, "px")
		py := rapid.IntRange(-3, height+3).Draw(rt, "py")
		conf := rapid.Float64Range(-0.5, 1.5).Draw(rt, "conf")
		ambiguous := rapid.Bool().Draw(rt, "ambiguous")
		candidates := rapid.IntRange(0, 3).Draw(rt, "candidates")
		res := grounding.GroundResult{Confidence: conf, Ambiguous: ambiguous, Candidates: candidates}
		if usePoint {
			res.Point = &grounding.GroundPoint{X: px, Y: py}
		} else {
			res.MarkID = markID
		}

		wantCode := ""
		var wantPoint grounding.GroundPoint
		switch {
		case ambiguous || candidates > 1:
			wantCode = controlCodeAmbiguousTarget
		case conf > 1:
			wantCode = controlCodeGroundingInvalid
		case conf < groundingMinConfidence:
			wantCode = controlCodeGroundingLowConf
		case usePoint:
			if px < 0 || py < 0 || px >= width || py >= height {
				wantCode = controlCodeGroundingBounds
			} else {
				wantPoint = grounding.GroundPoint{X: px, Y: py}
			}
		case markID == 0:
			wantCode = controlCodeGroundingInvalid
		case markID > len(ann.Marks):
			wantCode = controlCodeGroundingBounds
		default:
			m := ann.Marks[markID-1]
			wantPoint = grounding.GroundPoint{X: m.CenterX, Y: m.CenterY}
		}
		pt, code, _ := validateGroundResult(res, ann.Marks, width, height)
		if code != wantCode {
			rt.Fatalf("validate code = %q, want %q for %+v", code, wantCode, res)
		}
		if wantCode == "" && pt != wantPoint {
			rt.Fatalf("validate point = %+v, want %+v", pt, wantPoint)
		}
		if wantCode == "" && (pt.X < 0 || pt.Y < 0 || pt.X >= width || pt.Y >= height) {
			rt.Fatalf("accepted point %+v outside %dx%d", pt, width, height)
		}
	})
}
