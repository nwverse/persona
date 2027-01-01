package nodecua

// persona_control_grounding.go implements the optional visual grounding fallback (persona_grounding_v1) for the
// first-party persona_native control backend: an injected VisionGrounder interface, a deterministic Set-of-Marks
// (SoM) annotator, and strict result validation and coordinate mapping. nodecua performs no network calls itself;
// the composition root or tests install a VisionGrounder through SetVisionGrounder, mirroring SetControlDialer. The
// fallback only runs when semantic/AX target resolution returns element_not_found, the request opts in with
// grounding: "persona_grounding_v1", and a grounder is configured. Protected-app checks run before frame capture,
// again on the captured screen snapshot before the frame reaches the grounder, and again before any act at the
// grounded coordinates; protected frames never reach the grounder and raw frames are never logged or put in
// receipts.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	personaGroundingV1            = proto.PersonaGroundingV1
	groundingMinConfidence        = 0.70
	groundingMaxFrameBytes        = 8 << 20
	groundingMaxAnnotatedBytes    = 12 << 20
	groundingMaxFrameDimension    = 8192
	groundingMaxFramePixels       = 16_000_000
	groundingMaxMarks             = 64
	groundingMinCellPixels        = 16
	groundingCallTimeout          = 5 * time.Second
	groundingTargetTextMaxBytes   = 512
	groundingRefPrefix            = "ground:"
	controlCodeGroundingMissing   = "grounding_unavailable"
	controlCodeGroundingLowConf   = "grounding_low_confidence"
	controlCodeGroundingBounds    = "grounding_out_of_bounds"
	controlCodeGroundingInvalid   = "grounding_invalid"
	controlCodeGroundingFailed    = "grounding_failed"
	controlCodeGroundingCapture   = "grounding_capture_unavailable"
	controlCodeGroundingFrame     = "grounding_invalid_frame"
	controlCodeGroundingAction    = "grounding_unsupported_action"
	controlCodeCoordinateUnmapped = "coordinate_unmapped"
)

// GroundPoint is a point in captured frame pixels.
type GroundPoint struct {
	X int
	Y int
}

// GroundMark is one deterministic Set-of-Marks candidate in captured frame pixels.
type GroundMark struct {
	ID      int
	X       int
	Y       int
	Width   int
	Height  int
	CenterX int
	CenterY int
}

// GroundRequest is one visual grounding request. Frame is the annotated PNG produced by the deterministic SoM
// annotator; Marks describes the numbered markers drawn on it. Target is a short non-secret description of the
// semantic target lookup.
type GroundRequest struct {
	Protocol  string
	Target    string
	Frame     []byte
	MediaType string
	Width     int
	Height    int
	Marks     []GroundMark
}

// GroundResult is the grounder's answer: exactly one of MarkID or Point, a confidence in [0, 1], and optional
// ambiguity signals. Ambiguous, Candidates > 1, low confidence, out-of-bounds or malformed results fail closed.
type GroundResult struct {
	MarkID     int
	Point      *GroundPoint
	Confidence float64
	Ambiguous  bool
	Candidates int
}

// VisionGrounder is the injected visual grounding seam. Implementations may call a model or other service; nodecua
// itself never performs external network calls. Ground must honor ctx cancellation and deadline.
type VisionGrounder interface {
	Ground(ctx context.Context, req GroundRequest) (GroundResult, error)
}

var (
	visionGrounderMu   sync.RWMutex
	visionGrounderHost VisionGrounder
)

// SetVisionGrounder installs the node's visual grounder. Called once by the composition root; nil clears it.
func SetVisionGrounder(g VisionGrounder) {
	visionGrounderMu.Lock()
	defer visionGrounderMu.Unlock()
	visionGrounderHost = g
}

func currentVisionGrounder() VisionGrounder {
	visionGrounderMu.RLock()
	defer visionGrounderMu.RUnlock()
	return visionGrounderHost
}

// groundingCapability reports the visual grounding protocol version when a grounder is configured.
func groundingCapability() string {
	if currentVisionGrounder() != nil {
		return personaGroundingV1
	}
	return ""
}

// validateGroundingMode accepts empty (no visual grounding fallback) or the persona_grounding_v1 protocol only.
func validateGroundingMode(mode string) error {
	switch mode {
	case "", personaGroundingV1:
		return nil
	default:
		return fmt.Errorf("unsupported grounding protocol %q", mode)
	}
}

