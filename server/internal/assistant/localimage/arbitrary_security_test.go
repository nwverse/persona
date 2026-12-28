package localimage

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"pgregory.net/rapid"
)

func TestReadArbitraryRejectsSymlinkedHomeSensitivePaths(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	homeLink := filepath.Join(base, "home-link")
	if err := os.MkdirAll(realHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, homeLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	keyringDir := filepath.Join(realHome, ".local", "share", "keyrings")
	codexDir := filepath.Join(realHome, ".codex")
	claudeDir := filepath.Join(realHome, ".claude")
	for _, dir := range []string{keyringDir, codexDir, claudeDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Put valid PNG bytes at sensitive home locations so rejection must come from SensitivePath.
	keyringPNG := writeArbitraryPNG(t, keyringDir, "secret.png")
	codexAuth := writeArbitraryPNG(t, codexDir, "auth.json")
	claudeCred := writeArbitraryPNG(t, claudeDir, ".credentials.json")
	netrc := writeArbitraryPNG(t, realHome, ".netrc")

	// Also test an ancestor directory symlink pointing to the physical keyring directory:
	// the leaf file itself is regular, so only real-path home matching blocks it.
	aliasDir := filepath.Join(base, "public-view")
	if err := os.Symlink(keyringDir, aliasDir); err != nil {
		t.Fatal(err)
	}
	viaAlias := filepath.Join(aliasDir, "secret.png")

	for _, tc := range []struct {
		name string
		path string
	}{
		{"physical_keyring", keyringPNG},
		{"physical_codex_auth", codexAuth},
		{"physical_claude_credentials", claudeCred},
		{"physical_netrc", netrc},
		{"ancestor_symlink_into_keyring", viaAlias},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, code, err := ReadArbitrary(tc.path, homeLink, nil); err == nil || code != CodeSensitivePath {
				t.Fatalf("ReadArbitrary(%q, home=%q) = code %q err %v, want %q", tc.path, homeLink, code, err, CodeSensitivePath)
			}
		})
	}
}

