package voice

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// officialPackageSources are the files the official voice package ports from this module, as paths under
// server/internal: the module's production Go files and its manifest, and the voice prompts and tool descriptions.
// Tests, test helpers (voicetest, testdata) and this record's own files are not the package's code.
func officialPackageSources(t *testing.T) []string {
	t.Helper()
	var out []string
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		switch {
		case e.IsDir(), strings.HasSuffix(name, "_test.go"), strings.HasPrefix(name, "official_package."):
		case strings.HasSuffix(name, ".go"), name == "module.json":
			out = append(out, path.Join("modules/voice", name))
		}
	}
	for _, dir := range []string{"prompts/voice", "prompts/mcp/voice"} {
		err := filepath.WalkDir(filepath.Join("..", "..", filepath.FromSlash(dir)), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(filepath.Join("..", ".."), p)
			out = append(out, filepath.ToSlash(rel))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(out)
	return out
}

// officialPackageDigest is the digest official_package.json records: sha256 over each source's path and the sha256
// of its bytes, in path order.
func officialPackageDigest(t *testing.T) string {
	t.Helper()
	h := sha256.New()
	for _, rel := range officialPackageSources(t) {
		b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		h.Write([]byte(rel + "\x00" + hex.EncodeToString(sum[:]) + "\n"))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// TestOfficialPackageRecordsThisCode: the record names a version and the digest of the code as it is. A change to the
// module's code or prompts fails here until the record carries the new digest and a higher version (the merge gate,
// scripts/ci/voice_package_record.py, refuses a new digest under the same version).
func TestOfficialPackageRecordsThisCode(t *testing.T) {
	r := readOfficialPackage()
	if !regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`).MatchString(r.Version) {
		t.Fatalf("official_package.json: version %q is not MAJOR.MINOR.PATCH", r.Version)
	}
	if got := officialPackageDigest(t); got != r.Digest {
		t.Fatalf("server/internal/modules/voice or its prompts changed since official_package.json was written: the official "+
			"voice package (nwverse/persona-extensions, extensions/voice) at version %s does not carry this code. Set \"digest\" "+
			"to %q and raise \"version\" above %s: hubs run this built-in module in place of an installed official package "+
			"older than that version, until a port of this revision is published under it (docs/assistant/voice.md, \"The "+
			"official package and this module\")", r.Version, got, r.Version)
	}
	if OfficialPackageVersion() != r.Version {
		t.Fatal("OfficialPackageVersion does not read the record")
	}
}
