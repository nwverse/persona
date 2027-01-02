package agymodels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretref"
	"github.com/nwverse/persona/server/internal/testkit/agyfakeacp"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// testNode is the small node surface the migrated pool tests use. It deliberately keeps the original test call
// shapes (agyRuns/modelRun/launcherForScript) so their assertions did not change.
type testNode struct {
	home     string
	dir      string
	host     *testHost
	runs     *Runs
	verified bool
}

func (n *testNode) agyRuns() *Runs { return n.runs }

func (n *testNode) launcherForScript(name string) string { return n.host.launcherCommand(name) }

func (n *testNode) modelRun(ctx context.Context, raw json.RawMessage) (any, error) {
	var p proto.ModelRunParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("model.run: bad params")
	}
	timeout := 2 * time.Minute
	if p.TimeoutMS > 0 {
		timeout = min(time.Duration(p.TimeoutMS)*time.Millisecond, 10*time.Minute)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	timedOut := &rpc.Error{Code: proto.CodeModelRunTimeout, Message: fmt.Sprintf("model.run: no answer in %s", timeout.Round(time.Second))}
	return n.runs.Invoke(ctx, agentexec.ModelInvokeRequest{Params: p, Timeout: timedOut, VerifiedRuntime: n.verified})
}

type testHost struct {
	home    string
	dataDir string
	bin     string
	managed map[string]proto.ManagedLauncher
}

func (h *testHost) Resolve(ctx context.Context, p proto.ModelRunParams, builtinBacked bool) (context.Context, Facts, func()) {
	home, data := h.home, h.dataDir
	if data == "" {
		data = agyDataRootForHome(home)
	}
	bin := ""
	if builtinBacked {
		bin = h.bin
	}
	l, registered := h.managed[p.Launcher]
	var env []string
	var provider string
	if registered {
		env = managedAgyEnv(l)
		if envValue(env, "GEMINI_API_KEY") != "" || envValue(env, "GOOGLE_GEMINI_BASE_URL") != "" {
			provider = agyGeminiProvider
		}
	}
	facts := NewFacts(
		WithLocations(home, data),
		WithBuiltinExecutable(bin),
		WithLauncherCommand(h.launcherCommand(p.Launcher)),
		WithChannel(l, env, provider, registered, registered),
		WithShell(os.Getenv("SHELL"), "-ic"),
		WithBinary(func(ctx context.Context, managed bool, launcher string) (string, error) {
			if managed {
				if h.bin != "" {
					return h.bin, nil
				}
				return exec.LookPath("agy")
			}
			path, err := exec.LookPath(launcher)
			return path, err
		}),
	)
	return ctx, facts, nil
}

func (h *testHost) OrchestratorCatalog(ctx context.Context, name string) []proto.AgentModel {
	return nil
}

func (h *testHost) ColdSourceProxy() *sourceproxy.Lazy { return nil }

func (h *testHost) Runtime(name string) (managed, hasRuntime, builtin bool, label, quotaScope string) {
	_, managed = h.managed[name]
	return managed, false, false, "", ""
}

func (h *testHost) QuotaScope(name string) string { return "" }

// agyWarmKeyFor keeps the migrated white-box call shape; it resolves facts through the same seam Invoke uses.
func (r *Runs) agyWarmKeyFor(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool) (modelpool.WarmKey, modelpool.Launch, proto.ModelRunParams, bool, error) {
	_, facts, _ := r.resolver.Resolve(ctx, p, builtinAgyBacked)
	return r.agyWarmKeyForFacts(ctx, p, builtinAgyBacked, facts)
}

// buildAgyWarmCmd keeps the migrated white-box call shape.
func (r *Runs) buildAgyWarmCmd(p proto.ModelRunParams, builtinAgyBacked bool, launch modelpool.Launch, wsDir string, iso agygeminidir.Isolation) (*exec.Cmd, error) {
	_, facts, _ := r.resolver.Resolve(context.Background(), p, builtinAgyBacked)
	return r.buildAgyWarmCmdFacts(context.Background(), p, builtinAgyBacked, launch, wsDir, iso, facts)
}

func (h *testHost) launcherCommand(name string) string {
	if l, ok := h.managed[name]; ok {
		parts := []string{"env"}
		for _, kv := range managedAgyEnv(l) {
			parts = append(parts, shellQuote(kv))
		}
		parts = append(parts, "agy")
		return strings.Join(parts, " ")
	}
	return name
}

