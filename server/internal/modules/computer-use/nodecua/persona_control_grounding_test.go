package nodecua

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modules/computer-use/nodecua/grounding"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeVisionGrounder struct {
	mu        sync.Mutex
	calls     []grounding.GroundRequest
	result    grounding.GroundResult
	err       error
	block     <-chan struct{}
	panics    bool
	panicWith any
}

func (g *fakeVisionGrounder) Ground(ctx context.Context, req grounding.GroundRequest) (grounding.GroundResult, error) {
	g.mu.Lock()
	g.calls = append(g.calls, req)
	block := g.block
	result := g.result
	err := g.err
	panics := g.panics
	panicWith := g.panicWith
	g.mu.Unlock()
	if block != nil {
		<-block
	}
	if panics {
		panic(panicWith)
	}
	if err != nil {
		return grounding.GroundResult{}, err
	}
	return result, nil
}

func (g *fakeVisionGrounder) callCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.calls)
}

func (g *fakeVisionGrounder) lastCall() grounding.GroundRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.calls) == 0 {
		return grounding.GroundRequest{}
	}
	return g.calls[len(g.calls)-1]
}

func setTestVisionGrounder(t *testing.T, g grounding.VisionGrounder) {
	t.Helper()
	old := currentVisionGrounder()
	SetVisionGrounder(g)
	t.Cleanup(func() { SetVisionGrounder(old) })
}

func benignGroundingScreen() *proto.PersonaControlScreen {
	return &proto.PersonaControlScreen{
		Apps: []proto.PersonaControlScreenApp{
			{Name: "TextEdit", Bundle: "com.apple.TextEdit", PID: 42, Running: true, Active: true},
		},
		Windows: []proto.PersonaControlScreenWindow{},
	}
}

func protectedGroundingScreen() *proto.PersonaControlScreen {
	return &proto.PersonaControlScreen{
		Apps: []proto.PersonaControlScreenApp{
			{Name: "TextEdit", Bundle: "com.apple.TextEdit", PID: 42, Running: true},
			{Name: "System Settings", Bundle: "com.apple.systempreferences", PID: 7, Running: true, Active: true},
		},
		Windows: []proto.PersonaControlScreenWindow{},
	}
}

func groundingTestTree() *proto.PersonaControlTree {
	return &proto.PersonaControlTree{
		App: "TextEdit", PID: 42, WindowID: 4242, Revision: 7, RootRef: "e:1",
		Window: &proto.PersonaControlWindow{X: 100, Y: 50, Width: 160, Height: 120, Scale: 2},
		Elements: []proto.PersonaControlElement{
			{Ref: "e:1", Role: "AXButton", Title: "Save", Enabled: true},
			{Ref: "e:2", Role: "AXTextField", Title: "Name", Enabled: true, Focused: true},
		},
	}
}

func testGroundingPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x*7 + y*3) % 251),
				G: uint8((x*11 + y*5) % 241),
				B: uint8((x*13 + y*17) % 239),
				A: 0xff,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test frame: %v", err)
	}
	return buf.Bytes()
}

func testGroundingJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 40, G: uint8((x * 5) % 255), B: uint8((y * 3) % 255), A: 0xff})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode test JPEG: %v", err)
	}
	return buf.Bytes()
}

func groundingBatchRequest() proto.ControlBatch {
	return proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "target", Query: "Missing Button", Role: "AXButton", TimeoutMS: 1500},
			{Kind: proto.ControlBatchKindAct, TimeoutMS: 1500, Action: &proto.PersonaControlAction{Op: "click", Ref: "$target"}},
		},
	}
}

func runGroundingBatch(t *testing.T, svc *controlService, grounding string) (*proto.PersonaControlResult, error) {
	t.Helper()
	batch := groundingBatchRequest()
	return svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Grounding: grounding, Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	})
}

func countHelperOps(h *batchFakeHelper, op string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, seen := range h.seen {
		if seen.Op == op {
			n++
		}
	}
	return n
}

func countCaptureScreens(h *batchFakeHelper) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, seen := range h.seen {
		if seen.Op == "screen" && seen.Capture {
			n++
		}
	}
	return n
}

func helperActCalls(h *batchFakeHelper) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.actCalls
}

func helperSeenRequests(h *batchFakeHelper) []proto.PersonaControlRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]proto.PersonaControlRequest(nil), h.seen...)
}

