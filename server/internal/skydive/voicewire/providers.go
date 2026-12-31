package voicewire

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/skydive"
)

const commentaryRunes = 3900

type contentPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func inputContent(s string) []contentPart { return []contentPart{{Type: "input_text", Text: s}} }

func clipRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ---- OpenAI Realtime GA (first provider) ----

// RealtimeCapabilities returns the OpenAI Realtime GA Skydive capabilities.
func RealtimeCapabilities() skydive.Capabilities {
	return skydive.Capabilities{Provider: skydive.ProviderRealtime, Video: true, FunctionCalling: true,
		ToolResult: true, Interruption: true, Mode: true}
}

// RealtimeVideoCapabilities returns what the OpenAI Realtime GA wire accepts on the video input channel.
func RealtimeVideoCapabilities() skydive.VideoWireCaps {
	return skydive.VideoWireCaps{MaxWidth: 1920, MaxHeight: 1200, MaxBytes: 512 << 10, MaxFPS: 4,
		Formats: []skydive.VideoFormat{skydive.VideoFormatJPEG, skydive.VideoFormatPNG}}
}

// RealtimeVideoFrame encodes one screen frame for the OpenAI Realtime GA wire.
func RealtimeVideoFrame(f skydive.ScreenFrame) (any, error) {
	if len(f.Data) == 0 || !f.Format.Valid() {
		return nil, errors.New("invalid video frame")
	}
	return map[string]any{
		"type": "conversation.item.create",
		"item": map[string]any{
			"type": "message",
			"role": "user",
			"content": []any{map[string]any{
				"type":      "input_image",
				"image_url": DataURL(f.Format, f.Data),
			}},
		},
	}, nil
}

// RealtimeFunctionCall encodes one typed function call for the OpenAI Realtime GA wire.
func RealtimeFunctionCall(c skydive.TypedFunctionCall) (any, error) {
	if c.CallID == "" || c.Name == "" {
		return nil, errors.New("function call requires call_id and name")
	}
	return map[string]any{
		"type": "conversation.item.create",
		"item": map[string]any{
			"type":      "function_call",
			"call_id":   string(c.CallID),
			"name":      c.Name,
			"arguments": c.Arguments,
		},
	}, nil
}

// RealtimeToolResult encodes one typed tool result for the OpenAI Realtime GA wire.
func RealtimeToolResult(r skydive.TypedToolResult) ([]any, error) {
	if r.CallID == "" {
		return nil, errors.New("tool result requires call_id")
	}
	frames := []any{map[string]any{
		"type": "conversation.item.create",
		"item": map[string]any{
			"type":    "function_call_output",
			"call_id": string(r.CallID),
			"output":  clipRunes(r.Output, commentaryRunes),
		},
	}}
	if r.Final {
		frames = append(frames, map[string]any{"type": "response.create"})
	}
	return frames, nil
}

// RealtimeInterrupt encodes cancellation frames for the OpenAI Realtime GA wire.
func RealtimeInterrupt(i skydive.Interruption) []any {
	frames := []any{
		map[string]any{"type": "response.cancel"},
		map[string]any{"type": "input_audio_buffer.clear"},
	}
	if i.Kind == skydive.InterruptHumanPreempt || i.Kind == skydive.InterruptEmergencyStop {
		frames = append(frames, map[string]any{
			"type": "conversation.item.create",
			"item": map[string]any{
				"type":    "message",
				"role":    "system",
				"content": inputContent("skydive_" + string(i.Kind)),
			},
		})
	}
	return frames
}

// RealtimeMode encodes a mode update for the OpenAI Realtime GA wire.
func RealtimeMode(m skydive.Mode) (any, error) {
	if !m.Valid() {
		return nil, errors.New("invalid skydive mode")
	}
	return map[string]any{
		"type": "session.update",
		"session": map[string]any{
			"type":     "realtime",
			"metadata": map[string]any{"skydive_mode": string(m)},
		},
	}, nil
}

// ---- Volcengine Seed Realtime (second provider) ----

// VolcCapabilities returns the Volcengine Seed Realtime Skydive capabilities.
func VolcCapabilities() skydive.Capabilities {
	return skydive.Capabilities{Provider: skydive.ProviderVolc, Video: true, FunctionCalling: true,
		ToolResult: true, Interruption: true, Mode: true}
}