func agyDataRootForHome(home string) string {
	if dir := os.Getenv("ANTIGRAVITY_CLI_CONFIG_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

func managedAgyEnv(l proto.ManagedLauncher) []string {
	var env []string
	if l.BaseURL != "" {
		env = append(env, "GOOGLE_GEMINI_BASE_URL="+l.BaseURL)
	}
	if l.APIKey != "" {
		env = append(env, "GEMINI_API_KEY="+l.APIKey)
	}
	for _, line := range strings.Split(l.Env, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		if k, v, ok := strings.Cut(line, "="); ok && k != "" {
			v = strings.Trim(v, `"'`)
			env = append(env, k+"="+v)
		}
	}
	return env
}

func envValue(env []string, key string) string {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v
		}
	}
	return ""
}

type fakeAgyTraceEvent = agyfakeacp.TraceEvent

func refusalCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

type testSanitizer struct{}

func (testSanitizer) SummarizeOutput(s string) string {
	return textfmt.LauncherErrorSummary(textfmt.StripTerminalEscapes(redactTest(s)), 400)
}

func (testSanitizer) RedactAndClip(s string, n int) string {
	return textfmt.ClipText(redactTest(s), n)
}

func redactTest(s string) string {
	return secretref.MaskFreeText(s)
}

func newTestNode(home string) *testNode {
	host := &testHost{home: home, managed: map[string]proto.ManagedLauncher{}}
	keychain := func(context.Context) string { return "keychain:none" }
	runs := New(host, host, keychain, testSanitizer{}, "")
	n := &testNode{home: home, dir: filepath.Join(home, ".persona"), host: host, runs: runs}
	return n
}

func setAgyWarmManaged(n *testNode, launchers ...proto.ManagedLauncher) {
	for _, l := range launchers {
		n.host.managed[l.Name] = l
	}
}

func mustAgyWarmRun(t *testing.T, n *testNode, p proto.ModelRunParams) proto.ModelRunAnswer {
	t.Helper()
	got, err := runModelWithNode(t, n, p)
	a, ok := got.(proto.ModelRunAnswer)
	if err != nil || !ok {
		t.Fatalf("model.run %s: %#v %v", p.Launcher, got, err)
	}
	if !strings.HasPrefix(a.Text, "warm(") {
		t.Fatalf("model.run %s went cold: %q", p.Launcher, a.Text)
	}
	return a
}

func runModelWithNode(t *testing.T, n *testNode, p proto.ModelRunParams) (any, error) {
	t.Helper()
	raw, _ := json.Marshal(p)
	return n.modelRun(context.Background(), raw)
}

type fakeAgyWarmFixture struct {
	home      string
	realAgy   string
	tracePath string
	node      *testNode
	exePath   string
}

