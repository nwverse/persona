package integration_test

import (
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/testhome"
	"github.com/nwverse/persona/server/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.LimitEachTest(5 * time.Minute)
	os.Exit(testhome.Main(func() int { return dbtest.Main(m) }))
}