// VolcVideoCapabilities returns what the Volcengine Seed Realtime wire accepts on the video input channel.
func VolcVideoCapabilities() skydive.VideoWireCaps {
	return skydive.VideoWireCaps{MaxWidth: 1920, MaxHeight: 1200, MaxBytes: 512 << 10, MaxFPS: 4,
		Formats: []skydive.VideoFormat{skydive.VideoFormatJPEG}}
}

// VolcVideoFrame encodes one screen frame for the Volcengine Seed Realtime wire.
func VolcVideoFrame(f skydive.ScreenFrame) (any, error) {
	if len(f.Data) == 0 || !f.Format.Valid() {
		return nil, errors.New("invalid video frame")
	}
	return map[string]any{
		"type": "conversation.item.create",
		"items": []any{map[string]any{
			"type": "message",
			"role": "user",
			"content": []any{map[string]any{
				"type":      "input_image",
				"image_url": DataURL(f.Format, f.Data),
			}},
		}},
	}, nil
}

// VolcFunctionCall encodes one typed function call for the Volcengine Seed Realtime wire.
func VolcFunctionCall(c skydive.TypedFunctionCall) (any, error) {
	if c.CallID == "" || c.Name == "" {
		return nil, errors.New("function call requires call_id and name")
	}
	return map[string]any{
		"type": "conversation.item.create",
		"items": []any{map[string]any{
			"type":      "function_call",
			"call_id":   string(c.CallID),
			"name":      c.Name,
			"arguments": c.Arguments,
		}},
	}, nil
}

// VolcToolResult encodes one typed tool result for the Volcengine Seed Realtime wire.
func VolcToolResult(r skydive.TypedToolResult) ([]any, error) {
	if r.CallID == "" {
		return nil, errors.New("tool result requires call_id")
	}
	return []any{map[string]any{
		"type": "conversation.item.create",
		"items": []any{map[string]any{
			"call_id": string(r.CallID),
			"role":    "tool",
			"content": inputContent(clipRunes(r.Output, commentaryRunes)),
		}},
	}}, nil
}

// VolcInterrupt encodes cancellation frames for the Volcengine Seed Realtime wire.
func VolcInterrupt(i skydive.Interruption) []any {
	frames := []any{
		map[string]any{"type": "response.cancel"},
		map[string]any{"type": "input_audio_buffer.clear"},
	}
	if i.Kind == skydive.InterruptHumanPreempt || i.Kind == skydive.InterruptEmergencyStop {
		frames = append(frames, map[string]any{
			"type": "conversation.item.create",
			"items": []any{map[string]any{
				"type":    "message",
				"role":    "system",
				"content": inputContent("skydive_" + string(i.Kind)),
			}},
		})
	}
	return frames
}

// VolcMode encodes a mode update for the Volcengine Seed Realtime wire.
func VolcMode(m skydive.Mode) (any, error) {
	if !m.Valid() {
		return nil, errors.New("invalid skydive mode")
	}
	return map[string]any{
		"type": "session.update",
		"session": map[string]any{
			"metadata": map[string]any{"skydive_mode": string(m)},
		},
	}, nil
}

// ---- Gemini Live (third provider, incremental adapter hook) ----

// GeminiCapabilities returns the Gemini Live Skydive capabilities.
func GeminiCapabilities() skydive.Capabilities {
	return skydive.Capabilities{Provider: skydive.ProviderGemini, Video: true, FunctionCalling: true,
		ToolResult: true, Interruption: true, Mode: true}
}

// GeminiVideoCapabilities returns what the Gemini Live wire accepts on the video input channel.
func GeminiVideoCapabilities() skydive.VideoWireCaps {
	return skydive.VideoWireCaps{MaxWidth: 1920, MaxHeight: 1200, MaxBytes: 512 << 10, MaxFPS: 2,
		Formats: []skydive.VideoFormat{skydive.VideoFormatJPEG}}
}

// GeminiVideoFrame encodes one screen frame for the Gemini Live wire.
func GeminiVideoFrame(f skydive.ScreenFrame) (any, error) {
	if len(f.Data) == 0 || !f.Format.Valid() {
		return nil, errors.New("invalid video frame")
	}
	mime := "image/jpeg"
	if f.Format == skydive.VideoFormatPNG {
		mime = "image/png"
	}
	return map[string]any{"realtimeInput": map[string]any{"mediaChunks": []any{map[string]any{
		"mimeType": mime, "data": base64.StdEncoding.EncodeToString(f.Data),
	}}}}, nil
}

