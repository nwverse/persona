package secrets

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// handoffTestValue is the one value staged in these tests: nothing the node sends or logs may carry it.
const handoffTestValue = "synthetic-handoff-value-5b1e9d"

// skipWhereStagingIsRefused skips the calling test when err is the node's refusal of every hand-off on Windows
// (Stage.Answer: personad launch stays alive as claude's parent there and would hold the values), as the secret.run
// tests skip there. Any other error is left to the caller; TestSecretStageRefusesOnlyWindows checks the refusal.
func skipWhereStagingIsRefused(t *testing.T, err error) {
	t.Helper()
	if runtime.GOOS == "windows" && strings.Contains(err.Error(), "not handed to Agents on Windows") {
		t.Skip("secret.stage refuses Windows: hand-offs are not given to Agents there yet")
	}
}

// stageForTest does what the manager does: a check for a key, then the values sealed to it.
func stageForTest(t *testing.T, s *Stage, env ...proto.SecretEnvVar) (proto.SecretStageResult, error) {
	t.Helper()
	out, err := s.Answer(json.RawMessage(`{"check":true}`), true)
	if err != nil {
		skipWhereStagingIsRefused(t, err)
		t.Fatalf("check: %v", err)
	}
	k := out.(proto.SecretStageResult)
	if k.Key == "" || k.KeyID == "" || k.Ticket != "" {
		t.Fatalf("check answered %+v", k)
	}
	sealed, err := proto.SealSecretEnv(k.Key, k.KeyID, env)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte(handoffTestValue)) {
		t.Fatal("sealed in the clear")
	}
	raw, _ := json.Marshal(proto.SecretStageParams{KeyID: k.KeyID, Sealed: sealed})
	res, err := s.Answer(raw, true)
	if err != nil {
		return proto.SecretStageResult{}, err
	}
	return res.(proto.SecretStageResult), nil
}

func envVar(name, value string) proto.SecretEnvVar {
	return proto.SecretEnvVar{Name: name, Value: []byte(value)}
}

// A hand-off is sealed to a one-time key; its values go once, with the machine's launch key, to the first who asks
// with the ticket; nobody after.
func TestSecretStageAndTake(t *testing.T) {
	s := newStage()
	key := strings.Repeat("5a", 32) // the machine's launch key
	nine := []proto.SecretEnvVar{}
	for i := range 9 {
		nine = append(nine, envVar(fmt.Sprintf("A%d", i), handoffTestValue))
	}
	for what, env := range map[string][]proto.SecretEnvVar{
		"none":          nil,
		"PATH":          {envVar("PATH", handoffTestValue)},
		"a loader's":    {envVar("LD_PRELOAD", handoffTestValue)},
		"a mac loader":  {envVar("DYLD_INSERT_LIBRARIES", handoffTestValue)},
		"Persona's":     {envVar("PERSONA_HOME", handoffTestValue)},
		"the Agent's":   {envVar("ANTHROPIC_BASE_URL", handoffTestValue)},
		"a proxy":       {envVar("HTTPS_PROXY", handoffTestValue)},
		"git's command": {envVar("GIT_SSH_COMMAND", handoffTestValue)},
		"an editor":     {envVar("EDITOR", handoffTestValue)},
		"lower case":    {envVar("github_token", handoffTestValue)},
		"too short":     {envVar("GITHUB_TOKEN", "fifteen-bytes!!")},
		"a NUL":         {envVar("GITHUB_TOKEN", "abcdefghijklmnop\x00q")},
		"twice":         {envVar("A_TOKEN", handoffTestValue), envVar("A_TOKEN", handoffTestValue)},
		"nine":          nine,
		// a value where the name goes: never said back
		"swapped": {envVar(handoffTestValue, "GITHUB_TOKEN-is-the-name")},
	} {
		if _, err := stageForTest(t, s, env...); err == nil || strings.Contains(err.Error(), handoffTestValue) {
			t.Errorf("%s: %v", what, err)
		}
	}

	// A key works once, and only for what was sealed to it.
	out, _ := s.Answer(json.RawMessage(`{"check":true}`), true)
	k := out.(proto.SecretStageResult)
	other, _ := s.Answer(json.RawMessage(`{"check":true}`), true)
	sealed, _ := proto.SealSecretEnv(other.(proto.SecretStageResult).Key, other.(proto.SecretStageResult).KeyID, []proto.SecretEnvVar{envVar("GITHUB_TOKEN", handoffTestValue)})
	raw, _ := json.Marshal(proto.SecretStageParams{KeyID: k.KeyID, Sealed: sealed})
	if _, err := s.Answer(raw, true); err == nil {
		t.Fatal("opened with another key")
	}
	raw, _ = json.Marshal(proto.SecretStageParams{KeyID: k.KeyID, Sealed: sealed}) // the node zeroed the first
	if _, err := s.Answer(raw, true); err == nil || !strings.Contains(err.Error(), "used") {
		t.Fatalf("the key again: %v", err)
	}
	if _, err := s.Answer(json.RawMessage(`{"env":[{"name":"GITHUB_TOKEN","value":"`+base64.StdEncoding.EncodeToString([]byte(handoffTestValue))+`"}]}`), true); err == nil {
		t.Fatal("values in the clear were taken")
	}

	res, err := stageForTest(t, s, envVar("GITHUB_TOKEN", handoffTestValue))
	if err != nil || len(res.Ticket) != 64 || time.Until(res.ExpiresAt) > proto.SecretStageKeep || time.Until(res.ExpiresAt) < time.Minute {
		t.Fatalf("staged: %+v %v", res, err)
	}
	ask := func(ticket, k string) map[string]any {
		return s.Env(ticket, k, key, t.Logf)
	}
	for what, k := range map[string]string{"no key": "", "another key": strings.Repeat("0", len(key))} {
		if resp := ask(res.Ticket, k); resp["error"] == nil || resp["env"] != nil {
			t.Fatalf("%s: %v", what, resp)
		}
	}
	if !s.has(res.Ticket) {
		t.Fatal("a refused caller used the ticket up")
	}
	// Fetched before a start named it: refused, and gone (whoever asked was not that start).
	if resp := ask(res.Ticket, key); resp["error"] == nil || resp["env"] != nil || s.has(res.Ticket) {
		t.Fatalf("fetched before its start: %v", resp)
	}
	res, _ = stageForTest(t, s, envVar("GITHUB_TOKEN", handoffTestValue))
	if !s.reserve(res.Ticket) || s.reserve(res.Ticket) || s.has(res.Ticket) {
		t.Fatal("reserved once, and only once")
	}
	if resp := ask(res.Ticket, key); fmtEnv(resp) != "GITHUB_TOKEN="+handoffTestValue {
		t.Fatalf("with the key and the ticket: %v", resp)
	}
	if resp := ask(res.Ticket, key); resp["error"] == nil || resp["env"] != nil {
		t.Fatalf("a second time: %v", resp)
	}
	if resp := ask("not-a-ticket", key); resp["error"] == nil {
		t.Fatalf("an unknown ticket: %v", resp)
	}

	// Not used in time: gone.
	res, _ = stageForTest(t, s, envVar("GITHUB_TOKEN", handoffTestValue))
	s.mu.Lock()
	st := s.staged[res.Ticket]
	st.expires = time.Now().Add(-time.Second)
	s.staged[res.Ticket] = st
	s.mu.Unlock()
	if s.has(res.Ticket) || s.reserve(res.Ticket) {
		t.Fatal("expired, still good")
	}
	if resp := ask(res.Ticket, key); resp["error"] == nil {
		t.Fatalf("expired: %v", resp)
	}
}

func fmtEnv(resp map[string]any) string {
	env, _ := resp["env"].([]string)
	return strings.Join(env, " ")
}