type groundingError struct {
	code   string
	reason string
}

func (e *groundingError) Error() string { return e.reason }

func groundingErrf(code, format string, args ...any) error {
	return &groundingError{code: code, reason: fmt.Sprintf(format, args...)}
}

func groundingFailureCode(err error) (string, string) {
	var ge *groundingError
	if errors.As(err, &ge) {
		return ge.code, ge.reason
	}
	return controlCodeGroundingFrame, "visual grounding frame is invalid"
}

type somAnnotation struct {
	Frame     []byte
	MediaType string
	Width     int
	Height    int
	Marks     []GroundMark
}

// somGrid chooses a deterministic bounded grid for width x height: at most groundingMaxMarks cells, each cell at
// least groundingMinCellPixels where the image allows, shaped near the image aspect ratio.
func somGrid(width, height int) (cols, rows int) {
	if width <= 0 || height <= 0 {
		return 0, 0
	}
	maxCols := width / groundingMinCellPixels
	maxRows := height / groundingMinCellPixels
	if maxCols < 1 {
		maxCols = 1
	}
	if maxRows < 1 {
		maxRows = 1
	}
	if maxCols > groundingMaxMarks {
		maxCols = groundingMaxMarks
	}
	if maxRows > groundingMaxMarks {
		maxRows = groundingMaxMarks
	}
	aspect := float64(width) / float64(height)
	cols = int(math.Round(math.Sqrt(float64(groundingMaxMarks) * aspect)))
	if cols < 1 {
		cols = 1
	}
	if cols > maxCols {
		cols = maxCols
	}
	rows = groundingMaxMarks / cols
	if rows < 1 {
		rows = 1
	}
	if rows > maxRows {
		rows = maxRows
	}
	return cols, rows
}

// buildSoMMarks partitions the frame into bounded integer grid cells with stable row-major mark IDs 1..N.
func buildSoMMarks(width, height int) []GroundMark {
	cols, rows := somGrid(width, height)
	if cols == 0 || rows == 0 {
		return nil
	}
	marks := make([]GroundMark, 0, cols*rows)
	id := 1
	for r := 0; r < rows; r++ {
		y0 := r * height / rows
		y1 := (r + 1) * height / rows
		for c := 0; c < cols; c++ {
			x0 := c * width / cols
			x1 := (c + 1) * width / cols
			if x1 <= x0 || y1 <= y0 {
				continue
			}
			marks = append(marks, GroundMark{
				ID: id, X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0,
				CenterX: (x0 + x1) / 2, CenterY: (y0 + y1) / 2,
			})
			id++
		}
	}
	return marks
}

var (
	somMarkerColor = color.RGBA{R: 0xff, G: 0x2d, B: 0x95, A: 0xff}
	somLabelColor  = color.RGBA{R: 0x00, G: 0x00, B: 0x00, A: 0xff}
	somDigitColor  = color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
)

// somDigitGlyphs are crisp 5x7 bitmap glyphs for the digits 0-9 so marker labels render deterministically without
// external font dependencies.
var somDigitGlyphs = [10][7]string{
	{"01110", "10001", "10011", "10101", "11001", "10001", "01110"},
	{"00100", "01100", "00100", "00100", "00100", "00100", "01110"},
	{"01110", "10001", "00001", "00010", "00100", "01000", "11111"},
	{"11110", "00001", "00001", "01110", "00001", "00001", "11110"},
	{"00010", "00110", "01010", "10010", "11111", "00010", "00010"},
	{"11111", "10000", "11110", "00001", "00001", "10001", "01110"},
	{"00110", "01000", "10000", "11110", "10001", "10001", "01110"},
	{"11111", "00001", "00010", "00100", "01000", "01000", "01000"},
	{"01110", "10001", "10001", "01110", "10001", "10001", "01110"},
	{"01110", "10001", "10001", "01111", "00001", "00010", "01100"},
}

func fillRect(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	r = r.Intersect(img.Bounds())
	if r.Empty() {
		return
	}
	draw.Draw(img, r, &image.Uniform{C: c}, image.Point{}, draw.Src)
}

