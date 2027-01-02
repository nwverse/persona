package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// fixtureWithoutHubKey is an install whose hub never sealed anything, so its
// secret.key was never made (secretkey.Box makes it at the first use).
func fixtureWithoutHubKey(t *testing.T) *backupFixture {
	t.Helper()
	fixture := newBackupFixture(t, "persona_manager")
	if err := os.Remove(filepath.Join(fixture.home, "secret.key")); err != nil {
		fatal(t, err)
	}
	return fixture
}

// writtenManifest is the manifest as the bundle holds it, field by field.
func writtenManifest(t *testing.T, bundle string) map[string]any {
	t.Helper()
	staging := t.TempDir()
	manifest, _, err := readBundleManifest(bundle)
	if err != nil {
		fatal(t, err)
	}
	if err := extractBundle(bundle, staging, manifest); err != nil {
		fatal(t, err)
	}
	raw, err := os.ReadFile(filepath.Join(staging, manifestPath))
	if err != nil {
		fatal(t, err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		fatal(t, err)
	}
	return fields
}

func assertMissing(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		errorf(t, "%s exists or cannot be checked: %v", name, err)
	}
}

// An install whose hub has no secret.key, and nothing sealed with one, is
// backed up, inspected, verified and restored; the manifest says that there is
// no key instead of leaving it to be inferred.
func TestHubThatNeverMadeAKeyRoundTrips(t *testing.T) {
	fixture := fixtureWithoutHubKey(t)
	operator, ctx := fixture.operator(), context.Background()
	if _, err := operator.Create(ctx, fixture.options()); err != nil {
		fatal(t, err)
	}
	recorded := writtenManifest(t, fixture.output)
	if recorded["hub_key_absent"] != true || recorded["hub_key_fingerprint"] != "" {
		errorf(t, "manifest records hub_key_absent %v, hub_key_fingerprint %v", recorded["hub_key_absent"], recorded["hub_key_fingerprint"])
	}
	if _, err := InspectBundle(ctx, fixture.output); err != nil {
		fatal(t, err)
	}
	if _, err := operator.Verify(ctx, Options{Home: fixture.home, Bundle: fixture.output}); err != nil {
		fatal(t, err)
	}
	fixture.mutate(t)
	if _, err := operator.Restore(ctx, Options{Home: fixture.home, Bundle: fixture.output, WritesQuiesced: true}); err != nil {
		fatal(t, err)
	}
	if got := readNote(t, fixture); got != "original knowledge" {
		errorf(t, "knowledge after restore = %q", got)
	}
	assertMissing(t, filepath.Join(fixture.home, "secret.key"))
	assertNoTemporaryDatabases(t, fixture.backend)
}

// sealInHub makes the hub database, and every dump of it, hold sealed values.
func sealInHub(fixture *backupFixture, places ...string) {
	identity := fixture.backend.identities["hub-one"]
	identity.HubSealed = places
	fixture.backend.identities["hub-one"] = identity
	fixture.backend.add(fixture.hub, fixture.hub.Database, "hub-one")
}