func TestSoMAnnotateAcceptsPNGAndJPEG(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"png", testGroundingPNG(t, 320, 240)},
		{"jpeg", testGroundingJPEG(t, 320, 240)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ann, err := annotateSoMFrame(tc.raw)
			if err != nil {
				t.Fatalf("annotate: %v", err)
			}
			if ann.MediaType != "image/png" || ann.Width != 320 || ann.Height != 240 {
				t.Fatalf("annotation metadata = %+v", ann)
			}
			if len(ann.Marks) == 0 || len(ann.Marks) > groundingMaxMarks {
				t.Fatalf("marks count = %d", len(ann.Marks))
			}
			if len(ann.Frame) == 0 || len(ann.Frame) > groundingMaxAnnotatedBytes {
				t.Fatalf("annotated frame length = %d", len(ann.Frame))
			}
			if bytes.Equal(ann.Frame, tc.raw) {
				t.Fatal("annotated frame equals the unannotated input")
			}
			cfg, format, err := image.DecodeConfig(bytes.NewReader(ann.Frame))
			if err != nil || format != "png" || cfg.Width != 320 || cfg.Height != 240 {
				t.Fatalf("annotated frame config = %+v format=%q err=%v", cfg, format, err)
			}
			decoded, err := png.Decode(bytes.NewReader(ann.Frame))
			if err != nil {
				t.Fatalf("decode annotated frame: %v", err)
			}
			for i, mark := range ann.Marks {
				if mark.ID != i+1 {
					t.Fatalf("mark %d id = %d", i, mark.ID)
				}
				if mark.X < 0 || mark.Y < 0 || mark.X+mark.Width > 320 || mark.Y+mark.Height > 240 ||
					mark.Width <= 0 || mark.Height <= 0 {
					t.Fatalf("mark %+v outside frame", mark)
				}
				if mark.CenterX < mark.X || mark.CenterX >= mark.X+mark.Width ||
					mark.CenterY < mark.Y || mark.CenterY >= mark.Y+mark.Height {
					t.Fatalf("mark center %+v outside mark", mark)
				}
				got := decoded.At(mark.X, mark.Y)
				r, g, b, _ := got.RGBA()
				if uint8(r>>8) != somMarkerColor.R || uint8(g>>8) != somMarkerColor.G || uint8(b>>8) != somMarkerColor.B {
					t.Fatalf("mark %d border pixel = %v, want marker color", mark.ID, got)
				}
			}
			ann2, err := annotateSoMFrame(tc.raw)
			if err != nil {
				t.Fatalf("second annotate: %v", err)
			}
			if !bytes.Equal(ann.Frame, ann2.Frame) || !reflect.DeepEqual(ann.Marks, ann2.Marks) {
				t.Fatal("SoM annotation is not deterministic")
			}
		})
	}
}

func pngHeaderWithDimensions(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // RGBA
	var chunk bytes.Buffer
	chunk.Write([]byte("IHDR"))
	chunk.Write(ihdr)
	crc := crc32.ChecksumIEEE(chunk.Bytes())
	var out bytes.Buffer
	out.Write(buf.Bytes())
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(ihdr)))
	out.Write(length[:])
	out.Write(chunk.Bytes())
	var crcBytes [4]byte
	binary.BigEndian.PutUint32(crcBytes[:], crc)
	out.Write(crcBytes[:])
	return out.Bytes()
}

func TestSoMAnnotateRejectsInvalidFrames(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
	}{
		{"empty", nil},
		{"oversized bytes", make([]byte, groundingMaxFrameBytes+1)},
		{"garbage", []byte("not an image")},
		{"oversized dimension", pngHeaderWithDimensions(groundingMaxFrameDimension+1, 1)},
		{"oversized pixel count", pngHeaderWithDimensions(5000, 5000)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := annotateSoMFrame(tc.raw); err == nil {
				t.Fatal("expected invalid frame to fail closed")
			} else {
				code, _ := groundingFailureCode(err)
				if code != controlCodeGroundingFrame {
					t.Fatalf("code = %q, want %q", code, controlCodeGroundingFrame)
				}
			}
		})
	}
}

func TestSoMGridDeterministicAndBounded(t *testing.T) {
	for _, dims := range [][2]int{{1, 1}, {10, 10}, {16, 16}, {32, 32}, {320, 240}, {1600, 1200}, {8192, 1}} {
		w, h := dims[0], dims[1]
		marks := buildSoMMarks(w, h)
		if len(marks) == 0 || len(marks) > groundingMaxMarks {
			t.Fatalf("%dx%d marks = %d", w, h, len(marks))
		}
		area := 0
		for i, m := range marks {
			if m.ID != i+1 {
				t.Fatalf("%dx%d mark %d id = %d", w, h, i, m.ID)
			}
			if m.X < 0 || m.Y < 0 || m.Width <= 0 || m.Height <= 0 || m.X+m.Width > w || m.Y+m.Height > h {
				t.Fatalf("%dx%d mark outside bounds: %+v", w, h, m)
			}
			if m.CenterX < m.X || m.CenterX >= m.X+m.Width || m.CenterY < m.Y || m.CenterY >= m.Y+m.Height {
				t.Fatalf("%dx%d mark center outside mark: %+v", w, h, m)
			}
			area += m.Width * m.Height
		}
		if area != w*h {
			t.Fatalf("%dx%d marks cover area %d, want %d", w, h, area, w*h)
		}
	}
}

