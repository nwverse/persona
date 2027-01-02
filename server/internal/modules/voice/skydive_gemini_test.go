package voice

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	skydivecore "github.com/nwverse/persona/server/internal/skydive/contract"
)

// ---- Gemini Live (third provider, incremental adapter hook) ----

// geminiLiveWire is the incremental Gemini Live adapter hook. It is not yet a user-selectable dialect; it implements
// the wire and Skydive interfaces so a provider can be enabled without changing the model-neutral contract.
type geminiLiveWire struct{}

func (geminiLiveWire) url(base, _ string) (string, error) { return base, nil }
func (geminiLiveWire) header() http.Header                { return http.Header{} }

func (geminiLiveWire) start(s session) any {
	setup := map[string]any{
		"model": s.Model,
		"generationConfig": map[string]any{
			"responseModalities": []string{"AUDIO"},
		},
	}
	if s.Instructions != "" {
		setup["systemInstruction"] = map[string]any{"parts": []any{map[string]any{"text": s.Instructions}}}
	}
	if len(s.Tools) > 0 {
		setup["tools"] = s.Tools
	}
	if s.Skydive != nil && s.Skydive.Enabled {
		setup["skydive"] = map[string]any{
			"version": 1,
			"mode":    string(s.Skydive.Mode),
			"video":   s.Skydive.Video,
		}
	}
	return map[string]any{"type": "setup", "setup": setup}
}

func (geminiLiveWire) audio(pcm []byte) any {
	return map[string]any{"realtimeInput": map[string]any{"mediaChunks": []any{map[string]any{
		"mimeType": "audio/pcm;rate=16000", "data": base64.StdEncoding.EncodeToString(pcm),
	}}}}
}

func (geminiLiveWire) text(s string) any {
	return map[string]any{"clientContent": map[string]any{
		"turns":        []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": clipRunes(s, commentaryRunes)}}}},
		"turnComplete": true,
	}}
}

func (w geminiLiveWire) say(s, _ string) []any { return []any{w.text(s)} }

func (geminiLiveWire) reply(delegation, s string, final bool, _ string) []any {
	if delegation == "" {
		return []any{geminiLiveWire{}.text(s)}
	}
	return []any{map[string]any{"toolResponse": map[string]any{"functionResponses": []any{map[string]any{
		"id":       delegation,
		"response": map[string]any{"output": clipRunes(s, commentaryRunes)},
	}}}}}
}

func (geminiLiveWire) acks() bool         { return false }
func (geminiLiveWire) close() any         { return map[string]any{"type": "close"} }
func (geminiLiveWire) outputRate(int) int { return 24000 }

func (geminiLiveWire) decode(raw []byte) []event {
	var f struct {
		SetupComplete map[string]any `json:"setupComplete"`
		ServerContent struct {
			ModelTurn struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"modelTurn"`
			TurnComplete bool `json:"turnComplete"`
			Interrupted  bool `json:"interrupted"`
		} `json:"serverContent"`
		ToolCall struct {
			FunctionCalls []struct {
				ID   string          `json:"id"`
				Name string          `json:"name"`
				Args json.RawMessage `json:"args"`
			} `json:"functionCalls"`
		} `json:"toolCall"`
	}
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	var out []event
	if f.SetupComplete != nil {
		out = append(out, event{kind: evStarted, rate: 24000})
	}
	for _, p := range f.ServerContent.ModelTurn.Parts {
		if p.Text != "" {
			out = append(out, event{kind: evAssistant, text: p.Text, name: "transcript"})
		}
	}
	if f.ServerContent.Interrupted {
		out = append(out, event{kind: evInterrupted})
	}
	if f.ServerContent.TurnComplete {
		out = append(out, event{kind: evTurnEnd})
	}
	for _, c := range f.ToolCall.FunctionCalls {
		out = append(out, callEvents(c.ID, c.Name, string(c.Args))...)
	}
	return out
}

func (geminiLiveWire) skydiveCapabilities() skydivecore.Capabilities {
	return skydivecore.Capabilities{Provider: skydivecore.ProviderGemini, Video: true, FunctionCalling: true,
		ToolResult: true, Interruption: true, Mode: true}
}

func (geminiLiveWire) videoCapabilities() skydivecore.VideoWireCaps {
	return skydivecore.VideoWireCaps{MaxWidth: 1920, MaxHeight: 1200, MaxBytes: 512 << 10, MaxFPS: 2,
		Formats: []skydivecore.VideoFormat{skydivecore.VideoFormatJPEG}}
}

func (geminiLiveWire) videoFrame(f skydivecore.ScreenFrame) (any, error) {
	if len(f.Data) == 0 || !f.Format.Valid() {
		return nil, errors.New("invalid video frame")
	}
	mime := "image/jpeg"
	if f.Format == skydivecore.VideoFormatPNG {
		mime = "image/png"
	}
	return map[string]any{"realtimeInput": map[string]any{"mediaChunks": []any{map[string]any{
		"mimeType": mime, "data": base64.StdEncoding.EncodeToString(f.Data),
	}}}}, nil
}

func (geminiLiveWire) functionCall(c skydivecore.FunctionCall) (any, error) {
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

func (w geminiLiveWire) toolResult(r skydivecore.ToolResult) ([]any, error) {
	if r.CallID == "" {
		return nil, errors.New("tool result requires call_id")
	}
	return w.reply(string(r.CallID), r.Output, r.Final, ""), nil
}

func (geminiLiveWire) interrupt(i skydivecore.Interruption) []any {
	frames := []any{map[string]any{"realtimeInput": map[string]any{"audioStreamEnd": true}}}
	if i.Kind == skydivecore.InterruptHumanPreempt || i.Kind == skydivecore.InterruptEmergencyStop {
		frames = append(frames, map[string]any{"clientContent": map[string]any{
			"turns":        []any{},
			"turnComplete": false,
		}, "metadata": map[string]any{"skydive_interrupt": string(i.Kind)}})
	}
	return frames
}

func (geminiLiveWire) mode(m skydivecore.Mode) (any, error) {
	if !m.Valid() {
		return nil, errors.New("invalid skydive mode")
	}
	return map[string]any{"clientContent": map[string]any{
		"turns":        []any{},
		"turnComplete": false,
	}, "metadata": map[string]any{"skydive_mode": string(m)}}, nil
}
