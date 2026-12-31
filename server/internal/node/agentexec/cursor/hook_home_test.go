package cursor_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestCursorHookCommandNamesANonDefaultHome(t *testing.T) {
	home := t.TempDir()
	if got := cursor.ECursorHookCommand("/bin/personad", filepath.Join(home, "elsewhere"), home, "stop"); !strings.Contains(got, nodeclient.HomeFlag) {
		t.Fatalf("command = %s", got)
	}
	if !cursor.EIsCursorPersonaEntry(json.RawMessage(`{"command":"'/x/personad' hook --persona-home '/d' --cursor stop"}`)) {
		t.Fatal("a home-flag entry is not recognized as Persona's")
	}
	if cursor.EIsCursorPersonaEntry(json.RawMessage(`{"command":"echo --cursor hook"}`)) {
		t.Fatal("someone else's entry taken for Persona's")
	}
}