func TestValidateGroundResultFailClosed(t *testing.T) {
	marks := buildSoMMarks(320, 240)
	valid := marks[4]
	inside := grounding.GroundPoint{X: 10, Y: 20}
	cases := []struct {
		name     string
		res      grounding.GroundResult
		wantCode string
		wantPt   *grounding.GroundPoint
	}{
		{"mark accepted", grounding.GroundResult{MarkID: valid.ID, Confidence: 0.9}, "", &grounding.GroundPoint{X: valid.CenterX, Y: valid.CenterY}},
		{"point accepted", grounding.GroundResult{Point: &inside, Confidence: 0.7}, "", &inside},
		{"ambiguous flag", grounding.GroundResult{MarkID: valid.ID, Confidence: 0.99, Ambiguous: true}, controlCodeAmbiguousTarget, nil},
		{"multiple candidates", grounding.GroundResult{MarkID: valid.ID, Confidence: 0.99, Candidates: 2}, controlCodeAmbiguousTarget, nil},
		{"low confidence", grounding.GroundResult{MarkID: valid.ID, Confidence: 0.2}, controlCodeGroundingLowConf, nil},
		{"confidence above one", grounding.GroundResult{MarkID: valid.ID, Confidence: 1.2}, controlCodeGroundingInvalid, nil},
		{"nan confidence", grounding.GroundResult{MarkID: valid.ID, Confidence: math.NaN()}, controlCodeGroundingInvalid, nil},
		{"inf confidence", grounding.GroundResult{MarkID: valid.ID, Confidence: math.Inf(1)}, controlCodeGroundingInvalid, nil},
		{"mark out of range", grounding.GroundResult{MarkID: len(marks) + 1, Confidence: 0.9}, controlCodeGroundingBounds, nil},
		{"negative mark", grounding.GroundResult{MarkID: -1, Confidence: 0.9}, controlCodeGroundingBounds, nil},
		{"negative x", grounding.GroundResult{Point: &grounding.GroundPoint{X: -1, Y: 5}, Confidence: 0.9}, controlCodeGroundingBounds, nil},
		{"x at width", grounding.GroundResult{Point: &grounding.GroundPoint{X: 320, Y: 5}, Confidence: 0.9}, controlCodeGroundingBounds, nil},
		{"y at height", grounding.GroundResult{Point: &grounding.GroundPoint{X: 5, Y: 240}, Confidence: 0.9}, controlCodeGroundingBounds, nil},
		{"both mark and point", grounding.GroundResult{MarkID: valid.ID, Point: &inside, Confidence: 0.9}, controlCodeGroundingInvalid, nil},
		{"neither mark nor point", grounding.GroundResult{Confidence: 0.9}, controlCodeGroundingInvalid, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pt, code, _ := validateGroundResult(tc.res, marks, 320, 240)
			if code != tc.wantCode {
				t.Fatalf("code = %q, want %q", code, tc.wantCode)
			}
			if tc.wantPt != nil && pt != *tc.wantPt {
				t.Fatalf("point = %+v, want %+v", pt, *tc.wantPt)
			}
		})
	}
}

func TestMapGroundPointBoundsAndGeometry(t *testing.T) {
	tree := groundingTestTree()
	gx, gy, code, _ := mapGroundPoint(tree, 320, 240, grounding.GroundPoint{X: 159, Y: 17})
	if code != "" || gx != 180 || gy != 59 {
		t.Fatalf("mapped = (%d,%d) code=%q, want (180,59)", gx, gy, code)
	}
	if _, _, code, _ := mapGroundPoint(tree, 320, 240, grounding.GroundPoint{X: 320, Y: 0}); code != controlCodeGroundingBounds {
		t.Fatalf("out-of-frame code = %q", code)
	}
	if _, _, code, _ := mapGroundPoint(tree, 640, 480, grounding.GroundPoint{X: 10, Y: 10}); code != controlCodeCoordinateUnmapped {
		t.Fatalf("frame mismatch code = %q", code)
	}
	if _, _, code, _ := mapGroundPoint(&proto.PersonaControlTree{}, 320, 240, grounding.GroundPoint{X: 10, Y: 10}); code != controlCodeCoordinateUnmapped {
		t.Fatalf("missing window code = %q", code)
	}
	negative := &proto.PersonaControlTree{Window: &proto.PersonaControlWindow{X: -100, Y: -50, Width: 160, Height: 120, Scale: 2}}
	gx, gy, code, _ = mapGroundPoint(negative, 320, 240, grounding.GroundPoint{X: 0, Y: 0})
	if code != "" || gx != -100 || gy != -50 {
		t.Fatalf("negative origin mapped = (%d,%d) code=%q", gx, gy, code)
	}
}

func TestGroundingStatusSignal(t *testing.T) {
	svc := newControlService()
	setTestVisionGrounder(t, nil)
	if got := svc.ControlStatus(context.Background()).Grounding; got != "" {
		t.Fatalf("Grounding without grounder = %q, want empty", got)
	}
	setTestVisionGrounder(t, &fakeVisionGrounder{})
	if got := svc.ControlStatus(context.Background()).Grounding; got != proto.PersonaGroundingV1 {
		t.Fatalf("Grounding with grounder = %q, want %q", got, proto.PersonaGroundingV1)
	}
}

