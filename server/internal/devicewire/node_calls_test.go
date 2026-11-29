package devicewire_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestNodeControlMethodsKeepLegacyWire(t *testing.T) {
	t.Run("engine use", func(t *testing.T) {
		checkNodeUpdateWire(t, devicewire.EngineUseMethod, "engine.use",
			devicewire.EngineUseParams{Engine: "herdr", Hosts: []string{"herdr", "orca"}, Default: "herdr"},
			`{"engine":"herdr","hosts":["herdr","orca"],"default":"herdr"}`, `{"ok":true}`, buswire.None{})
	})
	t.Run("engine use with empty hosts", func(t *testing.T) {
		checkNodeUpdateWire(t, devicewire.EngineUseMethod, "engine.use",
			devicewire.EngineUseParams{Engine: "herdr", Hosts: []string{}},
			`{"engine":"herdr","hosts":[],"default":""}`, `{"ok":true}`, buswire.None{})
	})
	t.Run("terminal unwatch", func(t *testing.T) {
		checkNodeUpdateWire(t, devicewire.TerminalUnwatchMethod, "terminal.unwatch",
			devicewire.TerminalUnwatchParams{SessionID: wireids.SessionID("s1")},
			`{"session_id":"s1"}`, `{"ok":true}`, buswire.None{})
	})
}
