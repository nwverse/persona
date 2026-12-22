package integration_test

// Link the built-in modules: Health is opt-in since #38778, and its start and Tell paths refuse when the module is not
// in the build, so the Health cases here need it linked.
import _ "github.com/nwverse/persona/server/internal/modules/all"