func TestGroundingUnknownProtocolRejectedBeforeExecution(t *testing.T) {
	h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: testGroundingPNG(t, 320, 240)}
	svc := newBatchTestService(t, h)
	g := &fakeVisionGrounder{result: grounding.GroundResult{MarkID: 1, Confidence: 0.9}}
	setTestVisionGrounder(t, g)
	openBatchLease(t, svc, "TextEdit", 1)
	before := len(helperSeenRequests(h))
	res, err := runGroundingBatch(t, svc, "persona_grounding_v2")
	if err != nil || res.OK || res.Code != controlCodeInvalidRequest || res.Batch == nil || !res.Batch.Halted {
		t.Fatalf("unknown protocol result = %+v err=%v", res, err)
	}
	if len(helperSeenRequests(h)) != before || g.callCount() != 0 {
		t.Fatalf("unknown protocol reached helper or grounder: helper=%d grounder=%d", len(helperSeenRequests(h))-before, g.callCount())
	}
}

func TestGroundingNotRequestedOrMissingGrounderFailsClosed(t *testing.T) {
	t.Run("not requested", func(t *testing.T) {
		h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: testGroundingPNG(t, 320, 240)}
		svc := newBatchTestService(t, h)
		g := &fakeVisionGrounder{result: grounding.GroundResult{MarkID: 1, Confidence: 0.9}}
		setTestVisionGrounder(t, g)
		openBatchLease(t, svc, "TextEdit", 1)
		res, err := runGroundingBatch(t, svc, "")
		if err != nil || res.OK || res.Code != "element_not_found" || res.Batch == nil || !res.Batch.Halted {
			t.Fatalf("not-requested result = %+v err=%v", res, err)
		}
		if g.callCount() != 0 || countCaptureScreens(h) != 0 || helperActCalls(h) != 0 {
			t.Fatalf("not-requested invoked grounder/capture/act: grounder=%d capture=%d acts=%d",
				g.callCount(), countCaptureScreens(h), helperActCalls(h))
		}
	})
	t.Run("missing grounder", func(t *testing.T) {
		h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: testGroundingPNG(t, 320, 240)}
		svc := newBatchTestService(t, h)
		setTestVisionGrounder(t, nil)
		openBatchLease(t, svc, "TextEdit", 1)
		res, err := runGroundingBatch(t, svc, proto.PersonaGroundingV1)
		if err != nil || res.OK || res.Code != controlCodeGroundingMissing || res.Batch == nil || !res.Batch.Halted {
			t.Fatalf("missing-grounder result = %+v err=%v", res, err)
		}
		if countCaptureScreens(h) != 0 || helperActCalls(h) != 0 {
			t.Fatalf("missing-grounder captured or acted: capture=%d acts=%d", countCaptureScreens(h), helperActCalls(h))
		}
	})
}

func TestGroundingProtectedAppRefusals(t *testing.T) {
	frame := testGroundingPNG(t, 320, 240)
	cases := []struct {
		name      string
		screens   []*proto.PersonaControlScreen
		wantCalls int
		wantCap   int
	}{
		{"protected before capture", []*proto.PersonaControlScreen{protectedGroundingScreen()}, 0, 0},
		{"protected captured snapshot", []*proto.PersonaControlScreen{benignGroundingScreen(), protectedGroundingScreen()}, 0, 1},
		{"protected after grounding before act", []*proto.PersonaControlScreen{
			benignGroundingScreen(), benignGroundingScreen(), benignGroundingScreen(), protectedGroundingScreen(),
		}, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &batchFakeHelper{tree: groundingTestTree(), screenImage: frame, screenSeq: tc.screens}
			svc := newBatchTestService(t, h)
			g := &fakeVisionGrounder{result: grounding.GroundResult{MarkID: 5, Confidence: 0.9}}
			setTestVisionGrounder(t, g)
			openBatchLease(t, svc, "TextEdit", 1)
			res, err := runGroundingBatch(t, svc, proto.PersonaGroundingV1)
			if err != nil || res.OK || res.Code != controlCodeProtected || res.Batch == nil || !res.Batch.Halted {
				t.Fatalf("protected result = %+v err=%v", res, err)
			}
			if g.callCount() != tc.wantCalls {
				t.Fatalf("grounder calls = %d, want %d", g.callCount(), tc.wantCalls)
			}
			if countCaptureScreens(h) != tc.wantCap {
				t.Fatalf("capture requests = %d, want %d", countCaptureScreens(h), tc.wantCap)
			}
			if helperActCalls(h) != 0 {
				t.Fatalf("act dispatched under protected screen: %d", helperActCalls(h))
			}
		})
	}
}

