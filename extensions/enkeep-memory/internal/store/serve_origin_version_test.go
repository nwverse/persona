package store

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestServeSlimKeepsOriginVersionForScopeProvenance(t *testing.T) {
	e := &entry.Entry{OriginVersion: "daily/20@rules/5"}
	stripEntryColdFieldsInPlace(e)
	if e.OriginVersion != "daily/20@rules/5" {
		t.Fatalf("origin version %q was stripped", e.OriginVersion)
	}
}
