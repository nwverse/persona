package codexdaemon

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexRegistrationDuringSlowRolloutLookup(t *testing.T) {
	n := remoteTestNode(t)
	checkRegistration(t, n.defaultHome(), n.registerPath, n.RegisterAssistant,
		func(id string) (string, bool) { src, ok := n.Source(id); return src.path, ok }, n.SetBlockedDirs)
}

func registrationFixture(root string) *Registry {
	n := fixtureRegistry(NewRegistry(), root)
	n.Configure(proto.CodexConfig{})
	return n
}

func lookupPath(r *Registry, id string) (string, bool) { src, ok := r.Source(id); return src.path, ok }

func TestCodexRegistrationInterleavings(t *testing.T) {
	checkRegistrationModel(t)
}

func TestCodexRegisterCanonicalHealsWinExtendedPath(t *testing.T) {
	const (
		thread   = "01961234-5678-7000-8000-000000000003"
		plain    = `C:\Users\dev\.codex\sessions\2026\12\14\rollout-2026-12-14T10-00-00-` + thread + `.jsonl`
		verbatim = `\\?\` + plain
	)

	n := remoteTestNode(t)
	home := n.defaultHome()
	id := codexhome.SourceID(home, thread, n.Inventory().LegacyHome)
	// Check direct registration and healing a stale registry entry with or without a new path.
	for _, candidate := range []string{verbatim, plain, ""} {
		if candidate != verbatim {
			n.threads[id] = Source{home: home, thread: thread, path: verbatim}
		}
		if got := n.RegisterCanonical(home, thread, candidate); got == "" || got != id {
			t.Fatalf("register %q = %q, want %q", candidate, got, id)
		}
		if src, ok := n.Source(id); !ok || src.Path() != plain {
			t.Fatalf("register %q stored %q (ok=%v), want %q", candidate, src.Path(), ok, plain)
		}
	}
}

// A stale extended path must be healed even if the App still reports the
// same spelling and the registry would normally skip the unchanged row.
func TestAppRowHealsExistingExtendedRegistryPath(t *testing.T) {
	r := remoteTestNode(t)
	home := r.Inventory().LegacyHome
	const thread = "01961234-5678-7000-8000-000000000007"
	const plain = `C:\Users\dev\.codex\sessions\2026\12\14\rollout-2026-12-14T10-00-00-` + thread + `.jsonl`
	const verbatim = `\\?\` + plain
	r.threads[thread] = Source{home: home, thread: thread, path: verbatim}
	rows := map[string]appdb.Thread{thread: {ID: thread, RolloutPath: verbatim, Originator: "persona", Source: "vscode"}}
	r.RegisterAppThreads(home, home, rows, appdb.Cursor{}, func(path string) (string, error) {
		if path != verbatim {
			t.Fatalf("App reported %q, want %q", path, verbatim)
		}
		return plain, nil
	})
	if src, ok := r.Source(thread); !ok || src.path != plain {
		t.Fatalf("after registerCodexAppThreads, path = %q (ok=%v), want %q", src.path, ok, plain)
	}
}