func drawRectOutline(img *image.RGBA, r image.Rectangle, thickness int, c color.RGBA) {
	r = r.Intersect(img.Bounds())
	if r.Empty() || thickness <= 0 {
		return
	}
	fillRect(img, image.Rect(r.Min.X, r.Min.Y, r.Max.X, min(r.Min.Y+thickness, r.Max.Y)), c)
	fillRect(img, image.Rect(r.Min.X, max(r.Min.Y, r.Max.Y-thickness), r.Max.X, r.Max.Y), c)
	fillRect(img, image.Rect(r.Min.X, r.Min.Y, min(r.Min.X+thickness, r.Max.X), r.Max.Y), c)
	fillRect(img, image.Rect(max(r.Min.X, r.Max.X-thickness), r.Min.Y, r.Max.X, r.Max.Y), c)
}

// drawSoMMark draws one crisp bounded cell border and numbered label fully clipped to the cell and image bounds.
func drawSoMMark(img *image.RGBA, mark GroundMark) {
	cell := image.Rect(mark.X, mark.Y, mark.X+mark.Width, mark.Y+mark.Height).Intersect(img.Bounds())
	if cell.Empty() {
		return
	}
	thickness := 1
	if cell.Dx() >= 24 && cell.Dy() >= 24 {
		thickness = 2
	}
	drawRectOutline(img, cell, thickness, somMarkerColor)

	label := strconv.Itoa(mark.ID)
	scale := 1
	if cell.Dx() >= 36 && cell.Dy() >= 28 {
		scale = 2
	}
	textW := len(label)*5*scale + (len(label)-1)*scale
	textH := 7 * scale
	pad := scale
	boxW, boxH := textW+2*pad, textH+2*pad
	bx := cell.Min.X + thickness + 1
	by := cell.Min.Y + thickness + 1
	if bx+boxW > cell.Max.X {
		bx = cell.Max.X - boxW
	}
	if by+boxH > cell.Max.Y {
		by = cell.Max.Y - boxH
	}
	if bx < cell.Min.X {
		bx = cell.Min.X
	}
	if by < cell.Min.Y {
		by = cell.Min.Y
	}
	box := image.Rect(bx, by, bx+boxW, by+boxH).Intersect(cell)
	if box.Empty() {
		return
	}
	fillRect(img, box, somLabelColor)
	cx, cy := bx+pad, by+pad
	for _, ch := range label {
		if ch < '0' || ch > '9' {
			continue
		}
		glyph := somDigitGlyphs[ch-'0']
		for row := 0; row < 7; row++ {
			line := glyph[row]
			for col := 0; col < 5; col++ {
				if line[col] != '1' {
					continue
				}
				px := cx + col*scale
				py := cy + row*scale
				fillRect(img, image.Rect(px, py, px+scale, py+scale).Intersect(box), somDigitColor)
			}
		}
		cx += 6 * scale
	}
}