func TestGroundingResultFailuresHaltBatch(t *testing.T) {
	frame := testGroundingPNG(t, 320, 240)
	marks := buildSoMMarks(320, 240)
	cases := []struct {
		name     string
		result   grounding.GroundResult
		wantCode string
	}{
		{"ambiguous", grounding.GroundResult{MarkID: 1, Confidence: 0.99, Ambiguous: true}, controlCodeAmbiguousTarget},
		{"candidates", grounding.GroundResult{MarkID: 1, Confidence: 0.99, Candidates: 2}, controlCodeAmbiguousTarget},
		{"low confidence", grounding.GroundResult{MarkID: 1, Confidence: 0.3}, controlCodeGroundingLowConf},
		{"mark out of bounds", grounding.GroundResult{MarkID: len(marks) + 1, Confidence: 0.99}, controlCodeGroundingBounds},
		{"point negative", grounding.GroundResult{Point: &grounding.GroundPoint{X: -1, Y: 10}, Confidence: 0.99}, controlCodeGroundingBounds},
		{"point past width", grounding.GroundResult{Point: &grounding.GroundPoint{X: 320, Y: 10}, Confidence: 0.99}, controlCodeGroundingBounds},
		{"point past height", grounding.GroundResult{Point: &grounding.GroundPoint{X: 10, Y: 240}, Confidence: 0.99}, controlCodeGroundingBounds},
		{"no target", grounding.GroundResult{Confidence: 0.99}, controlCodeGroundingInvalid},
		{"both targets", grounding.GroundResult{MarkID: 1, Point: &grounding.GroundPoint{X: 10, Y: 10}, Confidence: 0.99}, controlCodeGroundingInvalid},
		{"invalid confidence", grounding.GroundResult{MarkID: 1, Confidence: 1.5}, controlCodeGroundingInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: frame}
			svc := newBatchTestService(t, h)
			g := &fakeVisionGrounder{result: tc.result}
			setTestVisionGrounder(t, g)
			openBatchLease(t, svc, "TextEdit", 1)
			res, err := runGroundingBatch(t, svc, proto.PersonaGroundingV1)
			if err != nil || res.OK || res.Code != tc.wantCode || res.Batch == nil || !res.Batch.Halted {
				t.Fatalf("result = %+v err=%v, want code %q", res, err, tc.wantCode)
			}
			if g.callCount() != 1 {
				t.Fatalf("grounder calls = %d, want 1", g.callCount())
			}
			if helperActCalls(h) != 0 {
				t.Fatalf("act dispatched after invalid grounding: %d", helperActCalls(h))
			}
			if len(res.Batch.Steps) == 0 || res.Batch.Steps[0].Code != tc.wantCode {
				t.Fatalf("step receipts = %+v", res.Batch.Steps)
			}
		})
	}
}

func TestGroundingTimeoutAndCancellation(t *testing.T) {
	frame := testGroundingPNG(t, 320, 240)
	t.Run("step timeout bounds blocking grounder", func(t *testing.T) {
		h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: frame}
		svc := newBatchTestService(t, h)
		release := make(chan struct{})
		g := &fakeVisionGrounder{block: release}
		setTestVisionGrounder(t, g)
		t.Cleanup(func() { close(release) })
		openBatchLease(t, svc, "TextEdit", 1)
		batch := groundingBatchRequest()
		batch.Steps[0].TimeoutMS = 120
		start := time.Now()
		res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
			Op: "batch", Session: "s", App: "TextEdit", Grounding: proto.PersonaGroundingV1, Batch: &batch,
			ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
		})
		elapsed := time.Since(start)
		if err != nil || res.OK || res.Code != controlCodeTimeout || res.Batch == nil || !res.Batch.Halted {
			t.Fatalf("timeout result = %+v err=%v", res, err)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("grounding timeout was not bounded: elapsed %s", elapsed)
		}
		if helperActCalls(h) != 0 {
			t.Fatalf("act dispatched after grounding timeout: %d", helperActCalls(h))
		}
	})
	t.Run("grounder cancellation fails closed", func(t *testing.T) {
		h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: frame}
		svc := newBatchTestService(t, h)
		g := &fakeVisionGrounder{err: context.Canceled}
		setTestVisionGrounder(t, g)
		openBatchLease(t, svc, "TextEdit", 1)
		res, err := runGroundingBatch(t, svc, proto.PersonaGroundingV1)
		if err != nil || res.OK || res.Code != controlCodeCanceled || res.Batch == nil || !res.Batch.Halted {
			t.Fatalf("cancel result = %+v err=%v", res, err)
		}
		if helperActCalls(h) != 0 {
			t.Fatalf("act dispatched after grounding cancellation: %d", helperActCalls(h))
		}
	})
	t.Run("canceled context skips grounder", func(t *testing.T) {
		h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: frame}
		svc := newBatchTestService(t, h)
		g := &fakeVisionGrounder{result: grounding.GroundResult{MarkID: 1, Confidence: 0.9}}
		setTestVisionGrounder(t, g)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		state := &batchExecState{req: proto.PersonaControlRequest{Grounding: proto.PersonaGroundingV1}, deadline: time.Now().Add(time.Second)}
		_, code, _ := svc.groundBatchTarget(ctx, state, proto.ControlBatchStep{Kind: proto.ControlBatchKindFind, Query: "Save"})
		if code != controlCodeCanceled || g.callCount() != 0 || countCaptureScreens(h) != 0 {
			t.Fatalf("canceled context code=%q grounder=%d capture=%d", code, g.callCount(), countCaptureScreens(h))
		}
	})
	t.Run("grounder error fails closed", func(t *testing.T) {
		h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: frame}
		svc := newBatchTestService(t, h)
		g := &fakeVisionGrounder{err: errors.New("sensitive upstream detail")}
		setTestVisionGrounder(t, g)
		openBatchLease(t, svc, "TextEdit", 1)
		res, err := runGroundingBatch(t, svc, proto.PersonaGroundingV1)
		if err != nil || res.OK || res.Code != controlCodeGroundingFailed || res.Batch == nil || !res.Batch.Halted {
			t.Fatalf("error result = %+v err=%v", res, err)
		}
		raw, _ := json.Marshal(res)
		if strings.Contains(string(raw), "sensitive upstream detail") {
			t.Fatalf("grounder error detail leaked into result: %s", raw)
		}
	})
}

