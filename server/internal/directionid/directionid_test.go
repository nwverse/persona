package directionid_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/directionid"
)

func TestParseIDOfEmptyTextIsTheZeroID(t *testing.T) {
	var zero directionid.ID
	if directionid.ParseID("") != zero {
		t.Error("ParseID of empty text is not no direction")
	}
	if directionid.ParseID("id 1") == zero {
		t.Error("ParseID of a text made no direction")
	}
}
