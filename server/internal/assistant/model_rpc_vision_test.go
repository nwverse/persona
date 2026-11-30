package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func putStoredLaunchers(t *testing.T, s *Service, list []storedLauncher) {
	t.Helper()
	if err := s.putSetting(context.Background(), launchersManagedKey, list); err != nil {
		t.Fatalf("putStoredLaunchers: %v", err)
	}
}

func testVisionJPEGBytes() []byte {
	return []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0xFF, 0xD9}
}

func testVisionPNGBytes() []byte {
	return []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x00}
}

func testVisionWebPBytes() []byte {
	return []byte{'R', 'I', 'F', 'F', 0x10, 0x00, 0x00, 0x00, 'W', 'E', 'B', 'P', 'V', 'P', '8', ' '}
}

func TestExtensionCompleteMultimodalValidationBounds(t *testing.T) {
	s, _, _ := extensionModelService(t, "ok")
	jpegB64 := base64.StdEncoding.EncodeToString(testVisionJPEGBytes())
	pngB64 := base64.StdEncoding.EncodeToString(testVisionPNGBytes())

	// Build an oversize >4MiB image payload.
	oversizeRaw := append(testVisionJPEGBytes(), make([]byte, modelCallImageBytesMost+1)...)
	oversizeB64 := base64.StdEncoding.EncodeToString(oversizeRaw)

	// Build 9 valid tiny images (> modelCallImagesMost = 8).
	nineParts := make([]assistantwire.ModelContentPart, 0, 10)
	nineParts = append(nineParts, assistantwire.ModelContentPart{Type: assistantwire.ModelContentPartText, Text: "many"})
	for range 9 {
		nineParts = append(nineParts, assistantwire.ModelContentPart{
			Type:        assistantwire.ModelContentPartImage,
			MimeType:    assistantwire.ModelImageMIMEJPEG,
			ImageBase64: jpegB64,
		})
	}
	nineJSON, _ := json.Marshal(assistantwire.ModelCompleteParams{
		Messages: []assistantwire.ModelMessage{{Role: ai.RoleUser, Parts: nineParts}},
	})

	// Build 17 text parts (> modelCallPartsMost = 16).
	seventeenParts := make([]assistantwire.ModelContentPart, 17)
	for i := range seventeenParts {
		seventeenParts[i] = assistantwire.ModelContentPart{Type: assistantwire.ModelContentPartText, Text: "x"}
	}
	seventeenJSON, _ := json.Marshal(assistantwire.ModelCompleteParams{
		Messages: []assistantwire.ModelMessage{{Role: ai.RoleUser, Parts: seventeenParts}},
	})

	// Build 3 x 3 MiB images = 9 MiB (> modelCallTotalImageBytesMost = 8 MiB).
	threeMiBRaw := append(testVisionJPEGBytes(), make([]byte, (3<<20)-len(testVisionJPEGBytes()))...)
	threeMiBB64 := base64.StdEncoding.EncodeToString(threeMiBRaw)
	totalOverJSON, _ := json.Marshal(assistantwire.ModelCompleteParams{
		Messages: []assistantwire.ModelMessage{{
			Role: ai.RoleUser,
			Parts: []assistantwire.ModelContentPart{
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: threeMiBB64},
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: threeMiBB64},
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: threeMiBB64},
			},
		}},
	})

	oversizeJSON, _ := json.Marshal(assistantwire.ModelCompleteParams{
		Messages: []assistantwire.ModelMessage{{
			Role: ai.RoleUser,
			Parts: []assistantwire.ModelContentPart{
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: oversizeB64},
			},
		}},
	})

	badCases := map[string]string{
		"empty_content_and_no_parts": `{"messages":[{"role":"user"}]}`,
		"assistant_image_forbidden":  `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","parts":[{"type":"image","mime_type":"image/jpeg","image_base64":"` + jpegB64 + `"}]},{"role":"user","content":"next"}]}`,
		"unsupported_mime":           `{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/svg+xml","image_base64":"` + jpegB64 + `"}]}]}`,
		"mismatched_magic_jpeg_png":  `{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/jpeg","image_base64":"` + pngB64 + `"}]}]}`,
		"invalid_base64":             `{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/jpeg","image_base64":"!!!not-b64!!!"}]}]}`,
		"empty_image_base64":         `{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/jpeg","image_base64":""}]}]}`,
		"image_with_text_field":      `{"messages":[{"role":"user","parts":[{"type":"image","text":"bad","mime_type":"image/jpeg","image_base64":"` + jpegB64 + `"}]}]}`,
		"text_with_image_field":      `{"messages":[{"role":"user","parts":[{"type":"text","text":"hi","mime_type":"image/jpeg"}]}]}`,
		"empty_text_part":            `{"messages":[{"role":"user","parts":[{"type":"text","text":"   "}]}]}`,
		"unknown_part_type":          `{"messages":[{"role":"user","parts":[{"type":"audio","text":"hi"}]}]}`,
		"single_image_over_4mib":     string(oversizeJSON),
		"total_images_over_8":        string(nineJSON),
		"parts_over_16":              string(seventeenJSON),
		"total_image_bytes_over_8m":  string(totalOverJSON),
	}
	for name, body := range badCases {
		t.Run(name, func(t *testing.T) {
			if _, err := completeAs(s, "kb-curator", body); rpcCode(err) != bus.CodeInvalidParams {
				t.Fatalf("%s: got err=%v (code=%q), want invalid_params", name, err, rpcCode(err))
			}
		})
	}
}

