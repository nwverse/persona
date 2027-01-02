package trust

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type keptEditHost struct {
	roster
	entry json.RawMessage
}

func (h *keptEditHost) KeptEntryFull(_ context.Context, _, _ string) (json.RawMessage, error) {
	return append(json.RawMessage(nil), h.entry...), nil
}

func (h *keptEditHost) KeeperPut(_ context.Context, _, _ string, entry json.RawMessage) error {
	h.entry = append(json.RawMessage(nil), entry...)
	return nil
}

func (h *keptEditHost) MachineEntriesChanged() {}

func TestEditKeptSetsAndDeletesKeys(t *testing.T) {
	f := &fixture{t: t}
	host := &keptEditHost{
		roster: roster{f: f},
		entry:  json.RawMessage(`{"id":"vke-node","kind":"service","address":"127.0.0.1:18683","proxy":"socks5://192.0.2.5:1080","future":1}`),
	}
	reg := registry.New[*proto.Machine, string](host)
	if err := reg.ChangeKept(t.Context(), "vke-node", "manager"); err != nil {
		t.Fatal(err)
	}
	a := NewAccess(&f.state, &machineremove.RevokeBook{}, func(wireids.MachineID) devicewire.NodeUID { return "" })
	svc := New(a, reg, f, f, f, t.TempDir())

	// Update address and proxy together.
	kept, err := svc.EditKept(t.Context(), "vke-node", map[string]any{
		"address": "198.51.100.80:18683",
		"proxy":   "http://ops:s3cret@192.0.2.225:3128",
	})
	if !kept || err != nil {
		t.Fatalf("EditKept set = (%v, %v)", kept, err)
	}
	var got map[string]any
	if err := json.Unmarshal(host.entry, &got); err != nil {
		t.Fatal(err)
	}
	if got["address"] != "198.51.100.80:18683" || got["proxy"] != "http://ops:s3cret@192.0.2.225:3128" || got["future"] != float64(1) {
		t.Fatalf("after set: %s", host.entry)
	}
	if seeded := reg.KnownEntry("vke-node"); seeded == nil || seeded.Proxy != "http://ops@192.0.2.225:3128" {
		t.Fatalf("seeded KnownEntry after set = %+v, want redacted proxy", seeded)
	}

	// Passing nil removes the key completely instead of leaving an empty string or null.
	kept, err = svc.EditKept(t.Context(), "vke-node", map[string]any{"proxy": nil})
	if !kept || err != nil {
		t.Fatalf("EditKept delete = (%v, %v)", kept, err)
	}
	got = nil
	if err := json.Unmarshal(host.entry, &got); err != nil {
		t.Fatal(err)
	}
	if _, exists := got["proxy"]; exists {
		t.Fatalf("proxy key remained after nil delete: %s", host.entry)
	}
	if got["address"] != "198.51.100.80:18683" || got["future"] != float64(1) {
		t.Fatalf("after delete: %s", host.entry)
	}
	if seeded := reg.KnownEntry("vke-node"); seeded == nil || seeded.Proxy != "" {
		t.Fatalf("seeded KnownEntry after delete = %+v, want empty proxy", seeded)
	}
}