// GeminiFunctionCall encodes one typed function call for the Gemini Live wire.
func GeminiFunctionCall(c skydive.TypedFunctionCall) (any, error) {
	if c.CallID == "" || c.Name == "" {
		return nil, errors.New("function call requires call_id and name")
	}
	var args any = map[string]any{}
	if strings.TrimSpace(c.Arguments) != "" {
		_ = json.Unmarshal([]byte(c.Arguments), &args)
	}
	return map[string]any{"toolCall": map[string]any{"functionCalls": []any{map[string]any{
		"id": string(c.CallID), "name": c.Name, "args": args,
	}}}}, nil
}

// GeminiToolResult encodes one typed tool result for the Gemini Live wire.
func GeminiToolResult(r skydive.TypedToolResult) ([]any, error) {
	if r.CallID == "" {
		return nil, errors.New("tool result requires call_id")
	}
	return []any{map[string]any{"toolResponse": map[string]any{"functionResponses": []any{map[string]any{
		"id":       string(r.CallID),
		"response": map[string]any{"output": clipRunes(r.Output, commentaryRunes)},
	}}}}}, nil
}

// GeminiInterrupt encodes cancellation frames for the Gemini Live wire.
func GeminiInterrupt(i skydive.Interruption) []any {
	frames := []any{map[string]any{"realtimeInput": map[string]any{"audioStreamEnd": true}}}
	if i.Kind == skydive.InterruptHumanPreempt || i.Kind == skydive.InterruptEmergencyStop {
		frames = append(frames, map[string]any{"clientContent": map[string]any{
			"turns":        []any{},
			"turnComplete": false,
		}, "metadata": map[string]any{"skydive_interrupt": string(i.Kind)}})
	}
	return frames
}

// GeminiMode encodes a mode update for the Gemini Live wire.
func GeminiMode(m skydive.Mode) (any, error) {
	if !m.Valid() {
		return nil, errors.New("invalid skydive mode")
	}
	return map[string]any{"clientContent": map[string]any{
		"turns":        []any{},
		"turnComplete": false,
	}, "metadata": map[string]any{"skydive_mode": string(m)}}, nil
}

// ---- Fake dialect (end-to-end tests) ----

// FakeCapabilities returns the fake test wire's Skydive capabilities.
func FakeCapabilities() skydive.Capabilities {
	return skydive.Capabilities{Provider: skydive.ProviderFake, Video: true, FunctionCalling: true,
		ToolResult: true, Interruption: true, Mode: true}
}

// FakeVideoCapabilities returns what the fake test wire accepts on the video input channel.
func FakeVideoCapabilities() skydive.VideoWireCaps {
	return skydive.VideoWireCaps{MaxWidth: 1920, MaxHeight: 1200, MaxBytes: 512 << 10, MaxFPS: 4,
		Formats: []skydive.VideoFormat{skydive.VideoFormatJPEG, skydive.VideoFormatPNG}}
}

// FakeVideoFrame encodes one screen frame for the fake test wire.
func FakeVideoFrame(f skydive.ScreenFrame) (any, error) {
	if len(f.Data) == 0 || !f.Format.Valid() {
		return nil, errors.New("invalid video frame")
	}
	return map[string]any{"type": "fake.video", "seq": f.Seq, "width": f.Width, "height": f.Height,
		"format": string(f.Format), "data": base64.StdEncoding.EncodeToString(f.Data)}, nil
}

// FakeFunctionCall encodes one typed function call for the fake test wire.
func FakeFunctionCall(c skydive.TypedFunctionCall) (any, error) {
	return map[string]any{"type": "fake.function_call", "call_id": string(c.CallID), "name": c.Name, "arguments": c.Arguments}, nil
}

// FakeToolResult encodes one typed tool result for the fake test wire.
func FakeToolResult(r skydive.TypedToolResult) ([]any, error) {
	return []any{map[string]any{"type": "fake.tool_result", "call_id": string(r.CallID), "name": r.Name,
		"output": r.Output, "final": r.Final}}, nil
}

// FakeInterrupt encodes cancellation frames for the fake test wire.
func FakeInterrupt(i skydive.Interruption) []any {
	return []any{map[string]any{"type": "fake.interrupt", "kind": string(i.Kind), "reason": i.Reason}}
}

// FakeMode encodes a mode update for the fake test wire.
func FakeMode(m skydive.Mode) (any, error) {
	if !m.Valid() {
		return nil, errors.New("invalid skydive mode")
	}
	return map[string]any{"type": "fake.mode", "mode": string(m)}, nil
}
