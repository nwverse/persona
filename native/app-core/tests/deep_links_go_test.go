// Mounted as an extra test by go test -overlay. Use the existing fixture adapter and
// production functions in server/internal/deeplink, without copying the route table.
package deeplink

import (
	"encoding/json"
	"os"
	"testing"
)

func TestNativeLinkWriters(t *testing.T) {
	data, err := os.ReadFile(os.Getenv("PERSONA_LINK_WRITERS"))
	if err != nil {
		t.Fatal(err)
	}
	var requests []struct {
		Operation string
		Base      string
		Page      map[string]string
	}
	if err := json.Unmarshal(data, &requests); err != nil {
		t.Fatal(err)
	}
	var out []map[string]string
	for _, r := range requests {
		path := build(r.Page)
		switch r.Operation {
		case "build":
			out = append(out, map[string]string{"path": path})
		case "links":
			out = append(out, map[string]string{"web": Web(r.Base, path), "app": App(path)})
		default:
			t.Fatal("unexpected operation")
		}
	}
	result, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("PERSONA_LINK_RESULTS"), result, 0600); err != nil {
		t.Fatal(err)
	}
}
