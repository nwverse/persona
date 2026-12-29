// Package coretest is the cloud-hosts extension's name for cloudkittest, what providers' tests share
// (pluginkit/cloudkit/cloudkittest).
package coretest

import "github.com/nwverse/persona-extensions/pluginkit/cloudkit/cloudkittest"

var (
	Valid    = cloudkittest.Valid
	NoLeak   = cloudkittest.NoLeak
	Code     = cloudkittest.Code
	Provider = cloudkittest.Provider
)