func TestExtensionCompleteMultimodalEndToEndAndImageInputMetadata(t *testing.T) {
	s, f, _ := modelService(t)
	f.modelExts = []assistantwire.ModelExtension{{ID: "persona-phone", Name: "Persona Phone"}}

	var mu sync.Mutex
	var gotRequests []map[string]any
	var gotPaths []string
	var gotModels []string

	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		gotPaths = append(gotPaths, r.URL.Path)
		gotRequests = append(gotRequests, body)
		model, _ := body["model"].(string)
		gotModels = append(gotModels, model)
		mu.Unlock()

		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"model\":\"" + model + "\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"{\\\"action\\\":\\\"tap_xy\\\",\\\"x\\\":500,\\\"y\\\":900}\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":140,\"completion_tokens\":15}}\n\ndata: [DONE]\n\n"))
		case strings.HasSuffix(r.URL.Path, "/responses"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"saw responses image\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"" + model + "\",\"usage\":{\"input_tokens\":110,\"output_tokens\":12}}}\n\n"))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":       model,
				"stop_reason": "end_turn",
				"content":     []any{map[string]any{"type": "text", "text": "saw messages image"}},
				"usage":       map[string]any{"input_tokens": 130, "output_tokens": 11},
			})
		}
	}))
	defer gw.Close()

	keySealed, err := s.sealKey("test-provider-key")
	if err != nil {
		t.Fatal(err)
	}
	boolPtr := func(v bool) *bool { return &v }
	putStoredLaunchers(t, s, []storedLauncher{
		{
			ManagedLauncher: proto.ManagedLauncher{
				Kind:    "api",
				API:     "chat",
				Name:    "vision-chat",
				BaseURL: gw.URL + "/v1",
				Model:   "text-only-m",
				Models: []proto.ProviderModel{
					{ID: "text-only-m", Name: "Text Only", ImageInput: boolPtr(false)},
					{ID: "vision-m", Name: "Vision Model", ImageInput: boolPtr(true)},
					{ID: "unknown-meta-m", Name: "Unknown Meta"},
				},
			},
			KeySealed: keySealed,
		},
		{
			ManagedLauncher: proto.ManagedLauncher{
				Kind:    "api",
				API:     "messages",
				Name:    "vision-msg",
				BaseURL: gw.URL + "/v1",
				Model:   "claude-vision",
				Models:  []proto.ProviderModel{{ID: "claude-vision", ImageInput: boolPtr(true)}},
			},
			KeySealed: keySealed,
		},
		{
			ManagedLauncher: proto.ManagedLauncher{
				Kind:    "api",
				API:     "responses",
				Name:    "vision-resp",
				BaseURL: gw.URL + "/v1",
				Model:   "gpt-vision",
				Models:  []proto.ProviderModel{{ID: "gpt-vision", ImageInput: boolPtr(true)}},
			},
			KeySealed: keySealed,
		},
	})

	jpegB64 := base64.StdEncoding.EncodeToString(testVisionJPEGBytes())
	webpB64 := base64.StdEncoding.EncodeToString(testVisionWebPBytes())

	// 1. Bind extension.persona-phone to text-only-m (image_input: false) -> blocked locally with image_input_unsupported, 0 upstream requests!
	if r := modelRequest(s, "PATCH", "extension.persona-phone", `{"revision":0,"provider":"launcher.vision-chat","model":"text-only-m"}`); r.Code != 200 {
		t.Fatalf("patch text-only-m: %d %s", r.Code, r.Body.String())
	}
	imgParams, _ := json.Marshal(assistantwire.ModelCompleteParams{
		System: "ui planner",
		Messages: []assistantwire.ModelMessage{{
			Role: ai.RoleUser,
			Parts: []assistantwire.ModelContentPart{
				{Type: assistantwire.ModelContentPartText, Text: "find Dec 25"},
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: jpegB64},
			},
		}},
		JSONSchema: json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string"},"x":{"type":"integer"},"y":{"type":"integer"}}}`),
	})
	_, err = completeAs(s, "persona-phone", string(imgParams))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeImageInputUnsupported {
		t.Fatalf("text-only model: err = %v, want code %s", err, assistantwire.CodeImageInputUnsupported)
	}
	var info assistantwire.ModelImageInputUnsupported
	if json.Unmarshal(re.Data, &info) != nil || info.Model != "text-only-m" || info.Reason != "model_metadata_image_input_false" {
		t.Fatalf("unsupported data = %s (%+v)", string(re.Data), info)
	}
	mu.Lock()
	if len(gotRequests) != 0 {
		t.Fatalf("text-only model must not hit upstream, got %d requests", len(gotRequests))
	}
	mu.Unlock()

	// 2. Plain-text request on text-only-m still succeeds normally (backward compatibility).
	if _, err := completeAs(s, "persona-phone", `{"messages":[{"role":"user","content":"plain text step"}]}`); err != nil {
		t.Fatalf("plain text on text-only-m failed: %v", err)
	}
	mu.Lock()
	gotRequests = nil
	gotPaths = nil
	gotModels = nil
	mu.Unlock()

	// 3. Candidate chain [text-only-m, vision-m]: skips text-only-m without calling upstream and succeeds on vision-m!
	candParams, _ := json.Marshal(assistantwire.ModelCompleteParams{
		System: "ui planner",
		Models: []string{"text-only-m", "vision-m"},
		Messages: []assistantwire.ModelMessage{{
			Role:    ai.RoleUser,
			Content: "leading text",
			Parts: []assistantwire.ModelContentPart{
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: jpegB64},
			},
		}},
		JSONSchema: json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string"},"x":{"type":"integer"},"y":{"type":"integer"}}}`),
	})
	res, err := completeAs(s, "persona-phone", string(candParams))
	if err != nil {
		t.Fatalf("candidate vision fallback failed: %v", err)
	}
	if res.Candidate != "vision-m" || len(res.Attempts) != 1 || res.Attempts[0].Model != "text-only-m" || res.Attempts[0].Code != assistantwire.CodeImageInputUnsupported {
		t.Fatalf("unexpected candidate result: %+v", res)
	}
	if string(res.JSON) == "" {
		t.Fatalf("expected decoded json in result: %+v", res)
	}
	mu.Lock()
	if len(gotModels) != 1 || gotModels[0] != "vision-m" {
		t.Fatalf("upstream should only see vision-m, got %v", gotModels)
	}
	chatMsgs := gotRequests[0]["messages"].([]any)
	userContent := chatMsgs[len(chatMsgs)-1].(map[string]any)["content"].([]any)
	if len(userContent) != 2 || userContent[0].(map[string]any)["type"] != "text" || userContent[1].(map[string]any)["type"] != "image_url" {
		t.Fatalf("chat completions multimodal content = %#v", userContent)
	}
	mu.Unlock()

	// 4. Anthropic Messages + OpenAI Responses providers pass images through cleanly (including webp).
	for _, tc := range []struct {
		provider string
		model    string
		wantText string
		wantPath string
	}{
		{"launcher.vision-msg", "claude-vision", "saw messages image", "/v1/messages"},
		{"launcher.vision-resp", "gpt-vision", "saw responses image", "/v1/responses"},
	} {
		p := purposeOf(t, s, "extension.persona-phone")
		patchBody, _ := json.Marshal(map[string]any{"revision": p.Revision, "provider": tc.provider, "model": tc.model})
		if r := modelRequest(s, "PATCH", "extension.persona-phone", string(patchBody)); r.Code != 200 {
			t.Fatalf("patch %s: %d %s", tc.provider, r.Code, r.Body.String())
		}
		mu.Lock()
		gotPaths = nil
		mu.Unlock()
		webpParams, _ := json.Marshal(assistantwire.ModelCompleteParams{
			Messages: []assistantwire.ModelMessage{{
				Role: ai.RoleUser,
				Parts: []assistantwire.ModelContentPart{
					{Type: assistantwire.ModelContentPartText, Text: "look"},
					{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEWebP, ImageBase64: webpB64},
				},
			}},
		})
		out, err := completeAs(s, "persona-phone", string(webpParams))
		if err != nil || out.Text != tc.wantText {
			t.Fatalf("%s: out=%+v err=%v", tc.provider, out, err)
		}
		mu.Lock()
		if len(gotPaths) != 1 || gotPaths[0] != tc.wantPath {
			t.Fatalf("%s: gotPaths=%v want %s", tc.provider, gotPaths, tc.wantPath)
		}
		mu.Unlock()
	}
}

