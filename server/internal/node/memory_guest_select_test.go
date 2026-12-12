package node

import (
	"testing"
	"time"
)

func TestAssistantMemoryListNamesReadsOnlySelectedFiles(t *testing.T) {
	n := newOneMemoryNode(t)
	for name, content := range map[string]string{
		"shared.md":  "PUBLIC_SELECTED_FACT",
		"private.md": "UNSELECTED_PRIVATE_FACT",
		"MEMORY.md":  "PRIVATE_INDEX",
	} {
		writeNote(t, n.shared, name, content, time.Time{})
	}
	res, err := n.assistantMemory(memoryOp{Op: "list", Cwd: n.cwd, Names: []string{"shared.md"}})
	if err != nil {
		t.Fatal(err)
	}
	files := res.(map[string]any)["files"].([]MemoryFile)
	if len(files) != 1 || files[0].Name != "shared.md" || files[0].Content != "PUBLIC_SELECTED_FACT" {
		t.Fatalf("selected files = %+v", files)
	}
	if _, err := n.assistantMemory(memoryOp{Op: "list", Cwd: n.cwd, Names: []string{"MEMORY.md"}}); err == nil {
		t.Fatal("MEMORY.md index must not be selectable")
	}
}
