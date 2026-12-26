package integration_test

import (
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// The run has a database of its own, dropped at its end with the template and the copies made next to it
// (pooltest.Migrated).
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }
