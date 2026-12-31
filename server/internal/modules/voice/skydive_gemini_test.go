package voice

import (
	"encoding/base64"
	"encoding/json"
	"net/http"

	skydivecore "github.com/nwverse/persona/server/internal/skydive"
	"github.com/nwverse/persona/server/internal/skydive/voicewire"
)

// geminiLiveWire is the incremental Gemini Live adapter hook. It is not yet a user-selectable dialect; it is a
// test-only wire implementing the Skydive interfaces so a provider can be enabled without a production dialect.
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

func (geminiLiveWire) SkydiveCapabilities() skydiveCapabilities {
	return voicewire.GeminiCapabilities()
}
func (geminiLiveWire) VideoCapabilities() videoWireCaps      { return voicewire.GeminiVideoCapabilities() }
func (geminiLiveWire) VideoFrame(f screenFrame) (any, error) { return voicewire.GeminiVideoFrame(f) }
func (geminiLiveWire) FunctionCall(c typedFunctionCall) (any, error) {
	return voicewire.GeminiFunctionCall(c)
}
func (geminiLiveWire) ToolResult(r typedToolResult) ([]any, error) {
	return voicewire.GeminiToolResult(r)
}
func (geminiLiveWire) Interrupt(i interruption) []any { return voicewire.GeminiInterrupt(i) }
func (geminiLiveWire) Mode(m skydivecore.Mode) (any, error) {
	return voicewire.GeminiMode(m)
}
