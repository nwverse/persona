package profile_test

// Migrated from server/internal/node/agy_profiles_test.go (c3c-agy2 owner move).
// The channel revision and login/status redaction rules are owned by
// node/agentexec/agy/profile; the node root composed the profile env/sign-in
// binding with panebind's channel spec. The owner-level harness below performs
// that same composition through the exported profile/panebind APIs; assertions
// and expected values are preserved verbatim.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
)

func c3cProfileWriteFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func c3cProfileAddFixture(t *testing.T, home, id string) {
	t.Helper()
	if err := profile.AddAgyProfile(home, id, "Profile "+id, 10); err != nil {
		t.Fatal(err)
	}
}

// c3cProfileChannelRevision mirrors the root agyChannelFor profile branch:
// enabled profile env, sign-in identity binding and the panebind channel spec
// revision. It returns the spec's Rev and fails when the owner refuses the
// sign-in, exactly as the Node harness did.
func c3cProfileChannelRevision(t *testing.T, home, id string) string {
	t.Helper()
	env, err := profile.EnabledEnv(home, id)
	if err != nil {
		t.Fatal(err)
	}
	identity, signedIn, err := profile.ReadSignIn(home, id)
	if err != nil {
		t.Fatal(err)
	}
	if !signedIn {
		t.Fatal("agy-profile: sign in before starting a conversation")
	}
	spec := panebind.NewChannelSpec(
		profile.Prefix+id,
		panebind.ChannelEnvHash(env)+":"+profile.Binding(identity, signedIn),
		env,
	)
	if spec == nil {
		t.Fatal("missing profile channel spec")
	}
	return spec.Rev
}

func TestAgyProfileChannelTracksAccountAcrossRefresh(t *testing.T) {
	home := t.TempDir()
	c3cProfileAddFixture(t, home, "work")
	token := filepath.Join(profile.DataDir(profile.HomeDir(home, "work")), profile.TokenFile)
	revision := func(account, refresh string) string {
		t.Helper()
		c3cProfileWriteFixture(t, token, fmt.Sprintf(`{"id_token_email":"%s@example.com","token":{"refresh_token":"%s"}}`, account, refresh))
		rev := c3cProfileChannelRevision(t, home, "work")
		if strings.Contains(rev, account) || strings.Contains(rev, refresh) {
			t.Fatal("channel revision disclosed sign-in data")
		}
		return rev
	}
	initial := revision("first-user", "first-refresh")
	if initial != revision("first-user", "second-refresh") || initial == revision("next-user", "second-refresh") {
		t.Fatal("channel revision must follow the account across token rotation")
	}
}

func TestAgyProfileLoginAndStatusRedactSecrets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture is a Unix shell script")
	}
	home := t.TempDir()
	c3cProfileAddFixture(t, home, "work")
	const access = "fixture-access-secret"
	const refresh = "fixture-refresh-secret"
	const email = "fixture@example.com"
	bin := filepath.Join(t.TempDir(), "agy")
	const script = `#!/bin/sh
test "$1 $2" = 'login --no-browser' || exit 10
test "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE:$PERSONA_AGY_PROFILE" = 1:work || exit 11
test "$ANTIGRAVITY_CLI_CONFIG_DIR" = "$HOME/.gemini/antigravity-cli" || exit 12
umask 077
printf '%s\n' 'https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture.apps.googleusercontent.com&response_type=code&state=test'
printf '%s\n' 'https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture.apps.googleusercontent.com&response_type=code&access_token=fixture-access-secret' >&2
IFS= read -r answer
test "$answer" = 'fake-verification-code' || exit 13
printf '%s\n' '{"access_token":"` + access + `","refresh_token":"` + refresh + `","id_token_email":"` + email + `"}' > "$ANTIGRAVITY_CLI_CONFIG_DIR/antigravity-oauth-token"
printf '%s\n' '` + access + `' '` + email + `'
printf '%s\n' '` + refresh + `' >&2
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	var login, status bytes.Buffer
	if err := profile.LoginWith(t.Context(), home, "work", true, strings.NewReader("fake-verification-code\n"), &login, func() string { return bin }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(login.String(), "accounts.google.com") {
		t.Fatal("manual login did not relay the authorization link")
	}
	if err := profile.WriteAgyProfileStatus(home, "work", true, &status); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status.String(), `"signed_in":true`) || !strings.Contains(status.String(), `"identity":"account:`) {
		t.Fatalf("expected signed-in digest, got %s", status.String())
	}
	registry, err := os.ReadFile(filepath.Join(home, ".persona", profile.Dir, profile.Registry))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{access, refresh, email, "fake-verification-code"} {
		if strings.Contains(login.String()+status.String()+string(registry), secret) {
			t.Fatal("profile login, status, or registry exposed a credential")
		}
	}
}
