package storage_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

func TestOwnerRecordPageRejectsInvalidQueries(t *testing.T) {
	for _, tc := range []struct {
		query, space string
	}{
		{query: "", space: "space"},
		{query: "collection=No", space: "space"},
		{query: "collection=entries&limit=0", space: "space"},
		{query: "collection=entries&limit=201", space: "space"},
		{query: "collection=entries&after=-1", space: "space"},
		{query: "collection=entries&after=01", space: "space"},
		{query: "collection=entries", space: strings.Repeat("s", 81)},
	} {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := storage.OwnerRecordPage(q, tc.space); err == nil {
			t.Errorf("accepted invalid page: %+v", tc)
		}
	}
}