func TestSensitivePathAllowedPrefixOnlyExemptsStateDir(t *testing.T) {
	home := t.TempDir()
	scratch := filepath.Join(home, ".persona", "assistant", ".scratch")
	if err := os.MkdirAll(filepath.Join(scratch, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(scratch, ".aws"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Ordinary image in scratch under .persona stays allowed.
	okPNG := writeArbitraryPNG(t, scratch, "shot.png")
	if _, _, code, err := ReadArbitrary(okPNG, home, []string{scratch}); err != nil || code != "" {
		t.Fatalf("ordinary scratch PNG rejected: code=%q err=%v", code, err)
	}

	// Credential files and directories inside an allowed prefix must still be denied.
	denied := []string{
		writeArbitraryPNG(t, scratch, ".env"),
		writeArbitraryPNG(t, scratch, "server.pem"),
		writeArbitraryPNG(t, scratch, "tls.key"),
		writeArbitraryPNG(t, filepath.Join(scratch, ".ssh"), "id_ed25519"),
		writeArbitraryPNG(t, filepath.Join(scratch, ".aws"), "credentials"),
	}
	for _, p := range denied {
		if !SensitivePath(p, home, scratch) {
			t.Errorf("SensitivePath(%q, home, scratch) = false, want true", p)
		}
		if _, _, code, err := ReadArbitrary(p, home, []string{scratch}); err == nil || code != CodeSensitivePath {
			t.Errorf("ReadArbitrary(%q, home, scratch) = code %q err %v, want %q", p, code, err, CodeSensitivePath)
		}
	}
}

func TestReadArbitraryHubAllowsSymlinkedArtifactRoot(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	homeLink := filepath.Join(base, "home-link")
	artifactRoot := filepath.Join(homeLink, ".persona", "artifacts")
	if err := os.MkdirAll(filepath.Join(realHome, ".persona", "artifacts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, homeLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	t.Setenv("HOME", homeLink)

	img := writeArbitraryPNG(t, filepath.Join(realHome, ".persona", "artifacts"), "evidence.png")
	linkPath := filepath.Join(artifactRoot, "evidence.png")
	name, data, code, err := ReadArbitraryHub(linkPath, "", artifactRoot)
	if err != nil || code != "" || name != "evidence.png" || len(data) == 0 {
		t.Fatalf("ReadArbitraryHub(symlinked artifactRoot) = name=%q len=%d code=%q err=%v (real=%q)", name, len(data), code, err, img)
	}
}

func TestOpenArbitraryFileRefusesSymlinkNoFollow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("O_NOFOLLOW is unix-specific")
	}
	dir := t.TempDir()
	target := writeArbitraryPNG(t, dir, "target.png")
	link := filepath.Join(dir, "link.png")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	f, err := openArbitraryFile(link)
	if err == nil {
		_ = f.Close()
		t.Fatal("openArbitraryFile followed a symlink; expected O_NOFOLLOW rejection")
	}
	if !isSymlinkOpenError(err) {
		t.Fatalf("openArbitraryFile(%q) returned %v, want symlink open error", link, err)
	}
	if !SensitivePath("/", dir) {
		t.Fatal("SensitivePath(\"/\") = false, want true")
	}
}

func TestRapidSensitivePathInvariants(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	homeLink := filepath.Join(base, "home-link")
	if err := os.MkdirAll(filepath.Join(realHome, ".persona", "assistant", ".scratch"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, homeLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	scratch := filepath.Join(homeLink, ".persona", "assistant", ".scratch")
	realScratch := filepath.Join(realHome, ".persona", "assistant", ".scratch")

	rapid.Check(t, func(rt *rapid.T) {
		seg := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "seg")
		kind := rapid.IntRange(0, 4).Draw(rt, "kind")
		switch kind {
		case 0:
			// Sensitive home dirs/files accessed via realHome while home is homeLink must always be denied.
			rel := rapid.SampledFrom([]string{
				".local/share/keyrings/" + seg + ".png",
				".netrc",
				".git-credentials",
				".claude/.credentials.json",
				".codex/auth.json",
				".claude.json",
			}).Draw(rt, "home_rel")
			p := filepath.Join(realHome, rel)
			if !SensitivePath(p, homeLink, scratch, realScratch) {
				rt.Fatalf("physical home credential %q bypassed SensitivePath(home=%q)", p, homeLink)
			}
		case 1:
			// Credential basenames inside allowed scratch prefixes must always be denied.
			name := rapid.SampledFrom([]string{
				".env", ".env." + seg, seg + ".pem", seg + ".key", seg + ".p12", "id_ed25519", "id_rsa",
			}).Draw(rt, "cred_name")
			p := filepath.Join(scratch, seg, name)
			if !SensitivePath(p, homeLink, scratch, realScratch) {
				rt.Fatalf("credential basename %q under allowed prefix bypassed SensitivePath", p)
			}
		case 2:
			// Sensitive directories nested inside allowed scratch prefixes must always be denied.
			dir := rapid.SampledFrom([]string{".ssh", ".aws", ".gnupg", ".kube", ".docker", ".config/gh"}).Draw(rt, "cred_dir")
			p := filepath.Join(scratch, dir, seg+".png")
			if !SensitivePath(p, homeLink, scratch, realScratch) {
				rt.Fatalf("credential dir %q under allowed prefix bypassed SensitivePath", p)
			}
		case 3:
			// State-dir files outside allowed prefixes must always be denied.
			p := filepath.Join(realHome, ".persona", seg, "shot.png")
			if !SensitivePath(p, homeLink, scratch, realScratch) {
				rt.Fatalf("state-dir path %q outside allowed prefix bypassed SensitivePath", p)
			}
		case 4:
			// Ordinary images inside allowed scratch prefixes (via symlinked or physical path) must be accepted.
			root := rapid.SampledFrom([]string{scratch, realScratch}).Draw(rt, "root")
			p := filepath.Join(root, seg, "shot.png")
			if SensitivePath(p, homeLink, scratch, realScratch) {
				rt.Fatalf("ordinary scratch image %q was rejected by SensitivePath", p)
			}
		}
	})
}