func setupFakeAgyWarm(t *testing.T, extraEnv map[string]string) *fakeAgyWarmFixture {
	t.Helper()
	sh := "zsh"
	if runtime.GOOS == "windows" {
		if _, err := osproc.PersonaPowerShell(); err != nil {
			t.Skip("no supported login shell")
		}
	} else if _, err := exec.LookPath(sh); err != nil {
		sh = "bash"
		if _, err := exec.LookPath(sh); err != nil {
			t.Skip("no supported login shell")
		}
	}
	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tracePath := filepath.Join(t.TempDir(), "trace.ndjson")
	var envLines strings.Builder
	envLines.WriteString("export PERSONA_FAKE_ACP_HELPER=1\n")
	envLines.WriteString("export FAKE_ACP_TRACE=" + shellQuote(tracePath) + "\n")
	for k, v := range extraEnv {
		envLines.WriteString("export " + k + "=" + shellQuote(v) + "\n")
	}
	agyWarmScript := "#!/bin/sh\n" + envLines.String() +
		`exec ` + shellQuote(testBin) + ` -test.run=^TestAgyWarmFakeACPHelper$ -- "$@"` + "\n"
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(binDir, "agy")
	if err := os.WriteFile(exe, []byte(agyWarmScript), 0o755); err != nil {
		t.Fatal(err)
	}
	rcLine := "export PATH=" + shellQuote(binDir) + ":$PATH\n"
	for _, rc := range []string{".zshrc", ".bashrc", ".bash_profile"} {
		if err := os.WriteFile(filepath.Join(home, rc), []byte(rcLine), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("SHELL", sh)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PERSONA_HOME", "")
	agygeminidir.ForgetAll()
	t.Cleanup(agygeminidir.ForgetAll)
	realAgy := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(realAgy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realAgy, "antigravity-oauth-token"), []byte("tok-v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realAgy, "settings.json"), []byte(`{"modelProvider":"oauth"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	n := newTestNode(home)
	t.Cleanup(n.runs.Close)
	return &fakeAgyWarmFixture{home: home, realAgy: realAgy, tracePath: tracePath, node: n, exePath: exe}
}

func shellQuote(s string) string { return hostproc.LocalShellQuote(s) }

func fileSignInValues(env []string) []string {
	var out []string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, agy.FileSignInEnv+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

func agyTokenHome(t *testing.T, token bool) (home, dataDir string) {
	t.Helper()
	home = t.TempDir()
	dataDir = filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if token {
		if err := os.WriteFile(filepath.Join(dataDir, "antigravity-oauth-token"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home, dataDir
}

func agyTokenIso(t *testing.T, token, byFlag bool) agygeminidir.Isolation {
	t.Helper()
	_, data := agyTokenHome(t, token)
	iso, err := agygeminidir.Prepare(t.TempDir(), data, "", agy.SignInFiles, byFlag)
	if err != nil {
		t.Fatal(err)
	}
	return iso
}

func skipPOSIXOnWindows(t testing.TB, what string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skipf("%s: macOS and Linux only, a Windows node runs PowerShell", what)
	}
}

// fixtureLoginShell picks a POSIX shell installed on this host for the shell launcher, mirroring the production
// selection in node.loginShellProgram: zsh when present, bash next, and sh as a last resort. It returns the
// startup file an interactive (-ic) shell reads and the environment variable that names it for sh (dash reads only
// $ENV). Linux CI images may not install /bin/zsh, so the fixture must not hard-code it.
func fixtureLoginShell(t *testing.T) (program, rcName, rcEnvVar string) {
	t.Helper()
	for _, choice := range []struct {
		name     string
		rcName   string
		rcEnvVar string
	}{
		{name: "zsh", rcName: ".zshrc"},
		{name: "bash", rcName: ".bashrc"},
		{name: "sh", rcName: ".shrc", rcEnvVar: "ENV"},
	} {
		path, err := exec.LookPath(choice.name)
		if err == nil {
			return path, choice.rcName, choice.rcEnvVar
		}
	}
	t.Skip("no supported POSIX login shell")
	return "", "", ""
}

// fakeModelRunCLIHome installs a POSIX agy script on PATH and points HOME at it, as the root fixture did.
func fakeModelRunCLIHome(t *testing.T, bin, agent, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	shell, rcName, rcEnvVar := fixtureLoginShell(t)
	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, bin), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	rcPath := filepath.Join(home, rcName)
	if err := os.WriteFile(rcPath, []byte("export PATH="+shellQuote(binDir)+":$PATH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SHELL", shell)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if rcEnvVar != "" {
		t.Setenv(rcEnvVar, rcPath)
	}
	agygeminidir.ForgetAll()
	t.Cleanup(agygeminidir.ForgetAll)
	return home
}

func readFakeTrace(t *testing.T, path string) []agyfakeacp.TraceEvent {
	t.Helper()
	return agyfakeacp.ReadTrace(t, path)
}

func countAgyStartups(t *testing.T, tracePath string) []agyfakeacp.TraceEvent {
	t.Helper()
	var out []agyfakeacp.TraceEvent
	for _, ev := range readFakeTrace(t, tracePath) {
		if ev.Method == "startup" {
			out = append(out, ev)
		}
	}
	return out
}

func warmWorkerPID(t *testing.T, fx *fakeAgyWarmFixture) int {
	t.Helper()
	pool := fx.node.agyRuns().agyPool()
	pool.Lock()
	defer pool.Unlock()
	if w := pool.SoleWorkerLocked(); w != nil {
		return workerFromMP(w).PID()
	}
	return 0
}

// soleWorkerLocked is the worker of the pool's only process key, nil when it has none; the caller holds p.Lock().
func (p *pool) soleWorkerLocked() *modelpool.AgyWorker {
	return workerFromMP(p.SoleWorkerLocked())
}

func agyWarmWorkerFromMP(w modelpool.Worker) *modelpool.AgyWorker { return workerFromMP(w) }

// workerPIDs is the PID of each process key's worker, by launcher key.
func (p *pool) workerPIDs() map[string]int {
	out := map[string]int{}
	for launcherKey, w := range p.WorkersByLauncher() {
		if aw := workerFromMP(w); aw != nil {
			out[launcherKey] = aw.PID()
		}
	}
	return out
}

func discardLogs() *log.Logger { return log.New(io.Discard, "", 0) }

var _ = modelswitch.WithoutEnv

func testLoginShellProgram() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		if p, err := exec.LookPath(filepath.Base(sh)); err == nil {
			return p
		}
	}
	for _, name := range []string{"zsh", "bash"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func msysCmdLine(*exec.Cmd) {}
