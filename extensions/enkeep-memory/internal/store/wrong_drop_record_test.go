package store

import "testing"

func TestWrongDropRejectionRollbackReaderKeepsRows(t *testing.T) {
	data, _, err := encodeJSONLines([]Rejection{
		{Key: "wd-one", Class: "write", Code: RejectionWrongLineageBlock, Day: "2027-01-03", Source: "synthetic", Owner: true},
		{Key: "wd-two", Class: "write", Code: RejectionWrongLineageBlock, Day: "2027-01-03", Source: "synthetic-2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	type legacyRejection struct {
		Key   string `json:"key"`
		Class string `json:"class"`
		Code  string `json:"code"`
		Claim string `json:"claim"`
		Day   string `json:"day"`
	}
	rows, err := decodeJSONLines[legacyRejection](data)
	if err != nil {
		t.Fatalf("legacy reader rejected new optional fields: %v", err)
	}
	if len(rows) != 2 || rows[0].Key != "wd-one" || rows[1].Key != "wd-two" {
		t.Fatalf("legacy reader lost rows: %+v", rows)
	}
	for _, r := range rows {
		if r.Code != RejectionWrongLineageBlock || r.Day != "2027-01-03" {
			t.Fatalf("legacy reader lost required old fields: %+v", r)
		}
	}
}
