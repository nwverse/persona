package codexdialog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/screen"
)

func TestQuestionDraftProtectsMultilineEditor(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "screen", "testdata", "codex-0.163.0-async-expanded-120.txt"))
	if err != nil {
		t.Fatal(err)
	}
	panel := string(data)
	empty := screen.ParseDialog(panel)
	if _, present := QuestionDraft(panel, empty); empty == nil || present {
		t.Fatal("the empty Other option was treated as a draft")
	}
	inline := strings.Replace(panel, "4. Other", "4. Local draft", 1)
	edited := screen.ParseDialog(inline)
	if edited == nil || edited.Rev != empty.Rev {
		t.Fatal("the inline draft did not match the original question revision")
	}
	if draft, present := QuestionDraft(inline, edited); !present || draft != "Local draft" {
		t.Fatalf("the inline draft was lost with an unchanged revision: %q", draft)
	}
	multiline := strings.Replace(panel, "4. Other", "4. Other\n\n       second line", 1)
	if draft, present := QuestionDraft(multiline, screen.ParseDialog(multiline)); !present || draft != "Other\nsecond line" {
		t.Fatalf("the editor detail was lost from the local draft: %q", draft)
	}
}
