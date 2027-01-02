//go:build !hub_shard || hub_push

package hub

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/push"
)

func extPrincipal(manager string) *principal {
	return &principal{Role: roleExtension, Manager: manager}
}

// A pairing receipt bypasses the push grading filter on purpose (sendBuilt), so notifyComputerCode records it explicitly:
// the phone visibly received a hub alert and the daily sent count must include it, under the hub's empty manager.
func TestPushPairingReceiptCountsAsSent(t *testing.T) {
	h, f := gradingHub(t)
	if !h.push.Ready() {
		t.Fatal("the fixture phone is not reachable")
	}
	h.notifyComputerCode(principal{Name: "fixture-phone", ID: "cred-issuer"}, "computer-pair-1")
	f.calls(t, 1) // the receipt really went out; let its APNs goroutine finish before the fake server closes
	code, raw := gradingLayerHTTP(t, h, nil, http.MethodGet, "/api/v1/push/stats/daily", "")
	var stats struct {
		Days []push.DayStats `json:"days"`
	}
	if err := json.Unmarshal(raw, &stats); code != http.StatusOK || err != nil {
		t.Fatalf("GET stats: %d %s", code, raw)
	}
	if len(stats.Days) != 1 || stats.Days[0].Sent != 1 || stats.Days[0].Manager != "" {
		t.Fatalf("stats = %s, want one sent hub pairing receipt with an empty manager", raw)
	}
}