// Staging hides the values in what the node sends from then on, a terminal frame's base64 included, at any offset.
func TestStagedValuesAreHidden(t *testing.T) {
	s := newStage()
	if _, err := stageForTest(t, s, envVar("GITHUB_TOKEN", handoffTestValue)); err != nil {
		t.Fatal(err)
	}
	if got := s.scrub.Bytes([]byte("out: " + handoffTestValue)); string(got) != "out: "+proto.Redacted {
		t.Fatalf("terminal bytes: %q", got)
	}
	for _, lead := range []string{"", "a", "ab"} { // every base64 alignment
		frame := base64.StdEncoding.EncodeToString([]byte("\x1b[1m" + lead + handoffTestValue + "\r\n"))
		dec, err := base64.StdEncoding.DecodeString(s.scrub.Base64(frame))
		if err != nil || bytes.Contains(dec, []byte(handoffTestValue)) || !bytes.Contains(dec, []byte(lead+proto.Redacted)) {
			t.Fatalf("frame with %q in front: %v %q", lead, err, dec)
		}
	}
	var out bytes.Buffer
	p := rpc.New("t", &out)
	p.LineFilter = s.Scrubber().Filter
	_ = p.Notify("session.items", map[string]any{"items": []any{map[string]any{"text": handoffTestValue}}})
	if strings.Contains(out.String(), handoffTestValue) {
		t.Fatalf("sent: %s", out.String())
	}
}

// Only a new Claude Code start whose command personad can exec takes a ticket, and only one staged and no other
// start's; its command line carries the ticket, never a value, and runs the agent through personad launch.
func TestSecretStartCommand(t *testing.T) {
	s := newStage()
	const personad = "/opt/persona/personad"
	gw, cx, claude := Managed("gw", "claude"), Managed("cx", "codex"), Local("claude", "", "", false)
	start := func(kind string, l Launcher, resume, ticket string) error {
		_, err := s.Reserve(ticket, kind, resume, l)
		return err
	}
	res, err := stageForTest(t, s, envVar("GITHUB_TOKEN", handoffTestValue))
	if err != nil {
		t.Fatal(err)
	}
	code := func(err error) string {
		var re *rpc.Error
		if errors.As(err, &re) {
			return re.Code
		}
		return ""
	}
	for what, err := range map[string]error{
		"codex":                    start("codex", Local("codex", "", "", false), "", res.Ticket),
		"a Codex managed launcher": start("claude", cx, "", res.Ticket),
		"a resume":                 start("claude", gw, "11111111-2222-3333-4444-555555555555", res.Ticket),
		"a launcher not listed":    start("claude", Local("myclaude", "", "", false), "", res.Ticket),
		"not staged":               start("claude", gw, "", "nope"),
		"omp":                      start("omp", Local("omp", "", "", false), "", res.Ticket),
	} {
		if code(err) == "" {
			t.Errorf("%s: %v", what, err)
		}
	}
	if c := code(start("claude", gw, "", "nope")); c != proto.CodeSecretEnvGone {
		t.Errorf("not staged: %q", c)
	}
	managed, err := s.Reserve(res.Ticket, "claude", "", gw)
	if err != nil {
		t.Fatalf("gw: %v", err)
	}
	if code(start("claude", claude, "", res.Ticket)) != proto.CodeSecretEnvGone {
		t.Fatal("a second start took the same ticket")
	}

	line := managed.Command(personad+" launch gw --session-id x", personad+" launch gw", personad, osproc.ShellQuote)
	if !strings.HasPrefix(line, "/opt/persona/personad launch --ticket "+res.Ticket+" gw --session-id x") || strings.Contains(line, handoffTestValue) {
		t.Fatalf("managed: %s", line)
	}
	if res, err = stageForTest(t, s, envVar("GITHUB_TOKEN", handoffTestValue)); err != nil {
		t.Fatal(err)
	}
	plain, err := s.Reserve(res.Ticket, "claude", "", claude)
	if err != nil {
		t.Fatalf("plain claude: %v", err)
	}
	line = plain.Command("claude --session-id x", "claude", personad, osproc.ShellQuote)
	if !strings.HasPrefix(line, "/opt/persona/personad launch --ticket "+res.Ticket+" -- claude --session-id x") {
		t.Fatalf("plain claude: %s", line)
	}
	command := `CLAUDE_CONFIG_DIR="$HOME"/.claude-work claude`
	line = plain.Command(command+" --session-id x", command, personad, osproc.ShellQuote)
	if !strings.HasPrefix(line, `CLAUDE_CONFIG_DIR="$HOME"/.claude-work /opt/persona/personad launch --ticket `+res.Ticket+" -- claude --session-id x") {
		t.Fatalf("plain claude with its directory: %s", line)
	}
	plain.Drop()
	if s.take(res.Ticket, true) != nil {
		t.Fatal("a failed start left its values to be fetched")
	}
}

