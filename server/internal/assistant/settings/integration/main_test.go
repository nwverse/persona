package integration_test

import (
	"context"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.LoopbackOnly() // a stored provider at a vendor's real address is never called
	if len(os.Args) > 1 {
		if run, ok := builtinext.LookupProgram(os.Args[1]); ok {
			if err := run(context.Background(), "dev"); err != nil {
				panic(err)
			}
			return
		}
	}
	os.Exit(dbtest.Main(m))
}
