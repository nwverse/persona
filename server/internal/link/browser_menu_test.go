package link

import (
	"context"
	"os"
	"testing"
)

func TestBrowserMenuPreferenceDefaultsOffAndDoesNotChangeRouting(t *testing.T) {
	path := newConfigPath(t)
	if err := os.WriteFile(path, []byte(`{"machine":"desk","fp":"pin","token":"token","endpoints":[{"url":"https://hub.example.com"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if before.ShowBrowserInMenu {
		t.Fatal("older link.json was not defaulted off")
	}
	fingerprint := pairingFingerprint(before)
	if err := SetShowBrowserInMenu(path, true); err != nil {
		t.Fatal(err)
	}
	after, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ShowBrowserInMenu || after.Token != before.Token || after.Machine != before.Machine || len(after.Endpoints) != len(before.Endpoints) {
		t.Fatalf("setting changed unrelated config: before=%+v after=%+v", before, after)
	}
	if got := pairingFingerprint(after); got != fingerprint {
		t.Fatalf("pairing fingerprint changed: %q -> %q", fingerprint, got)
	}
}

func TestBrowserMenuPreferenceRequiresAPairing(t *testing.T) {
	path := newConfigPath(t)
	if err := SetShowBrowserInMenu(path, true); err == nil {
		t.Fatal("unpaired config accepted the menu setting")
	}
	if err := Update(path, func(c *Config) error {
		c.Mode = ModePassive
		c.Passive = &Passive{TokenSHA256: "hash"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := SetShowBrowserInMenu(path, true); err != nil {
		t.Fatalf("passive pairing rejected the menu setting: %v", err)
	}
	c, err := Read(path)
	if err != nil || !c.ShowBrowserInMenu {
		t.Fatalf("passive setting not saved: %+v %v", c, err)
	}
}

func TestPairWithSSHPreservesBrowserMenuPreference(t *testing.T) {
	ssh := newSSHHarness(t)
	hub := newSSHTestHub(t, "")
	path := newConfigPath(t)
	rawLink := hub.pairingLink(hub.pin)
	saved := SSH{Server: "user@example.com:2222", Target: hub.target, Always: true}
	if _, err := PairWithSSH(context.Background(), rawLink, "", "", path, &saved, ssh.bin); err != nil {
		t.Fatal(err)
	}
	if err := SetShowBrowserInMenu(path, true); err != nil {
		t.Fatal(err)
	}
	paired, err := PairWithSSH(context.Background(), rawLink, "", "", path, nil, ssh.bin)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []*Config{paired, stored} {
		if !cfg.ShowBrowserInMenu {
			t.Fatalf("browser menu preference after re-pair = false: %+v", cfg)
		}
	}
}
