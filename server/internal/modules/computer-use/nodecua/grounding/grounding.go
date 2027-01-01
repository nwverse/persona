// Package grounding holds the plain wire data for the optional visual grounding fallback: the injected grounder
// contract, its request and result records, and the Set-of-Marks mark table.
//
//persona:layer contract
package grounding

import "context"

// GroundPoint is a point in captured frame pixels. The zero GroundPoint is the top-left frame pixel.
type GroundPoint struct {
	X int
	Y int
}

// GroundMark is one deterministic Set-of-Marks candidate in captured frame pixels. The zero GroundMark is no mark.
type GroundMark struct {
	ID      int
	X       int
	Y       int
	Width   int
	Height  int
	CenterX int
	CenterY int
}

// MediaType is the closed set of encoded frame media types carried by a grounding request.
type MediaType string

// MediaTypePNG is an annotated lossless PNG frame.
const MediaTypePNG MediaType = "image/png"

// GroundRequest is one visual grounding request. Frame is the annotated PNG produced by the deterministic SoM
// annotator; Marks describes the numbered markers drawn on it. Target is a short non-secret description of the
// semantic target lookup. The zero GroundRequest carries no frame or marks.
type GroundRequest struct {
	Protocol  string
	Target    string
	Frame     []byte
	MediaType MediaType
	Width     int
	Height    int
	Marks     []GroundMark
}

// GroundResult is the grounder's answer: exactly one of MarkID or Point, a confidence in [0, 1], and optional
// ambiguity signals. Ambiguous, Candidates > 1, low confidence, out-of-bounds or malformed results fail closed.
// The zero GroundResult names no target and has zero confidence.
type GroundResult struct {
	MarkID     int
	Point      *GroundPoint
	Confidence float64
	Ambiguous  bool
	Candidates int
}

// VisionGrounder is the injected visual grounding seam. Implementations may call a model or other service; the
// control module itself never performs external network calls. Ground must honor ctx cancellation and deadline.
type VisionGrounder interface {
	Ground(ctx context.Context, req GroundRequest) (GroundResult, error)
}
