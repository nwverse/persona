// Package externalreview is the External reviews module: authenticated static review snapshots (/r/<token>),
// owner management routes (/api/v1/review-shares*), background comment digest delivery, and the assistant review
// reader tools (review_shares_list, review_comments_get). It is opt-in (modapi.OptInModules) and disabled by default.
//
//persona:layer application
package externalreview

import (
	_ "embed"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module is the External reviews module's manager side.
type Module struct{}

// Info is the embedded manifest (module.json, checked against schema/module.schema.json).
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("external-review: module.json: " + err.Error()) // embedded and tested: never at run time
	}
	return info
}

// Register adds nothing to the kernel slots directly: the kernel announces module.external-review while loaded,
// and Hub review-share routes/pages/digests and Assistant review tools gate on that active flag.
func (Module) Register(modapi.Host) error { return nil }
