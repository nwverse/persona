package setupservice

import (
	"errors"
	"strings"
	"testing"
)

// The start names every setting that reaches past the private network, and starts with none of them.
func TestPrivateNetworkOnlyStartCheck(t *testing.T) {
	off := false
	cfg := PrivateNetworkConfig{
		Enabled: true, PublicURL: "https://hub.corp.example:18662",
		Advertise:     []string{"hub.corp.example", "[fd00::2]:18662", "100.80.0.2"},
		LinkAdvertise: []string{"https://link.corp.example:18662"}, AdvertiseIPv6: &off,
	}
	if err := CheckPrivateNetworkOnly(cfg); err != nil {
		t.Fatalf("private addresses and names: %v", err)
	}
	on := true
	cfg.AdvertiseIPv6 = &on
	cfg.Advertise = append(cfg.Advertise, "https://203.0.113.9:18662")
	cfg.LinkAdvertise = append(cfg.LinkAdvertise, "https://203.0.113.10:18662")
	cfg.DDNS = true
	cfg.AllowPublicPlaintext = true
	cfg.SharingPublicOrigin = "https://share.example.com"
	cfg.Machines = []PrivateNetworkMachine{{ID: "nat", Kind: "tailcat"}, {ID: "old", Kind: "ssh", TailcatAddr: "x"}}
	err := CheckPrivateNetworkOnly(cfg)
	if !errors.Is(err, ErrPrivateNetworkConflicts) {
		t.Fatalf("err %v, want ErrPrivateNetworkConflicts", err)
	}
	for _, want := range []string{"allow_public_plaintext", "public.ddns", "advertise_ipv6", "203.0.113.9", "203.0.113.10", "sharing.public_origin", `"nat"`, `"old"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name %s: %v", want, err)
		}
	}
	cfg.Enabled = false
	if err := CheckPrivateNetworkOnly(cfg); err != nil {
		t.Fatalf("switch off: %v", err)
	}
}

func TestPrivateNetworkOnlyArtifactsOriginConflict(t *testing.T) {
	cfg := PrivateNetworkConfig{Enabled: true, ArtifactPublicOrigin: "https://pages.example.com"}
	err := CheckPrivateNetworkOnly(cfg)
	if !errors.Is(err, ErrPrivateNetworkConflicts) {
		t.Fatalf("err = %v, want ErrPrivateNetworkConflicts", err)
	}
	if !strings.Contains(err.Error(), "artifacts.public_origin") {
		t.Fatalf("error does not name artifacts.public_origin: %v", err)
	}
}
