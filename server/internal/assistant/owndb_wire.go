package assistant

import (
	"context"
	"errors"
	"flag"
	"io"

	"github.com/nwverse/persona/server/internal/assistant/owndb"
	"github.com/nwverse/persona/server/internal/identity"
)

// The root's side of the built-in manager's own database (internal/assistant/owndb): drop-shared-tables' command,
// which reads hub.json through main.go's readHubConfig. main.go calls the package itself.

// DropSharedCommand is `personad assistant drop-shared-tables [--yes]`: once the built-in manager's data moved into its
// own database (internal/assistant/owndb), the hub's database still has the manager's tables as they were then, for a
// build from before switched back. This drops them there, only when asked: without --yes it lists what it would drop.
// Never automatic: a build from before switched back afterwards starts without the manager's data.
func DropSharedCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("assistant drop-shared-tables", flag.ContinueOnError)
	flags.SetOutput(stderr)
	yes := flags.Bool("yes", false, "drop them (without it: only list what would be dropped)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("assistant drop-shared-tables takes no arguments")
	}
	cfg, err := readHubConfig()
	if err != nil {
		return err
	}
	return owndb.DropShared(ctx, identity.HomeDir(), cfg.DatabaseURL, *yes, stdout)
}