// annotateSoMFrame validates a captured PNG/JPEG frame against byte, dimension and pixel caps, overlays the
// deterministic Set-of-Marks grid, and returns the annotated PNG with its mark table.
func annotateSoMFrame(raw []byte) (somAnnotation, error) {
	if len(raw) == 0 {
		return somAnnotation{}, groundingErrf(controlCodeGroundingFrame, "captured frame is empty")
	}
	if len(raw) > groundingMaxFrameBytes {
		return somAnnotation{}, groundingErrf(controlCodeGroundingFrame, "captured frame exceeds the byte limit")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return somAnnotation{}, groundingErrf(controlCodeGroundingFrame, "captured frame is not a decodable image")
	}
	if format != "png" && format != "jpeg" {
		return somAnnotation{}, groundingErrf(controlCodeGroundingFrame, "captured frame must be PNG or JPEG")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > groundingMaxFrameDimension || cfg.Height > groundingMaxFrameDimension ||
		int64(cfg.Width)*int64(cfg.Height) > int64(groundingMaxFramePixels) {
		return somAnnotation{}, groundingErrf(controlCodeGroundingFrame, "captured frame dimensions exceed the pixel limit")
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return somAnnotation{}, groundingErrf(controlCodeGroundingFrame, "captured frame could not be decoded")
	}
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= 0 || height <= 0 || width != cfg.Width || height != cfg.Height {
		return somAnnotation{}, groundingErrf(controlCodeGroundingFrame, "captured frame dimensions are inconsistent")
	}
	marks := buildSoMMarks(width, height)
	if len(marks) == 0 {
		return somAnnotation{}, groundingErrf(controlCodeGroundingFrame, "captured frame produced no Set-of-Marks candidates")
	}
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(dst, dst.Bounds(), img, bounds.Min, draw.Src)
	for _, mark := range marks {
		drawSoMMark(dst, mark)
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, dst); err != nil {
		return somAnnotation{}, groundingErrf(controlCodeGroundingFrame, "annotated frame could not be encoded")
	}
	if buf.Len() > groundingMaxAnnotatedBytes {
		return somAnnotation{}, groundingErrf(controlCodeGroundingFrame, "annotated frame exceeds the byte limit")
	}
	return somAnnotation{
		Frame:     buf.Bytes(),
		MediaType: "image/png",
		Width:     width,
		Height:    height,
		Marks:     marks,
	}, nil
}

// validateGroundResult enforces the fail-closed grounding result contract: no ambiguity, confidence at or above
// the minimum threshold, exactly one of mark ID or point, and strict image bounds.
func validateGroundResult(res GroundResult, marks []GroundMark, width, height int) (GroundPoint, string, string) {
	if res.Ambiguous || res.Candidates > 1 {
		return GroundPoint{}, controlCodeAmbiguousTarget, "visual grounder returned an ambiguous target"
	}
	if math.IsNaN(res.Confidence) || math.IsInf(res.Confidence, 0) || res.Confidence > 1 {
		return GroundPoint{}, controlCodeGroundingInvalid, "visual grounder returned an invalid confidence"
	}
	if res.Confidence < groundingMinConfidence {
		return GroundPoint{}, controlCodeGroundingLowConf, "visual grounder confidence is below the minimum threshold"
	}
	hasMark := res.MarkID != 0
	hasPoint := res.Point != nil
	if hasMark == hasPoint {
		return GroundPoint{}, controlCodeGroundingInvalid, "visual grounder must return exactly one mark id or point"
	}
	var p GroundPoint
	if hasMark {
		found := false
		for _, mark := range marks {
			if mark.ID == res.MarkID {
				p = GroundPoint{X: mark.CenterX, Y: mark.CenterY}
				found = true
				break
			}
		}
		if !found {
			return GroundPoint{}, controlCodeGroundingBounds, "visual grounder returned an out-of-bounds mark id"
		}
	} else {
		p = *res.Point
	}
	if p.X < 0 || p.Y < 0 || p.X >= width || p.Y >= height {
		return GroundPoint{}, controlCodeGroundingBounds, "visual grounder returned out-of-bounds coordinates"
	}
	return p, "", ""
}

func validGroundingWindow(w *proto.PersonaControlWindow) bool {
	if w == nil {
		return false
	}
	for _, v := range []float64{w.X, w.Y, w.Width, w.Height, w.Scale} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return w.Width > 0 && w.Height > 0 && w.Scale > 0
}

// mapGroundPoint maps a captured frame pixel into global display points using the target window geometry and fails
// closed when the window is unavailable, the frame does not match the window image, or the result is out of bounds.
func mapGroundPoint(tree *proto.PersonaControlTree, frameW, frameH int, p GroundPoint) (int, int, string, string) {
	if p.X < 0 || p.Y < 0 || p.X >= frameW || p.Y >= frameH {
		return 0, 0, controlCodeGroundingBounds, "grounded point is outside the captured frame"
	}
	var w *proto.PersonaControlWindow
	if tree != nil {
		w = tree.Window
	}
	if !validGroundingWindow(w) {
		return 0, 0, controlCodeCoordinateUnmapped,
			"persona_native cannot map grounded coordinates: the target window origin and scale could not be resolved"
	}
	if math.Abs(float64(frameW)-w.Width*w.Scale) > 1 || math.Abs(float64(frameH)-w.Height*w.Scale) > 1 {
		return 0, 0, controlCodeCoordinateUnmapped,
			"persona_native cannot map grounded coordinates: the captured frame does not match the target window"
	}
	gx := int(math.Round(w.X + float64(p.X)/w.Scale))
	gy := int(math.Round(w.Y + float64(p.Y)/w.Scale))
	if float64(gx) < w.X || float64(gx) > w.X+w.Width || float64(gy) < w.Y || float64(gy) > w.Y+w.Height {
		return 0, 0, controlCodeGroundingBounds, "grounded coordinates are outside the target window"
	}
	return gx, gy, "", ""
}

func groundingContextCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return controlCodeTimeout
	case errors.Is(err, context.Canceled):
		return controlCodeCanceled
	default:
		return ""
	}
}

func groundingBudget(ctx context.Context, state *batchExecState) time.Duration {
	if ctx != nil {
		if dl, ok := ctx.Deadline(); ok {
			return time.Until(dl)
		}
	}
	if state != nil {
		return time.Until(state.deadline)
	}
	return 0
}

func groundingTargetText(step proto.ControlBatchStep) string {
	parts := make([]string, 0, 4)
	if q := strings.TrimSpace(step.Query); q != "" {
		parts = append(parts, "query="+q)
	}
	if r := strings.TrimSpace(string(step.Role)); r != "" {
		parts = append(parts, "role="+r)
	}
	if t := strings.TrimSpace(step.Title); t != "" {
		parts = append(parts, "title="+t)
	}
	if ref := strings.TrimSpace(step.Ref); ref != "" {
		parts = append(parts, "ref="+ref)
	}
	out := strings.Join(parts, "; ")
	if len(out) > groundingTargetTextMaxBytes {
		out = out[:groundingTargetTextMaxBytes]
	}
	return out
}

type groundedTarget struct {
	Ref        string
	ImageX     int
	ImageY     int
	X          int
	Y          int
	MarkID     int
	Confidence float64
}

func (st *batchExecState) nextGroundedRef() string {
	st.groundSeq++
	return fmt.Sprintf("%s%d", groundingRefPrefix, st.groundSeq)
}

func groundedActionSupportsCoordinates(op string) bool {
	switch op {
	case "click", "double_click", "right_click", "focus":
		return true
	default:
		return false
	}
}

// callVisionGrounder invokes the injected grounder with a bounded timeout and a panic-safe asynchronous wait so a
// stuck grounder can never exceed the step or grounding deadline. No retry is attempted.
func callVisionGrounder(ctx context.Context, g VisionGrounder, req GroundRequest) (GroundResult, string, string) {
	if code := groundingContextCode(ctx.Err()); code != "" {
		return GroundResult{}, code, "visual grounding timed out or was canceled"
	}
	gctx, cancel := context.WithTimeout(ctx, groundingCallTimeout)
	defer cancel()
	type groundCallResult struct {
		res      GroundResult
		err      error
		panicked bool
	}
	ch := make(chan groundCallResult, 1)
	go func() {
		defer func() {
			if recover() != nil {
				ch <- groundCallResult{panicked: true}
			}
		}()
		res, err := g.Ground(gctx, req)
		ch <- groundCallResult{res: res, err: err}
	}()
	select {
	case <-gctx.Done():
		if code := groundingContextCode(gctx.Err()); code != "" {
			return GroundResult{}, code, "visual grounding timed out or was canceled"
		}
		return GroundResult{}, controlCodeGroundingFailed, "visual grounding failed"
	case out := <-ch:
		if out.panicked {
			return GroundResult{}, controlCodeGroundingFailed, "visual grounding failed"
		}
		if out.err != nil {
			if code := groundingContextCode(out.err); code != "" {
				return GroundResult{}, code, "visual grounding timed out or was canceled"
			}
			if code := groundingContextCode(gctx.Err()); code != "" {
				return GroundResult{}, code, "visual grounding timed out or was canceled"
			}
			return GroundResult{}, controlCodeGroundingFailed, "visual grounding failed"
		}
		return out.res, "", ""
	}
}

// protectedScreenVerdict applies the native protected-screen rules to one screen snapshot and action shape.
func protectedScreenVerdict(req proto.PersonaControlRequest, screen *proto.PersonaControlScreen, act *proto.PersonaControlAction) (string, string) {
	if screen == nil {
		return controlCodeProtected, "protected screen could not be verified"
	}
	var snap struct {
		Apps    []protectedapps.App    `json:"apps"`
		Windows []protectedapps.Window `json:"windows"`
	}
	raw, err := json.Marshal(screen)
	if err != nil {
		return controlCodeProtected, "protected screen could not be verified: " + err.Error()
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		return controlCodeProtected, "protected screen could not be verified: " + err.Error()
	}
	tool, args := batchActionGuardJSON(req, act)
	if v := protectedapps.NativeCheck("this Mac", snap.Apps, snap.Windows, tool, args); v.Why != "" {
		return controlCodeProtected, v.Why
	}
	return "", ""
}

