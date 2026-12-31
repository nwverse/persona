// Package voicewire is the model-neutral Skydive voice wire contract: interfaces, capability negotiation, provider
// frame helpers and ControlBatch validation shared by the voice module and its tests.
//
//persona:layer contract
package voicewire

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/skydive"
)

// ErrUnsupported reports that a voice wire does not implement Skydive negotiation.
var ErrUnsupported = errors.New("skydive is not supported by this voice dialect")

// SkydiveWire is implemented by wires that negotiate Skydive capabilities.
type SkydiveWire interface {
	SkydiveCapabilities() skydive.Capabilities
}

// VideoInputWire is implemented by wires that accept adaptive screen frames.
type VideoInputWire interface {
	VideoCapabilities() skydive.VideoWireCaps
	VideoFrame(skydive.ScreenFrame) (any, error)
}

// FunctionCallingWire encodes a typed function call item for its provider dialect.
type FunctionCallingWire interface {
	FunctionCall(skydive.TypedFunctionCall) (any, error)
}

// ToolResultWire encodes a typed function result for its provider dialect.
type ToolResultWire interface {
	ToolResult(skydive.TypedToolResult) ([]any, error)
}

// InterruptionWire encodes the provider's immediate cancellation frames.
type InterruptionWire interface {
	Interrupt(skydive.Interruption) []any
}

// ModeWire encodes the provider's co-pilot / autopilot / emergency-stop mode frame.
type ModeWire interface {
	Mode(skydive.Mode) (any, error)
}

// Negotiate intersects a call's request with what the wire supports and fails closed on a missing capability.
func Negotiate(w any, req skydive.Request) (skydive.Capabilities, error) {
	sw, ok := w.(SkydiveWire)
	if !ok {
		return skydive.Capabilities{}, ErrUnsupported
	}
	caps := sw.SkydiveCapabilities()
	switch {
	case req.Video && !caps.Video:
		return caps, fmt.Errorf("skydive video is not supported by %s", caps.Provider)
	case req.FunctionCalling && !caps.FunctionCalling:
		return caps, fmt.Errorf("skydive function calling is not supported by %s", caps.Provider)
	case req.ToolResult && !caps.ToolResult:
		return caps, fmt.Errorf("skydive tool results are not supported by %s", caps.Provider)
	case req.Interruption && !caps.Interruption:
		return caps, fmt.Errorf("skydive interruption is not supported by %s", caps.Provider)
	case req.Mode && !caps.Mode:
		return caps, fmt.Errorf("skydive mode is not supported by %s", caps.Provider)
	}
	return caps, nil
}

// ToolResultFrames returns the wire's typed tool-result frames when it implements ToolResultWire.
func ToolResultFrames(w any, res skydive.TypedToolResult) ([]any, bool) {
	tw, ok := w.(ToolResultWire)
	if !ok {
		return nil, false
	}
	frames, err := tw.ToolResult(res)
	if err != nil || len(frames) == 0 {
		return nil, false
	}
	return frames, true
}

// DataURL encodes one screen frame as a data URL.
func DataURL(format skydive.VideoFormat, data []byte) string {
	mime := "image/jpeg"
	if format == skydive.VideoFormatPNG {
		mime = "image/png"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// DecodeVideoFrame decodes the app's base64 screen frame into a ScreenFrame.
func DecodeVideoFrame(frame, format string, width, height int, seq uint64) (skydive.ScreenFrame, error) {
	if frame == "" {
		return skydive.ScreenFrame{}, errors.New("empty frame")
	}
	data, err := base64.StdEncoding.DecodeString(frame)
	if err != nil {
		return skydive.ScreenFrame{}, err
	}
	f := skydive.VideoFormat(format)
	if f == "" {
		f = skydive.VideoFormatJPEG
	}
	return skydive.ScreenFrame{Data: data, Width: width, Height: height, Format: f, Seq: seq}, nil
}

// ValidateBatch enforces the static ControlBatch boundary: typed DSL validation, protected-app fail-closed and the
// zero-plaintext secret boundary. The hub re-checks all three authoritatively.
func ValidateBatch(app string, batch proto.ControlBatch, isProtected func(string) bool) error {
	if err := batch.Validate(); err != nil {
		return &skydive.Error{Code: skydive.CodeBatchInvalid, Message: err.Error()}
	}
	if app != "" && isProtected != nil && isProtected(app) {
		return &skydive.Error{Code: skydive.CodeProtectedApp, Message: "protected apps cannot receive control batches"}
	}
	for _, step := range batch.Steps {
		if stepHasSecret(step) {
			return &skydive.Error{Code: skydive.CodeSecretPlaintext, Message: "secret references and plaintext fills are refused in ControlBatch; use the existing fill ticket"}
		}
	}
	return nil
}

func stepHasSecret(step proto.ControlBatchStep) bool {
	for _, text := range []string{step.Query, step.Title, step.Expected} {
		if hasSecretMarker(text) {
			return true
		}
	}
	if step.Action != nil && (hasSecretMarker(step.Action.Text) || hasSecretMarker(step.Action.Key)) {
		return true
	}
	if step.Fallback != nil {
		return stepHasSecret(*step.Fallback)
	}
	return false
}

func hasSecretMarker(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return strings.Contains(low, "op://") || strings.Contains(low, "secret://") || strings.HasPrefix(low, "onepassword:")
}

// RefusalJSON is the model-facing refusal for a Skydive tool call.
func RefusalJSON(code skydive.ErrorCode, reason string) string {
	b, _ := json.Marshal(map[string]any{"ok": false, "code": string(code), "reason": reason})
	return string(b)
}

// JSON is the compact JSON encoding of a successful Skydive tool answer.
func JSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
