package wire

import (
	"encoding/json"
	"testing"
)

func TestModelCompleteVisionSchemaCompatibility(t *testing.T) {
	// 1. Legacy plain-text ModelMessage remains 100% valid.
	legacy, err := json.Marshal(ModelCompleteParams{
		System:   "sys",
		Messages: []ModelMessage{{Role: ModelRoleUser, Content: "hello"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateJSON("ModelCompleteParams", legacy); err != nil {
		t.Fatalf("legacy ModelCompleteParams rejected: %v", err)
	}

	// 2. Multimodal ModelMessage with Parts (text + image) validates cleanly.
	multimodal, err := json.Marshal(ModelCompleteParams{
		Messages: []ModelMessage{{
			Role: ModelRoleUser,
			Parts: []ModelContentPart{
				{Type: ModelContentPartTypeText, Text: "inspect screenshot"},
				{Type: ModelContentPartTypeImage, MimeType: "image/jpeg", ImageBase64: "/9j/4AAQ"},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateJSON("ModelCompleteParams", multimodal); err != nil {
		t.Fatalf("multimodal ModelCompleteParams rejected: %v", err)
	}

	// 3. Invalid mime_type and unknown part type are rejected by the schema.
	badMime := []byte(`{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/svg+xml","image_base64":"AAAA"}]}]}`)
	if err := ValidateJSON("ModelCompleteParams", badMime); err == nil {
		t.Fatal("expected schema to reject unsupported mime_type image/svg+xml")
	}
	badPartType := []byte(`{"messages":[{"role":"user","parts":[{"type":"video","text":"x"}]}]}`)
	if err := ValidateJSON("ModelCompleteParams", badPartType); err == nil {
		t.Fatal("expected schema to reject unknown part type")
	}
	if !ModelContentPartTypeText.Valid() || !ModelContentPartTypeImage.Valid() || ModelContentPartType("audio").Valid() {
		t.Fatal("ModelContentPartType.Valid() mismatch")
	}
	if ModelErrorCodeImageInputUnsupported != "image_input_unsupported" {
		t.Fatalf("unexpected error code %q", ModelErrorCodeImageInputUnsupported)
	}
}