// groundBatchTarget resolves one failed semantic find step through the configured VisionGrounder. It re-checks the
// protected-app guard before capture, validates the captured screen snapshot before invoking the grounder, validates
// the grounding result strictly, and maps the point into global display coordinates.
func (s *controlService) groundBatchTarget(ctx context.Context, state *batchExecState, step proto.ControlBatchStep) (groundedTarget, string, string) {
	if state.req.Grounding != personaGroundingV1 {
		return groundedTarget{}, controlCodeGroundingMissing, "visual grounding was not requested"
	}
	if code := groundingContextCode(ctx.Err()); code != "" {
		return groundedTarget{}, code, "visual grounding timed out or was canceled"
	}
	// Protected-app guard BEFORE capturing any frame or invoking the grounder.
	if code, reason := s.batchProtectedScreen(ctx, state.req, &proto.PersonaControlAction{Op: "click"}, groundingBudget(ctx, state)); code != "" {
		return groundedTarget{}, code, reason
	}
	if code := groundingContextCode(ctx.Err()); code != "" {
		return groundedTarget{}, code, "visual grounding timed out or was canceled"
	}
	grounder := currentVisionGrounder()
	if grounder == nil {
		return groundedTarget{}, controlCodeGroundingMissing, "visual grounding is not configured"
	}
	// Capture one bounded frame from the helper. The captured screen snapshot is re-checked below before any frame
	// bytes reach the grounder.
	captureBudget := groundingBudget(ctx, state)
	if captureBudget <= 0 {
		return groundedTarget{}, controlCodeTimeout, "no remaining grounding timeout budget"
	}
	captureCtx, cancelCapture := context.WithTimeout(ctx, captureBudget)
	defer cancelCapture()
	captureReq := proto.PersonaControlRequest{
		Op: "screen", Session: state.req.Session, App: state.req.App, PID: state.req.PID, WindowID: state.req.WindowID,
		Capture: true,
	}
	resp, rawFrame, err := s.callHelper(captureCtx, captureReq)
	if err != nil {
		if code := groundingContextCode(captureCtx.Err()); code != "" {
			return groundedTarget{}, code, "grounding frame capture timed out or was canceled"
		}
		if code := groundingContextCode(ctx.Err()); code != "" {
			return groundedTarget{}, code, "grounding frame capture timed out or was canceled"
		}
		if batchCallTimedOut(captureCtx, err) {
			return groundedTarget{}, controlCodeTimeout, "grounding frame capture timed out"
		}
		return groundedTarget{}, controlCodeGroundingCapture, "grounding frame capture failed"
	}
	if resp == nil || !resp.OK {
		return groundedTarget{}, controlCodeGroundingCapture, "helper refused the grounding frame capture"
	}
	if code, reason := protectedScreenVerdict(state.req, resp.Screen, &proto.PersonaControlAction{Op: "click"}); code != "" {
		return groundedTarget{}, code, reason
	}
	if len(rawFrame) == 0 {
		return groundedTarget{}, controlCodeGroundingCapture, "helper returned no grounding frame"
	}
	if code := groundingContextCode(ctx.Err()); code != "" {
		return groundedTarget{}, code, "visual grounding timed out or was canceled"
	}
	ann, err := annotateSoMFrame(rawFrame)
	if err != nil {
		code, reason := groundingFailureCode(err)
		return groundedTarget{}, code, reason
	}
	if code := groundingContextCode(ctx.Err()); code != "" {
		return groundedTarget{}, code, "visual grounding timed out or was canceled"
	}
	// Never log or receipt the frame bytes; the grounder sees only the annotated frame and mark table.
	req := GroundRequest{
		Protocol:  personaGroundingV1,
		Target:    groundingTargetText(step),
		Frame:     ann.Frame,
		MediaType: ann.MediaType,
		Width:     ann.Width,
		Height:    ann.Height,
		Marks:     ann.Marks,
	}
	res, code, reason := callVisionGrounder(ctx, grounder, req)
	if code != "" {
		return groundedTarget{}, code, reason
	}
	point, code, reason := validateGroundResult(res, ann.Marks, ann.Width, ann.Height)
	if code != "" {
		return groundedTarget{}, code, reason
	}
	gx, gy, code, reason := mapGroundPoint(state.lastTree, ann.Width, ann.Height, point)
	if code != "" {
		return groundedTarget{}, code, reason
	}
	ref := state.nextGroundedRef()
	out := groundedTarget{
		Ref: ref, ImageX: point.X, ImageY: point.Y, X: gx, Y: gy, MarkID: res.MarkID, Confidence: res.Confidence,
	}
	if state.grounded == nil {
		state.grounded = map[string]groundedTarget{}
	}
	state.grounded[ref] = out
	return out, "", ""
}
