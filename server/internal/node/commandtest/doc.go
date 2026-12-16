// Package commandtest runs command classification scenarios against the
// caller's policy checks. The command strings are inputs only.
//
//persona:layer testkit
package commandtest

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Check verifies how many approval cards a command produces.
type Check func(*testing.T, string, int, ...proto.CommandGate)
