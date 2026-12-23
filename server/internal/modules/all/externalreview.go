//go:build !persona_without_external_review && !persona_core_only

package all

import externalreview "github.com/nwverse/persona/server/internal/modules/external-review"

func init() { modules = append(modules, externalreview.Module{}) }