func TestExtensionCompleteUpstreamRejectsImageMapsToStructuredCode(t *testing.T) {
	s, f, _ := modelService(t)
	f.modelExts = []assistantwire.ModelExtension{{ID: "persona-phone", Name: "Persona Phone"}}

	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"This model does not support image input"}}`))
	}))
	defer gw.Close()

	keySealed, err := s.sealKey("test-key")
	if err != nil {
		t.Fatal(err)
	}
	putStoredLaunchers(t, s, []storedLauncher{{
		ManagedLauncher: proto.ManagedLauncher{
			Kind:    "api",
			API:     "chat",
			Name:    "unknown-gw",
			BaseURL: gw.URL + "/v1",
			Model:   "mystery-text",
			// ImageInput intentionally nil (unknown)
			Models: []proto.ProviderModel{{ID: "mystery-text"}},
		},
		KeySealed: keySealed,
	}})
	if r := modelRequest(s, "PATCH", "extension.persona-phone", `{"revision":0,"provider":"launcher.unknown-gw","model":"mystery-text"}`); r.Code != 200 {
		t.Fatalf("patch: %d %s", r.Code, r.Body.String())
	}
	jpegB64 := base64.StdEncoding.EncodeToString(testVisionJPEGBytes())
	params, _ := json.Marshal(assistantwire.ModelCompleteParams{
		Messages: []assistantwire.ModelMessage{{
			Role: ai.RoleUser,
			Parts: []assistantwire.ModelContentPart{
				{Type: assistantwire.ModelContentPartText, Text: "see"},
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: jpegB64},
			},
		}},
	})
	_, err = completeAs(s, "persona-phone", string(params))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeImageInputUnsupported {
		t.Fatalf("expected image_input_unsupported when upstream rejects image, got %v", err)
	}
}

func TestModelRunDefenseInDepthRejectsImages(t *testing.T) {
	s, _, _ := modelService(t)
	jpegB64 := base64.StdEncoding.EncodeToString(testVisionJPEGBytes())

	// Direct checkModelImageSupport rejects RunLauncher cleanly before spawning any CLI.
	err := s.checkModelImageSupport(context.Background(), "launcher.agy", ai.Config{RunLauncher: "agy", ViaMachine: "m1", Model: "gemini-4-neon"}, true)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeImageInputUnsupported {
		t.Fatalf("RunLauncher check = %v, want %s", err, assistantwire.CodeImageInputUnsupported)
	}

	// Defense-in-depth inside modelRun itself never inlines base64 into prompt text.
	_, err = s.modelRun(context.Background(), ai.Config{RunLauncher: "agy", ViaMachine: "m1"}, ai.Request{
		Messages: []ai.Message{{Role: ai.RoleUser, Content: "look"}},
		MessageParts: [][]ai.ContentPart{{
			ai.TextPart("look"),
			ai.ImagePart(ai.ImageMIMEJPEG, jpegB64),
		}},
	})
	if !ai.IsImageInputUnsupported(err) {
		t.Fatalf("modelRun with image = %v, want ErrImageInputUnsupported", err)
	}
}
