package node

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/secgate/inboxpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

// climbOutOfMissing is target spelled with a climb out of a folder that is not there: dir/missing/../base. While
// dir/missing is not there nothing can follow it; once it is (a folder, or a link to anywhere), it leads on from there.
func climbOutOfMissing(dir, base string) string {
	sep := string(filepath.Separator)
	return filepath.Join(dir, "missing") + sep + ".." + sep + base
}

// The inbox's read-only Bash path check and its secret-path check refuse a path through such a link: it reads
// ~/.ssh/config as soon as the missing folder appears, for example between the check and the run.
func TestInboxPathChecksRefuseALinkClimbingOutOfAMissingFolder(t *testing.T) {
	f := newInboxReadOnlyFixture(t, true, proto.ModeDefault)
	const hostConfig = "Host example\n"
	if err := os.WriteFile(filepath.Join(f.home, ".ssh", "config"), []byte(hostConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(climbOutOfMissing(f.home, ".ssh"), filepath.Join(f.repo, "notes")); err != nil {
		t.Skip("symlinks:", err)
	}
	paths := []string{filepath.Join(f.repo, "notes", "config"), "notes/config", "./notes/../notes/config"}
	refused := func(when string) {
		t.Helper()
		for _, path := range paths {
			if f.n.inboxReadOnlyPathAllowed(path, f.repo, false) {
				t.Errorf("%s: the read-only Bash path check allows %s", when, path)
			}
			if !f.n.inboxPolicyEngine().SecretPathDeniedFor(inboxpolicy.OwnSteps{}, path, f.repo, false) {
				t.Errorf("%s: the secret-path check lets %s through", when, path)
			}
		}
	}
	refused("missing folder not there")

	t.Run("read-only Bash command", func(t *testing.T) {
		needsLarkGate(t)
		dec, reason, err := f.n.commandGate().Check(context.Background(), testThread, f.repo, "cat notes/config",
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		if dec == "allow" {
			t.Fatalf("cat notes/config allowed in the inbox (reason=%q)", reason)
		}
	})

	// The folder appears after the check: the path the checks refused now reads ~/.ssh/config, and they still refuse it.
	if err := os.Mkdir(filepath.Join(f.home, "missing"), 0o700); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(f.repo, "notes", "config")); err != nil || string(b) != hostConfig {
		t.Fatalf("the link does not reach ~/.ssh/config once the folder is there: %q, %v", b, err)
	}
	refused("missing folder created")
}
