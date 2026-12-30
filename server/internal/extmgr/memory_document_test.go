package extmgr

import (
	"strings"
	"testing"
)

func TestMemoryDocumentRequiresCompleteExport(t *testing.T) {
	text := strings.Repeat("word ", 9000)
	for _, flags := range []string{`"permission":{"copy":true,"export":true}`, `"permission":{"copy":true}`, `"permission":{"export":true}`, `"partial":true,"permission":{"copy":true,"export":true}`, `"truncated":true,"permission":{"copy":true,"export":true}`, `"error":"unsupported"`} {
		body, err := memoryDocumentText([]byte(`{` + flags + `,"blocks":[{"parts":[{"text":"` + text + `"}]},{"rows":[[{"parts":[{"text":"tail"}]}]]}]}`))
		if strings.HasPrefix(flags, `"permission":{"copy":true,"export":true}`) {
			if err != nil || body != text+"\n\ntail" {
				t.Fatalf("lost full text: %d %v", len(body), err)
			}
		} else if err == nil || body != "" {
			t.Fatal("partial or unauthorized export")
		}
	}
}