// A resident node refuses hand-offs on Windows, Agent starts and fills alike (personad launch would hold the values
// there); anywhere else it answers a check with a key. The tests that stage one skip on Windows
// (skipWhereStagingIsRefused).
func TestSecretStageRefusesOnlyWindows(t *testing.T) {
	s := newStage()
	for _, params := range []string{`{"check":true}`, `{"check":true,"fill":true}`} {
		out, err := s.Answer(json.RawMessage(params), true)
		if runtime.GOOS == "windows" {
			if err == nil || !strings.Contains(err.Error(), "not handed to Agents on Windows") {
				t.Errorf("%s on Windows: %+v, %v; want the refusal", params, out, err)
			}
			continue
		}
		if k, ok := out.(proto.SecretStageResult); err != nil || !ok || k.Key == "" || k.KeyID == "" {
			t.Errorf("%s: %+v, %v; want a key", params, out, err)
		}
	}
}

// secret_env and the fills come only from a resident node: a node that serves one connection forgets what it hides.
func TestOnlyAResidentNodeAnnouncesSecretFills(t *testing.T) {
	resident, single := Announced(nodeproto.Announced, true), Announced(nodeproto.Announced, false)
	for _, c := range []string{nodeproto.SecretEnv, nodeproto.SecretEnvLaunchers, nodeproto.BrowserSecretFill, nodeproto.ComputerSecretFill} {
		if !slices.Contains(resident, c) || slices.Contains(single, c) {
			t.Errorf("%s: a resident node %v, one connection's %v", c, slices.Contains(resident, c), slices.Contains(single, c))
		}
	}
	if !slices.Contains(single, nodeproto.SecretRun) {
		t.Error("one connection's node does not announce secret.run")
	}
}

// A node that serves one connection takes no hand-off: it would forget what it hides with that connection.
func TestSecretStageNeedsAResidentNode(t *testing.T) {
	if _, err := newStage().Answer(json.RawMessage(`{"check":true}`), false); err == nil || !strings.Contains(err.Error(), "resident") {
		t.Fatalf("one connection's node: %v", err)
	}
}

// Starts that name one ticket at once: one of them has it, and only its values' first fetch gets them.
func TestOneStartTakesATicket(t *testing.T) {
	s := newStage()
	res, err := stageForTest(t, s, envVar("GITHUB_TOKEN", handoffTestValue))
	if err != nil {
		t.Fatal(err)
	}
	var starts, fetches atomic.Int32
	atOnce := func(f func()) {
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(f)
		}
		wg.Wait()
	}
	atOnce(func() {
		if _, err := s.Reserve(res.Ticket, "claude", "", Local("claude", "", "", false)); err == nil {
			starts.Add(1)
		}
	})
	atOnce(func() {
		if s.Env(res.Ticket, "key", "key", func(string, ...any) {})["env"] != nil {
			fetches.Add(1)
		}
	})
	if starts.Load() != 1 || fetches.Load() != 1 {
		t.Fatalf("%d starts took the ticket, %d fetches its values", starts.Load(), fetches.Load())
	}
}