func TestPersonaNativeAXMissGroundsAndActs(t *testing.T) {
	frame := testGroundingPNG(t, 320, 240)
	h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: frame}
	svc := newBatchTestService(t, h)
	g := &fakeVisionGrounder{result: grounding.GroundResult{MarkID: 5, Confidence: 0.9}}
	setTestVisionGrounder(t, g)
	openBatchLease(t, svc, "TextEdit", 1)
	res, err := runGroundingBatch(t, svc, proto.PersonaGroundingV1)
	if err != nil || !res.OK || res.Batch == nil || !res.Batch.OK || res.Batch.Halted {
		t.Fatalf("grounded batch = %+v err=%v", res, err)
	}
	if len(res.Batch.Steps) != 2 {
		t.Fatalf("steps = %+v", res.Batch.Steps)
	}
	find, act := res.Batch.Steps[0], res.Batch.Steps[1]
	if find.Status != proto.ControlBatchStatusOK || find.ResolvedRef != "ground:1" || find.Grounding != proto.PersonaGroundingV1 {
		t.Fatalf("find receipt = %+v", find)
	}
	if act.Status != proto.ControlBatchStatusOK || act.ResolvedRef != "ground:1" || act.Grounding != proto.PersonaGroundingV1 {
		t.Fatalf("act receipt = %+v", act)
	}
	if g.callCount() != 1 {
		t.Fatalf("grounder calls = %d, want 1", g.callCount())
	}
	req := g.lastCall()
	if req.Protocol != proto.PersonaGroundingV1 || req.MediaType != "image/png" || req.Width != 320 || req.Height != 240 {
		t.Fatalf("ground request metadata = protocol=%q media=%q dims=%dx%d", req.Protocol, req.MediaType, req.Width, req.Height)
	}
	if !strings.Contains(req.Target, "query=Missing Button") || !strings.Contains(req.Target, "role=AXButton") {
		t.Fatalf("ground request target = %q", req.Target)
	}
	if bytes.Equal(req.Frame, frame) {
		t.Fatal("grounder received the raw unannotated frame")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(req.Frame))
	if err != nil || format != "png" || cfg.Width != 320 || cfg.Height != 240 {
		t.Fatalf("ground request frame config = %+v format=%q err=%v", cfg, format, err)
	}
	if len(req.Marks) != len(buildSoMMarks(320, 240)) {
		t.Fatalf("ground request marks = %d", len(req.Marks))
	}
	var marked grounding.GroundMark
	for _, m := range req.Marks {
		if m.ID == 5 {
			marked = m
			break
		}
	}
	if marked.ID != 5 {
		t.Fatalf("mark 5 missing from %+v", req.Marks)
	}
	wantX := int(math.Round(100 + float64(marked.CenterX)/2))
	wantY := int(math.Round(50 + float64(marked.CenterY)/2))
	if helperActCalls(h) != 1 {
		t.Fatalf("act calls = %d, want 1", helperActCalls(h))
	}
	var actReq *proto.PersonaControlRequest
	for _, seen := range helperSeenRequests(h) {
		if seen.Op == "act" {
			cp := seen
			actReq = &cp
		}
	}
	if actReq == nil || actReq.Action == nil {
		t.Fatal("helper did not receive an act request")
	}
	if actReq.Action.Op != "click" || actReq.Action.Ref != "" || actReq.Action.X != wantX || actReq.Action.Y != wantY {
		t.Fatalf("grounded act = %+v, want click at (%d,%d) without ref", *actReq.Action, wantX, wantY)
	}
	if countCaptureScreens(h) != 1 || countHelperOps(h, "screen") != 4 {
		t.Fatalf("helper screen calls = %d capture = %d", countHelperOps(h, "screen"), countCaptureScreens(h))
	}
}

