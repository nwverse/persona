package models

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDiscoveryBoundsExpandedEffortMetadata(t *testing.T) {
	var raw discoveredModel
	body := fmt.Sprintf(`{"id":"model","effort":{"levels":["high","xhigh"],"via":"model_suffix","suffix_format":%q}}`, strings.Repeat("{id}", proto.MaxModelIDLen))
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	m := raw.Model()
	if m.EffortWire == nil || len(m.EffortWire.Map) != 0 {
		t.Fatal("expanded an oversized suffix template")
	}
	raw.Effort.Suffix = "{id}-{level}"
	raw.Effort.Levels = nil
	for i := 0; i < 100; i++ {
		raw.Effort.Levels = append(raw.Effort.Levels, fmt.Sprintf("level%d", i))
	}
	if got := raw.Model(); len(got.Efforts) != DiscoveryMaxEfforts || len(got.EffortWire.Map) != DiscoveryMaxEfforts {
		t.Fatal("effort metadata was not bounded")
	}
}