// A key the bundle records as absent is not left in place on a used install:
// it belongs to the hub database restore moves aside, and goes with it into
// the previous files.
func TestRestoreMovesAwayAKeyTheBundleRecordsAsAbsent(t *testing.T) {
	stale, older := bytes.Repeat([]byte{5}, secretkey.Size), bytes.Repeat([]byte{4}, secretkey.Size)
	used := func(t *testing.T) *backupFixture {
		fixture := fixtureWithoutHubKey(t)
		if _, err := fixture.operator().Create(context.Background(), fixture.options()); err != nil {
			fatal(t, err)
		}
		fixture.mutate(t)
		writeFixtureFile(t, filepath.Join(fixture.home, "secret.key"), stale)
		writeFixtureFile(t, filepath.Join(fixture.home, "secret.key.prev"), older)
		return fixture
	}

	t.Run("restored", func(t *testing.T) {
		fixture := used(t)
		result, err := fixture.operator().Restore(context.Background(), Options{Home: fixture.home, Bundle: fixture.output, WritesQuiesced: true})
		if err != nil {
			fatal(t, err)
		}
		for name, content := range map[string][]byte{"secret.key": stale, "secret.key.prev": older} {
			assertMissing(t, filepath.Join(fixture.home, name))
			kept := previousFilesHolding(t, fixture.home, name)
			if len(kept) != 1 || filepath.Dir(kept[0]) != result.PreviousFiles {
				fatalf(t, "%s is not in the previous files %q: %v", name, result.PreviousFiles, kept)
			}
			assertFile(t, kept[0], content)
			if !strings.Contains(strings.Join(result.Notes, "\n"), "this install's "+name+" was moved to the previous files") {
				errorf(t, "restore does not say that it moved %s: %q", name, result.Notes)
			}
		}
		again := fixture.options()
		again.Output += ".again"
		if _, err := fixture.operator().Create(context.Background(), again); err != nil {
			errorf(t, "the restored install cannot be backed up: %v", err)
		}
	})

	t.Run("rolled back", func(t *testing.T) {
		fixture := used(t)
		fixture.backend.failInstallPart = "manager"
		if _, err := fixture.operator().Restore(context.Background(), Options{Home: fixture.home, Bundle: fixture.output, WritesQuiesced: true}); err == nil {
			fatal(t, "restore succeeded")
		}
		assertFile(t, filepath.Join(fixture.home, "secret.key"), stale)
		assertFile(t, filepath.Join(fixture.home, "secret.key.prev"), older)
		if left, _ := filepath.Glob(filepath.Join(fixture.home, ".persona-backup-previous-*")); len(left) != 0 {
			errorf(t, "previous files remain after the rollback: %v", left)
		}
	})
}

// Sealed values without their key are a lost key, not a new install: create
// refuses before it dumps anything and names where they are.
func TestCreateRefusesSealedHubDataWithoutItsKey(t *testing.T) {
	fixture := fixtureWithoutHubKey(t)
	sealInHub(fixture, "peers.token", db.HubSharedManagerSecrets)
	fixture.backend.dumpErr = errors.New("dumped before the key was checked")
	_, err := fixture.operator().Create(context.Background(), fixture.options())
	if err == nil {
		fatal(t, "create succeeded")
	}
	for _, want := range []string{"no hub secret.key", "peers.token", db.HubSharedManagerSecrets, "drop-shared-tables"} {
		if !strings.Contains(err.Error(), want) {
			errorf(t, "the refusal does not mention %q: %v", want, err)
		}
	}
	assertMissing(t, fixture.output)
}

// A bundle that records no key while its hub dump holds sealed values is
// refused by verify and by restore, which changes nothing.
func TestBundleWithSealedHubDataAndNoKeyIsRefused(t *testing.T) {
	fixture := fixtureWithoutHubKey(t)
	operator, ctx := fixture.operator(), context.Background()
	if _, err := operator.Create(ctx, fixture.options()); err != nil {
		fatal(t, err)
	}
	sealInHub(fixture, "connector_credentials.token")
	fixture.mutate(t)
	_, verifyErr := operator.Verify(ctx, Options{Home: fixture.home, Bundle: fixture.output})
	_, restoreErr := operator.Restore(ctx, Options{Home: fixture.home, Bundle: fixture.output, WritesQuiesced: true})
	for command, err := range map[string]error{"verify": verifyErr, "restore": restoreErr} {
		if err == nil || !strings.Contains(err.Error(), "no hub secret.key") || !strings.Contains(err.Error(), "connector_credentials.token") {
			errorf(t, "%s = %v", command, err)
		}
	}
	assertDatabases(t, fixture, "hub-two", "manager-two")
	if got := readNote(t, fixture); got != "changed knowledge" {
		errorf(t, "the refused restore changed the knowledge base: %q", got)
	}
	assertNoTemporaryDatabases(t, fixture.backend)
}