func TestGroundingAcceptsPointResult(t *testing.T) {
	h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: testGroundingPNG(t, 320, 240)}
	svc := newBatchTestService(t, h)
	g := &fakeVisionGrounder{result: grounding.GroundResult{Point: &grounding.GroundPoint{X: 160, Y: 120}, Confidence: 0.8}}
	setTestVisionGrounder(t, g)
	openBatchLease(t, svc, "TextEdit", 1)
	res, err := runGroundingBatch(t, svc, proto.PersonaGroundingV1)
	if err != nil || !res.OK || res.Batch == nil || !res.Batch.OK {
		t.Fatalf("point result batch = %+v err=%v", res, err)
	}
	var actReq *proto.PersonaControlRequest
	for _, seen := range helperSeenRequests(h) {
		if seen.Op == "act" {
			cp := seen
			actReq = &cp
		}
	}
	if actReq == nil || actReq.Action == nil || actReq.Action.X != 180 || actReq.Action.Y != 110 {
		t.Fatalf("point grounded act = %+v, want (180,110)", actReq)
	}
}

func TestGroundingRejectsNonCoordinateActAndPreservesSecrets(t *testing.T) {
	h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: testGroundingPNG(t, 320, 240)}
	svc := newBatchTestService(t, h)
	g := &fakeVisionGrounder{result: grounding.GroundResult{MarkID: 5, Confidence: 0.9}}
	setTestVisionGrounder(t, g)
	openBatchLease(t, svc, "TextEdit", 1)
	batch := proto.ControlBatch{
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7, TotalTimeoutMS: 5000,
		Steps: []proto.ControlBatchStep{
			{Kind: proto.ControlBatchKindFind, ID: "target", Query: "Missing Field", Role: "AXTextField", TimeoutMS: 1500},
			{Kind: proto.ControlBatchKindAct, TimeoutMS: 1500, Action: &proto.PersonaControlAction{
				Op: "fill", Ref: "$target", Text: "not-a-secret", FillMode: proto.ControlFillModeTypeText,
			}},
		},
	}
	res, err := svc.Control(context.Background(), proto.PersonaControlRequest{
		Op: "batch", Session: "s", App: "TextEdit", Grounding: proto.PersonaGroundingV1, Batch: &batch,
		ApprovalRevision: 1, LeaseEpoch: 1, TreeRevision: 7,
	})
	if err != nil || res.OK || res.Code != controlCodeGroundingAction || res.Batch == nil || !res.Batch.Halted {
		t.Fatalf("fill with grounded ref = %+v err=%v", res, err)
	}
	if helperActCalls(h) != 0 {
		t.Fatalf("grounded fill reached helper: acts=%d", helperActCalls(h))
	}
	if req := g.lastCall(); strings.Contains(req.Target, "not-a-secret") {
		t.Fatalf("secret fill text leaked to grounder target: %q", req.Target)
	}
}

const fakeGrounderPanicToken = "fake-grounder-panic-payload-token"

type fakeGrounderPanic struct {
	Detail string
}

// flakyVisionGrounder panics on its first call and returns a valid result on every later call.
type flakyVisionGrounder struct {
	mu        sync.Mutex
	calls     int
	panicWith any
	result    grounding.GroundResult
}

func (g *flakyVisionGrounder) Ground(ctx context.Context, req grounding.GroundRequest) (grounding.GroundResult, error) {
	g.mu.Lock()
	g.calls++
	call := g.calls
	panicWith := g.panicWith
	result := g.result
	g.mu.Unlock()
	if call == 1 {
		panic(panicWith)
	}
	return result, nil
}

