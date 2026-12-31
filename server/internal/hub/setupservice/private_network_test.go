package setupservice

import "testing"

func TestPublicAddressIn(t *testing.T) {
	for raw, public := range map[string]bool{
		"https://203.0.113.9:18662": true, "203.0.113.9": true, "[2001:db8::1]:18662": true, "https://[2001:db8::1]": true,
		"[fd00::3]:18660": false, "fd00::1": false, "100.64.0.9": false,
		"127.0.0.1": false, "https://hub.corp.example": false, "": false,
		"https://[2001:db8::1]:443/path": true, "https://[2001:db8::1]:invalid": false,
		"https://[::ffff:100.64.0.7]:443": false, "https://[2001:db8::1%zz]:443": false,
	} {
		if _, got := PublicAddressIn(raw); got != public {
			t.Errorf("PublicAddressIn(%q) = %v, want %v", raw, got, public)
		}
	}
}

func BenchmarkPrivateNetworkAddress(b *testing.B) {
	for _, raw := range []string{"100.64.0.7", "[fd00::1]:8443", "https://[2001:db8::1]:8443"} {
		b.Run(raw, func(b *testing.B) {
			for b.Loop() {
				PublicAddressIn(raw)
			}
		})
	}
}