// The files of a rotation beside a missing key show that there was one. A path
// that is there but is not a key file is not an absent key either.
func TestCreateDoesNotTakeALostKeyForAnAbsentOne(t *testing.T) {
	key := bytes.Repeat([]byte{7}, secretkey.Size)
	for name, place := range map[string]func(*testing.T, string){
		"secret.key.prev":  func(t *testing.T, home string) { writeFixtureFile(t, filepath.Join(home, "secret.key.prev"), key) },
		"secret.key.next-": func(t *testing.T, home string) { writeFixtureFile(t, filepath.Join(home, pendingKeyName(t, key)), key) },
		"not a regular file": func(t *testing.T, home string) {
			if err := os.Symlink(filepath.Join(home, "gone"), filepath.Join(home, "secret.key")); err != nil {
				fatal(t, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := fixtureWithoutHubKey(t)
			place(t, fixture.home)
			rotation := strings.HasPrefix(name, "secret.key.")
			if rotation {
				fixture.backend.dumpErr = errors.New("dumped before the key was checked")
			}
			_, err := fixture.operator().Create(context.Background(), fixture.options())
			if err == nil || !strings.Contains(err.Error(), "secret.key") || !strings.Contains(err.Error(), name) {
				fatalf(t, "create = %v", err)
			}
			if rotation && !strings.Contains(err.Error(), "left from a key it had") {
				errorf(t, "the refusal does not say that the hub had a key: %v", err)
			}
			assertMissing(t, fixture.output)
		})
	}
}

// The manifest decoder refuses fields it does not know, so a bundle with a hub
// key must have only those that versions from before hub_key_absent know.
func TestBundleWithAHubKeyStaysReadableByOlderVersions(t *testing.T) {
	fixture := newBackupFixture(t, "persona_manager")
	if _, err := fixture.operator().Create(context.Background(), fixture.options()); err != nil {
		fatal(t, err)
	}
	known := []string{"format", "created_at", "hub", "manager", "hub_database", "manager_database", "hub_key_fingerprint",
		"manager_key_fingerprint", "knowledge_base", "runtime_directories", "files"}
	for name := range writtenManifest(t, fixture.output) {
		if !slices.Contains(known, name) {
			errorf(t, "a bundle with a hub key has the field %s, which older versions refuse", name)
		}
	}
}

// The manifest's record of the key and its contents agree.
func TestManifestHubKeyRecord(t *testing.T) {
	fixture := newBackupFixture(t, "persona_manager")
	if _, err := fixture.operator().Create(context.Background(), fixture.options()); err != nil {
		fatal(t, err)
	}
	manifest, _, err := readBundleManifest(fixture.output)
	if err != nil {
		fatal(t, err)
	}
	var key FileEntry
	var others []FileEntry
	for _, entry := range manifest.Files {
		if entry.Path == hubKeyPath {
			key = entry
		} else {
			others = append(others, entry)
		}
	}
	for _, item := range []struct {
		name, fingerprint, file string
		absent, valid           bool
	}{
		{name: "absent", absent: true, valid: true},
		{name: "key missing without a record", fingerprint: manifest.HubKeyFingerprint},
		{name: "neither key nor record"},
		{name: "absent with a fingerprint", absent: true, fingerprint: manifest.HubKeyFingerprint},
		{name: "absent with the key", absent: true, file: hubKeyPath},
		{name: "absent with a previous key", absent: true, file: hubKeyPath + ".prev"},
		{name: "absent with a pending key", absent: true, file: "runtime/" + pendingKeyName(t, fixture.managerKey)},
	} {
		changed := *manifest
		changed.HubKeyAbsent, changed.HubKeyFingerprint = item.absent, item.fingerprint
		changed.Files = append([]FileEntry(nil), others...)
		if item.file != "" {
			entry := key
			entry.Path = item.file
			changed.Files = append(changed.Files, entry)
		}
		if err := changed.validate(); (err == nil) != item.valid {
			errorf(t, "%s: validate = %v", item.name, err)
		}
	}
}