func (g *flakyVisionGrounder) callCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func TestVisionGrounderPanicFailsClosedWithoutLeak(t *testing.T) {
	panics := []struct {
		name  string
		value any
	}{
		{"string panic", "grounder failure with " + fakeGrounderPanicToken},
		{"non-string panic", fakeGrounderPanic{Detail: fakeGrounderPanicToken}},
	}
	for _, tc := range panics {
		t.Run("callVisionGrounder/"+tc.name, func(t *testing.T) {
			g := &fakeVisionGrounder{panics: true, panicWith: tc.value}
			res, code, reason := callVisionGrounder(context.Background(), g, grounding.GroundRequest{
				Protocol: proto.PersonaGroundingV1, Target: "query=Missing Button",
			})
			if code != controlCodeGroundingFailed || reason != "visual grounding failed" {
				t.Fatalf("panic result code=%q reason=%q, want %q / %q", code, reason, controlCodeGroundingFailed, "visual grounding failed")
			}
			if res != (grounding.GroundResult{}) {
				t.Fatalf("panic result carried a ground result: %+v", res)
			}
			if g.callCount() != 1 {
				t.Fatalf("grounder calls = %d, want 1", g.callCount())
			}
			raw, _ := json.Marshal(res)
			if strings.Contains(code+reason, fakeGrounderPanicToken) || strings.Contains(string(raw), fakeGrounderPanicToken) {
				t.Fatalf("panic payload leaked into result: code=%q reason=%q raw=%s", code, reason, raw)
			}
		})
		t.Run("persona_native_batch/"+tc.name, func(t *testing.T) {
			h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: testGroundingPNG(t, 320, 240)}
			svc := newBatchTestService(t, h)
			g := &fakeVisionGrounder{panics: true, panicWith: tc.value}
			setTestVisionGrounder(t, g)
			openBatchLease(t, svc, "TextEdit", 1)
			res, err := runGroundingBatch(t, svc, proto.PersonaGroundingV1)
			if err != nil || res.OK || res.Code != controlCodeGroundingFailed || res.Batch == nil || !res.Batch.Halted {
				t.Fatalf("panic batch result = %+v err=%v", res, err)
			}
			if res.Reason != "visual grounding failed" {
				t.Fatalf("panic batch reason = %q, want %q", res.Reason, "visual grounding failed")
			}
			if len(res.Batch.Steps) == 0 || res.Batch.Steps[0].Code != controlCodeGroundingFailed ||
				res.Batch.Steps[0].Reason != "visual grounding failed" {
				t.Fatalf("panic step receipts = %+v", res.Batch.Steps)
			}
			if g.callCount() != 1 {
				t.Fatalf("grounder calls = %d, want 1", g.callCount())
			}
			if helperActCalls(h) != 0 {
				t.Fatalf("act dispatched after grounder panic: %d", helperActCalls(h))
			}
			raw, _ := json.Marshal(res)
			if strings.Contains(string(raw), fakeGrounderPanicToken) {
				t.Fatalf("panic payload leaked into batch receipt: %s", raw)
			}
		})
	}
}

func TestGroundingSucceedsAfterVisionGrounderPanic(t *testing.T) {
	t.Run("callVisionGrounder", func(t *testing.T) {
		g := &flakyVisionGrounder{
			panicWith: fakeGrounderPanic{Detail: fakeGrounderPanicToken},
			result:    grounding.GroundResult{MarkID: 5, Confidence: 0.9},
		}
		req := grounding.GroundRequest{Protocol: proto.PersonaGroundingV1, Target: "query=Missing Button"}
		if _, code, _ := callVisionGrounder(context.Background(), g, req); code != controlCodeGroundingFailed {
			t.Fatalf("first call code = %q, want %q", code, controlCodeGroundingFailed)
		}
		res, code, reason := callVisionGrounder(context.Background(), g, req)
		if code != "" || reason != "" {
			t.Fatalf("second call code=%q reason=%q, want success", code, reason)
		}
		if res.MarkID != 5 || res.Confidence != 0.9 {
			t.Fatalf("second call result = %+v", res)
		}
		if g.callCount() != 2 {
			t.Fatalf("grounder calls = %d, want 2", g.callCount())
		}
	})
	t.Run("persona_native_batch", func(t *testing.T) {
		h := &batchFakeHelper{tree: groundingTestTree(), screen: benignGroundingScreen(), screenImage: testGroundingPNG(t, 320, 240)}
		svc := newBatchTestService(t, h)
		g := &flakyVisionGrounder{
			panicWith: "grounder failure with " + fakeGrounderPanicToken,
			result:    grounding.GroundResult{MarkID: 5, Confidence: 0.9},
		}
		setTestVisionGrounder(t, g)
		openBatchLease(t, svc, "TextEdit", 1)
		failed, err := runGroundingBatch(t, svc, proto.PersonaGroundingV1)
		if err != nil || failed.OK || failed.Code != controlCodeGroundingFailed || failed.Batch == nil || !failed.Batch.Halted {
			t.Fatalf("first batch result = %+v err=%v", failed, err)
		}
		if helperActCalls(h) != 0 {
			t.Fatalf("act dispatched after grounder panic: %d", helperActCalls(h))
		}
		res, err := runGroundingBatch(t, svc, proto.PersonaGroundingV1)
		if err != nil || !res.OK || res.Batch == nil || !res.Batch.OK || res.Batch.Halted {
			t.Fatalf("second batch result = %+v err=%v", res, err)
		}
		if len(res.Batch.Steps) != 2 || res.Batch.Steps[0].Status != proto.ControlBatchStatusOK ||
			res.Batch.Steps[1].Status != proto.ControlBatchStatusOK {
			t.Fatalf("second batch steps = %+v", res.Batch.Steps)
		}
		if g.callCount() != 2 {
			t.Fatalf("grounder calls = %d, want 2", g.callCount())
		}
		if helperActCalls(h) != 1 {
			t.Fatalf("act calls = %d, want 1", helperActCalls(h))
		}
	})
}
