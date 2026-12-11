package assistant

import (
	"context"
	"errors"
	"flag"
	"io"

	"github.com/nwverse/persona/server/internal/assistant/owndb"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// The root's side of the built-in manager's own database (internal/assistant/owndb): drop-shared-tables' command,
// which reads hub.json, and the names main.go calls the package by, each forwarding in one line so that main.go
// compiles unchanged. They go once main.go names the package itself.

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

// builtinDatabase is owndb.BuiltinDatabase: the database the built-in manager runs on (main.go's MainWith).
func builtinDatabase(ctx context.Context, home, shared string, provision owndb.Provisioner, logf func(string, ...any)) (string, bool, error) {
	return owndb.BuiltinDatabase(ctx, home, shared, provision, logf)
}

// provisionOwn is owndb.ProvisionOwn: its own database on this machine (main.go's MainWith).
func provisionOwn(ctx context.Context, home, shared string, kept managerconf.OwnDatabase) (managerconf.OwnDatabase, bool, error) {
	return owndb.ProvisionOwn(ctx, home, shared, kept)
}

// movedOut is owndb.MovedOut: the hub's database says the manager's data left it, or cannot tell (main.go's run).
func movedOut(ctx context.Context, shared string) bool { return owndb.MovedOut(ctx, shared) }

// holdShare is owndb.HoldShare: a manager on the hub's database keeps the move lock's share (main.go's run).
func holdShare(ctx context.Context, share *db.ShareHold, shared string, stop context.CancelFunc, logf func(string, ...any)) {
	owndb.HoldShare(ctx, share, shared, stop, logf)
}
