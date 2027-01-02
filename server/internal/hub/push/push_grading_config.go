package push

// The push-grading configuration model (parse, merge, validate, serialize) is pure and lives in
// hub/pushburst/grading_config.go; these are this package's short names for it.

import (
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

type (
	pushGradingOption[T any] = pushburst.Option[T]
	pushGradingConfig        = pushburst.GradingConfig
	pushGradingEffective     = pushburst.GradingEffective
)

func resolvePushGrading(base, layer *pushGradingConfig, layerSource string) pushGradingEffective {
	return pushburst.Resolve(base, layer, layerSource)
}
