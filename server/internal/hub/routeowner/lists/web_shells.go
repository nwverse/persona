package lists

import (
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

func writeMergedWebShells(w http.ResponseWriter, answers []listAnswer) {
	seen := map[string]bool{}
	merged := []extwire.WebShellView{}
	anyOK := false
	for _, a := range answers {
		if !a.ok() {
			continue
		}
		var doc extwire.WebShellsResponse
		if err := json.Unmarshal(a.body, &doc); err != nil {
			continue
		}
		anyOK = true
		for _, item := range doc.WebShells {
			key := item.Key
			if key == "" {
				key = extension.WebShellKey(item.Extension, string(item.ID))
			}
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			item.Manager = a.id
			merged = append(merged, item)
		}
	}
	if !anyOK {
		writeMerged(w, "web_shells", answers)
		return
	}
	apierr.WriteJSON(w, extwire.WebShellsResponse{WebShells: merged})
}
