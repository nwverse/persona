package voice

import (
	"encoding/base64"
	"errors"

	skydivecore "github.com/nwverse/persona/server/internal/skydive/contract"
)

// Realtime sends one item, while Volc wraps it in an items array.
func realtimeItem(item any) any {
	return map[string]any{"type": "conversation.item.create", "item": item}
}

func volcItem(item any) any {
	return map[string]any{"type": "conversation.item.create", "items": []any{item}}
}

func imageFrame(f skydivecore.ScreenFrame, wrap func(any) any) (any, error) {
	if len(f.Data) == 0 || !f.Format.Valid() {
		return nil, errors.New("invalid video frame")
	}
	image := map[string]any{"type": "input_image", "image_url": dataURL(f.Format, f.Data)}
	return wrap(map[string]any{"type": "message", "role": "user", "content": []any{image}}), nil
}

func functionFrame(c skydivecore.FunctionCall, wrap func(any) any) (any, error) {
	if c.CallID == "" || c.Name == "" {
		return nil, errors.New("function call requires call_id and name")
	}
	return wrap(map[string]any{"type": "function_call", "call_id": string(c.CallID), "name": c.Name, "arguments": c.Arguments}), nil
}

func interruptFrames(i skydivecore.Interruption, wrap func(any) any) []any {
	frames := []any{map[string]any{"type": "response.cancel"}, map[string]any{"type": "input_audio_buffer.clear"}}
	if i.Kind == skydivecore.InterruptHumanPreempt || i.Kind == skydivecore.InterruptEmergencyStop {
		frames = append(frames, wrap(map[string]any{"type": "message", "role": "system", "content": inputContent("skydive_" + string(i.Kind))}))
	}
	return frames
}

func modeFrame(m skydivecore.Mode, session map[string]any) (any, error) {
	if !m.Valid() {
		return nil, errors.New("invalid skydive mode")
	}
	session["metadata"] = map[string]any{"skydive_mode": string(m)}
	return map[string]any{"type": "session.update", "session": session}, nil
}

// ---- OpenAI Realtime GA (first provider) ----

func (realtimeWire) skydiveCapabilities() skydivecore.Capabilities {
	return skydivecore.Capabilities{Provider: skydivecore.ProviderRealtime, Video: true, FunctionCalling: true,
		ToolResult: true, Interruption: true, Mode: true}
}

func (realtimeWire) videoCapabilities() skydivecore.VideoWireCaps {
	return skydivecore.VideoWireCaps{MaxWidth: 1920, MaxHeight: 1200, MaxBytes: 512 << 10, MaxFPS: 4,
		Formats: []skydivecore.VideoFormat{skydivecore.VideoFormatJPEG, skydivecore.VideoFormatPNG}}
}

func (realtimeWire) videoFrame(f skydivecore.ScreenFrame) (any, error) {
	return imageFrame(f, realtimeItem)
}

func (realtimeWire) functionCall(c skydivecore.FunctionCall) (any, error) {
	return functionFrame(c, realtimeItem)
}

func (w realtimeWire) toolResult(r skydivecore.ToolResult) ([]any, error) {
	if r.CallID == "" {
		return nil, errors.New("tool result requires call_id")
	}
	return w.reply(string(r.CallID), r.Output, r.Final, ""), nil
}

func (realtimeWire) interrupt(i skydivecore.Interruption) []any {
	return interruptFrames(i, realtimeItem)
}

func (realtimeWire) mode(m skydivecore.Mode) (any, error) {
	return modeFrame(m, map[string]any{"type": "realtime"})
}

// ---- Volcengine Seed Realtime (second provider) ----

func (*volcWire) skydiveCapabilities() skydivecore.Capabilities {
	return skydivecore.Capabilities{Provider: skydivecore.ProviderVolc, Video: true, FunctionCalling: true,
		ToolResult: true, Interruption: true, Mode: true}
}

func (*volcWire) videoCapabilities() skydivecore.VideoWireCaps {
	return skydivecore.VideoWireCaps{MaxWidth: 1920, MaxHeight: 1200, MaxBytes: 512 << 10, MaxFPS: 4,
		Formats: []skydivecore.VideoFormat{skydivecore.VideoFormatJPEG}}
}

func (*volcWire) videoFrame(f skydivecore.ScreenFrame) (any, error) {
	return imageFrame(f, volcItem)
}

func (*volcWire) functionCall(c skydivecore.FunctionCall) (any, error) {
	return functionFrame(c, volcItem)
}

func (w *volcWire) toolResult(r skydivecore.ToolResult) ([]any, error) {
	if r.CallID == "" {
		return nil, errors.New("tool result requires call_id")
	}
	return w.reply(string(r.CallID), r.Output, r.Final, ""), nil
}

func (*volcWire) interrupt(i skydivecore.Interruption) []any {
	return interruptFrames(i, volcItem)
}

func (*volcWire) mode(m skydivecore.Mode) (any, error) {
	return modeFrame(m, map[string]any{})
}

// ---- Fake dialect (end-to-end tests) ----

func (fakeWire) skydiveCapabilities() skydivecore.Capabilities {
	return skydivecore.Capabilities{Provider: skydivecore.ProviderFake, Video: true, FunctionCalling: true,
		ToolResult: true, Interruption: true, Mode: true}
}

func (fakeWire) videoCapabilities() skydivecore.VideoWireCaps {
	return skydivecore.VideoWireCaps{MaxWidth: 1920, MaxHeight: 1200, MaxBytes: 512 << 10, MaxFPS: 4,
		Formats: []skydivecore.VideoFormat{skydivecore.VideoFormatJPEG, skydivecore.VideoFormatPNG}}
}

func (fakeWire) videoFrame(f skydivecore.ScreenFrame) (any, error) {
	if len(f.Data) == 0 || !f.Format.Valid() {
		return nil, errors.New("invalid video frame")
	}
	return map[string]any{"type": "fake.video", "seq": f.Seq, "width": f.Width, "height": f.Height,
		"format": string(f.Format), "data": base64.StdEncoding.EncodeToString(f.Data)}, nil
}

func (fakeWire) functionCall(c skydivecore.FunctionCall) (any, error) {
	return map[string]any{"type": "fake.function_call", "call_id": string(c.CallID), "name": c.Name, "arguments": c.Arguments}, nil
}

func (fakeWire) toolResult(r skydivecore.ToolResult) ([]any, error) {
	return []any{map[string]any{"type": "fake.tool_result", "call_id": string(r.CallID), "name": r.Name,
		"output": r.Output, "final": r.Final}}, nil
}

func (fakeWire) interrupt(i skydivecore.Interruption) []any {
	return []any{map[string]any{"type": "fake.interrupt", "kind": string(i.Kind), "reason": i.Reason}}
}

func (fakeWire) mode(m skydivecore.Mode) (any, error) {
	if !m.Valid() {
		return nil, errors.New("invalid skydive mode")
	}
	return map[string]any{"type": "fake.mode", "mode": string(m)}, nil
}
