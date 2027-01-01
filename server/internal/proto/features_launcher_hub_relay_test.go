package proto

import "testing"

func TestLauncherHubRelayFeatureAdvertised(t *testing.T) {
	const feature = "launcher_hub_relay"
	seen := 0
	for _, f := range Features {
		if f == feature {
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("Features lists %q %d time(s), want exactly once: %v", feature, seen, Features)
	}
}
