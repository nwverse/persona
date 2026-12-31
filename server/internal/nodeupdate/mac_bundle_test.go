package nodeupdate

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAppBundleTriggersItsOwnUpdater(t *testing.T) {
	b := NewAppBundle("darwin", "/Applications/Persona Link.app/Contents/Helpers/persona-node")
	var gotBundle, gotChannel string
	b.launch = func(_ context.Context, bundlePath, channel string) error {
		gotBundle, gotChannel = bundlePath, channel
		return nil
	}
	if b.ManagedBy() != proto.UpdateManagedByPersonaLinkApp {
		t.Fatalf("ManagedBy = %q", b.ManagedBy())
	}
	res, err := b.Trigger(t.Context(), json.RawMessage(`{"channel":"beta"}`))
	if err != nil || !res.Triggered {
		t.Fatalf("trigger = %+v, %v", res, err)
	}
	if gotBundle != filepath.Clean("/Applications/Persona Link.app") || gotChannel != "beta" {
		t.Fatalf("launch args = (%q, %q), want (/Applications/Persona Link.app, beta)", gotBundle, gotChannel)
	}
	gotBundle = ""
	for _, bad := range []string{`{"channel":"evil://payload"}`, `{"channel":1}`} {
		if _, err := b.Trigger(t.Context(), json.RawMessage(bad)); err == nil || gotBundle != "" {
			t.Fatalf("%s reached the updater: %v", bad, err)
		}
	}
	refused := errors.New("no such app")
	b.launch = func(context.Context, string, string) error { return refused }
	if res, err := b.Trigger(t.Context(), nil); !errors.Is(err, refused) || res.Triggered {
		t.Fatalf("a failed launch = %+v, %v", res, err)
	}
}

func TestAppBundleOutsideABundle(t *testing.T) {
	for _, b := range []AppBundle{
		{}, NewAppBundle("darwin", ""), NewAppBundle("darwin", "/usr/local/bin/personad"),
		NewAppBundle("linux", "/Applications/Persona Link.app/Contents/Helpers/persona-node"),
	} {
		if b.ManagedBy() != "" {
			t.Fatalf("ManagedBy = %q, want empty", b.ManagedBy())
		}
		if _, err := b.Trigger(t.Context(), json.RawMessage(`{}`)); err == nil {
			t.Fatal("triggered an updater outside a bundle")
		}
	}
}
