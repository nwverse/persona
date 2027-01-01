//go:build !persona_without_front_lane && !persona_core_only

package all

func init() { wantModules = append(wantModules, "front-lane") }
