//go:build !node_shard || node_agy

package node

import (
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

func addAgyProfileFixture(t *testing.T, home, id string) {
	t.Helper()
	if err := AddAgyProfile(home, id, "Profile "+id, 10); err != nil {
		t.Fatal(err)
	}
}

func TestAgyProfileLauncherAndUsage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture is a Unix shell script")
	}
	original := []proto.Launcher{{Name: "agy", Source: "zshrc", Agent: "agy"}}
	cacheAgyUsageLaunchers(t, original, nil, true)
	home := t.TempDir()
	n := &Node{home: home, dir: t.TempDir()}
	n.claudeDirs = newTestClaudeDirs(n)
	if got := n.withAgyProfileLaunchers(original); !reflect.DeepEqual(got, original) {
		t.Fatalf("zero-profile launcher discovery changed: %+v", got)
	}
	if got, err := n.agyChannelForRuntime(t.Context(), nil, "agy"); err != nil || got != nil {
		t.Fatalf("default agy channel changed: %+v, %v", got, err)
	}
	if got, _ := n.usageAgyLaunchers(t.Context()); len(got) != 0 {
		t.Fatalf("zero-profile quota discovery changed: %+v", got)
	}
	for _, id := range []string{"alpha", "beta"} {
		addAgyProfileFixture(t, home, id)
		token := filepath.Join(profile.DataDir(profile.HomeDir(home, id)), profile.TokenFile)
		writeAgyProfileFixture(t, token, fmt.Sprintf(`{"id_token_email":"%[1]s@example.com","token":{"refresh_token":"fixture-%[1]s","expiry":"2999-01-01T00:00:00Z"}}`, id))
	}
	list := n.withAgyProfileLaunchers(original)
	if len(list) != 3 || list[1].Name != "agy@alpha" || list[1].Source != "agy-profile" || list[1].RunHere ||
		list[1].QuotaScope != "agy-profile:alpha" || list[1].IsolationMode != "file" ||
		list[1].ProfileID != "alpha" || !list[1].Assistant || !list[1].SupervisionPolicy || !list[1].ModelRun {
		t.Fatalf("unexpected native launchers: %+v", list)
	}
	ch, err := n.agyChannelForRuntime(t.Context(), nil, "agy@alpha")
	if err != nil || ch == nil || ch.ID != "agy@alpha" || ch.AuthMode != "oauth" || ch.Env["HOME"] != profile.HomeDir(home, "alpha") {
		t.Fatalf("profile channel = %+v, %v", ch, err)
	}
	if _, err := n.agyChannelForRuntime(t.Context(), newRuntimeDir().Add(nil), "agy@alpha"); err == nil {
		t.Fatal("profile channel accepted an unverified runtime")
	}
	if _, err := n.agyChannelForRuntime(t.Context(), nil, "agy@missing"); err == nil {
		t.Fatal("missing profile fell back to the default channel")
	}
	bin := filepath.Join(t.TempDir(), "agy")
	script := `#!/bin/sh
test "$1" = --gemini_dir && test -L "$2/antigravity-cli/antigravity-oauth-token" && shift 2 || exit 17 # usage-only dir
test "$1 $2" = 'usage --json' || exit 11
test "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE" = 1 || exit 12
test "$ANTIGRAVITY_CLI_CONFIG_DIR" = "$HOME/.gemini/antigravity-cli" || exit 13
test -z "$GEMINI_API_KEY" || exit 14
case "$HOME:$PERSONA_AGY_PROFILE" in
  */alpha/home:alpha) remaining=0.25 ;;
  */beta/home:beta) remaining=0.75 ;;
  *) exit 15 ;;
esac
grep -q "fixture-$PERSONA_AGY_PROFILE" "$HOME/.gemini/antigravity-cli/antigravity-oauth-token" || exit 16
printf '{"status":"SUCCESS","command":{"name":"usage","data":{"buckets":[{"window":"5h","remaining_fraction":%s}]}}}\n' "$remaining"
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GEMINI_API_KEY", "fixture-api-key")
	t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	n.quotaWindows().Refresh(t.Context(), orchestrator.Manual)
	found := map[string]proto.UsageNodeAccount{}
	for _, account := range n.quotaWindows().Snapshot().Accounts {
		found[account.SourceKey] = account
	}
	if len(found) != 2 {
		t.Fatalf("usage probes found = %+v", found)
	}
	for id, used := range map[string]float64{"alpha": 75, "beta": 25} {
		key := "agy-profile:" + id
		sample := found[key]
		if sample.SourceKey != key || sample.AccountKey != usagequota.AgyAccountKey(id+"@example.com") || sample.AccountLabel != id+"@example.com" || len(sample.Windows) != 1 ||
			sample.Windows[0].UsedPercent != used || !reflect.DeepEqual(sample.Launchers, []string{"agy@" + id}) {
			t.Errorf("profile %s sample = %+v", id, sample)
		}
	}
}

func TestAgyProfileWarmWorkersUseIndependentHomes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture is a Unix shell script")
	}
	fx := setupFakeAgyWarm(t, nil)
	for _, id := range []string{"alpha", "beta"} {
		addAgyProfileFixture(t, fx.home, id)
		writeAgyProfileFixture(t, filepath.Join(profile.DataDir(profile.HomeDir(fx.home, id)), profile.TokenFile),
			fmt.Sprintf(`{"refresh_token":"fixture-%s"}`, id))
	}
	for range 2 {
		for _, id := range []string{"alpha", "beta"} {
			mustAgyWarmRun(t, fx.node, proto.ModelRunParams{Launcher: "agy@" + id, Prompt: "hello"})
		}
	}
	startups := countAgyStartups(t, fx.tracePath)
	seen := map[string]string{}
	for _, st := range startups {
		if st.Profile == "" {
			t.Fatalf("worker startup without a profile: %+v", st)
		}
		dataDir := filepath.Join(st.GeminiDir, "antigravity-cli")
		target, err := os.Readlink(filepath.Join(dataDir, profile.TokenFile))
		wantRoot := profile.DataDir(profile.HomeDir(fx.home, st.Profile))
		if err != nil || target != filepath.Join(wantRoot, profile.TokenFile) {
			t.Fatalf("worker %s token link = %q, %v; want %s", st.Profile, target, err, wantRoot)
		}
		seen[st.Profile] = dataDir
	}
	if len(seen) != 2 || seen["alpha"] == "" || seen["beta"] == "" || seen["alpha"] == seen["beta"] {
		t.Fatalf("warm worker homes = %v", seen)
	}
}

// A request on one account that fails is that account's failure: the user's own agy is not asked instead.
func TestModelRunAgyProfileFailureStaysOnItsAccount(t *testing.T) {
	// `acp --help` only asks what the CLI supports; it is no request.
	const script = `[ "$2" = --help ] && exit 1; echo "${PERSONA_AGY_PROFILE:-default}" >> "$ACCOUNTS"; echo "quota exhausted" >&2; exit 1` + "\n"
	home := fakeModelRunCLIHome(t, "agy", "agy", script)
	asked := filepath.Join(home, "accounts")
	t.Setenv("ACCOUNTS", asked)
	addAgyProfileFixture(t, home, "work")
	writeAgyProfileFixture(t, filepath.Join(profile.DataDir(profile.HomeDir(home, "work")), profile.TokenFile), `{"refresh_token":"fixture-work"}`)
	t.Setenv("PATH", filepath.Dir(filepath.Join(home, "bin", "agy"))+string(os.PathListSeparator)+os.Getenv("PATH"))
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), logger: log.New(io.Discard, "", 0)}
	t.Cleanup(n.adapters.agy.Close)
	if ans, err := invokeModel(t.Context(), n, agyAgent, proto.ModelRunParams{Launcher: "agy@work", Prompt: "hi"}); err == nil || !strings.Contains(err.Error(), "quota exhausted") {
		t.Fatalf("got %+v, %v, want the account's own error", ans, err)
	}
	data, err := os.ReadFile(asked)
	if err != nil || strings.Trim(strings.ReplaceAll(string(data), "work\n", ""), "\n") != "" {
		t.Fatalf("accounts asked: %q, %v, want only work", data, err)
	}
}
