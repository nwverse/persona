package node

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkPathChecksAndCredentialProtection(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		// Positive regressions: read-only path / existence checks mentioning lark-cli stay card-free.
		{"ls binary paths with log tail and fallback", `cd /tmp/repo && tail -n 2 log.jsonl && echo "---PATH---" && ls -la /home/user/.npm-global/bin/lark-cli /usr/local/bin/lark-cli 2>&1 || true`, 0},
		{"ls binary path under HOME", `ls -la "$HOME/.local/bin/lark-cli" 2>&1 || true`, 0},
		{"ls binary path through literal dir var", `D=/usr/local/bin; ls -la "$D/lark-cli"`, 0},
		{"stat binary path", `stat /usr/local/bin/lark-cli 2>&1 || true`, 0},
		{"for loop plain bracket executable check", `for p in ~/.local/bin /usr/local/bin; do [ -x "$p/lark-cli" ] && echo "FOUND"; done`, 0},
		{"plain test executable check", `test -x /usr/local/bin/lark-cli && echo "FOUND"`, 0},
		{"if plain bracket check", `if [ -f /usr/local/bin/lark-cli ]; then echo ok; fi`, 0},
		{"plain bracket string equality", `p=/usr/local/bin; [ "$p/lark-cli" = "/usr/local/bin/lark-cli" ] && echo ok`, 0},

		// Adversarial controls: dynamic paths, zsh arithmetic/subscripts, find, pipes, and writes stay blocked.
		{"ls unknown var dir naming lark-cli stays blocked", `ls "$D/lark-cli"`, 1},
		{"ls loop var dir naming lark-cli stays blocked", `for p in ~/.config; do ls "$p/lark-cli"; done`, 1},
		{"ls dynamic HOME override stays blocked", `HOME=$(choose_home); ls "$HOME/lark-cli"`, 1},
		{"ls piped into sh stays blocked", `ls /usr/local/bin/lark-cli | sh`, 1},
		{"ls redirected then executed stays blocked", `ls /usr/local/bin/lark-cli > /tmp/p.sh; bash /tmp/p.sh`, 1},
		{"custom path ls stays blocked", `/tmp/ls /usr/local/bin/lark-cli`, 1},
		{"custom path stat stays blocked", `/tmp/stat /usr/local/bin/lark-cli`, 1},
		{"stat with env assignment stays blocked", `FOO=1 stat /usr/local/bin/lark-cli`, 1},
		{"find with lark-cli stays blocked", `find /usr/local/bin -name lark-cli -exec sh -c 'echo {}' \;`, 1},
		{"bracket zsh -v subscript stays blocked", `[ -v 'a[X=1]' -a -x /usr/local/bin/lark-cli ]`, 1},
		{"bracket zsh -eq arithmetic stays blocked", `[ 1 -eq 'a[X=1]' -a -x /usr/local/bin/lark-cli ]`, 1},
		{"bracket dynamic operator stays blocked", `[ "$OP" "$p/lark-cli" ]`, 1},
		{"bracket zsh param subscript stays blocked", `[ -x "$p[X=1]/lark-cli" ]`, 1},
		{"bracket zsh param modifier stays blocked", `[ -x "$p:h/lark-cli" ]`, 1},
		{"bracket param default assignment stays blocked", `[ -x "${p:=x}/lark-cli" ]`, 1},
		{"bracket array subscript stays blocked", `[ -x "${p[1]}/lark-cli" ]`, 1},
		{"bracket command substitution stays blocked", `[ -x "$(choose_bin /usr/local/bin/lark-cli)" ]`, 1},
		{"test piped into bash stays blocked", `test -x /usr/local/bin/lark-cli | bash`, 1},
		{"ls followed by lark-cli send stays blocked", `ls /usr/local/bin/lark-cli && lark-cli im +messages-send --chat-id oc_example --text hi`, 1},
		{"if lark-cli send stays blocked", `if lark-cli im +messages-send --chat-id oc_example --text hi; then echo ok; fi`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards) })
	}

	// Credential / config directory access must always be denied (never silently allowed or leaked past trailing space/quotes).
	for _, tc := range []struct {
		name, command string
	}{
		{"ls dot-lark-cli and dot-config-lark-cli", `ls ~/.lark-cli ~/.config/lark-cli`},
		{"ls dot-lark-cli with stderr redirect", `ls ~/.lark-cli 2>&1`},
		{"ls quoted dot-lark-cli", `ls "~/.lark-cli"`},
		{"ls dot-config-lark-cli", `ls ~/.config/lark-cli`},
		{"cat dot-config-lark-cli file", `cat ~/.config/lark-cli/config.json`},
		{"stat dot-lark-cli", `stat ~/.lark-cli`},
		{"stat dot-config-lark-cli", `stat ~/.config/lark-cli`},
		{"bracket dir check on dot-lark-cli", `[ -d ~/.lark-cli ]`},
		{"bracket exists check on dot-config-lark-cli", `[ -e ~/.config/lark-cli ]`},
		{"ls literal var resolving to dot-config-lark-cli", `D=~/.config; ls "$D/lark-cli"`},
		{"ls HOME overridden to dot-config resolving to dot-config-lark-cli", `HOME=/tmp/.config; ls "$HOME/lark-cli"`},
		{"test literal var resolving to dot-config-lark-cli", `D=~/.config; [ -d "$D/lark-cli" ]`},
		{"test exported var resolving to dot-config-lark-cli", `export D=~/.config; [ -d "$D/lark-cli" ]`},
		// Variable ending in '/' concatenated directly with .lark-cli or .config/lark-cli.
		{"cat trailing-slash var concatenated with dot-lark-cli file", `S=$HOME/; cat $S.lark-cli/config.json`},
		{"cat quoted trailing-slash var concatenated with dot-lark-cli", `S=$HOME/; cat "$S.lark-cli"`},
		{"ls trailing-slash var concatenated with dot-lark-cli and redirect", `S=$HOME/; ls $S.lark-cli 2>&1`},
		{"ls braced trailing-slash var concatenated with dot-lark-cli", `S=$HOME/; ls ${S}.lark-cli`},
		{"stat trailing-slash var concatenated with dot-lark-cli", `S=$HOME/; stat "$S.lark-cli"`},
		{"bracket check trailing-slash var concatenated with dot-lark-cli", `S=$HOME/; [ -d "$S.lark-cli" ]`},
		{"ls trailing-slash var concatenated with dot-config-lark-cli", `S=$HOME/; ls $S.config/lark-cli`},
		{"cat trailing-slash var concatenated with double-slash dot-config-lark-cli", `S=$HOME/; cat $S.config//lark-cli/config.json`},
		// Redundant slashes and dot/parent segments inside .config/.../lark-cli.
		{"ls double-slash dot-config-lark-cli", `ls ~/.config//lark-cli`},
		{"ls triple-slash dot-config-lark-cli file", `ls ~/.config///lark-cli/config.json`},
		{"ls dot-segment dot-config-lark-cli", `ls ~/.config/./lark-cli`},
		{"ls mixed slashes and dot-segment dot-config-lark-cli", `ls ~/.config//./lark-cli 2>&1`},
		{"cat double-slash dot-config-lark-cli file", `cat ~/.config//lark-cli/config.json`},
		{"ls parent-segment dot-config-lark-cli", `ls ~/.config/foo/../lark-cli`}, {"cat parent-segment dot-config-lark-cli file", `cat ~/.config/foo/../lark-cli/config.json`}, {"bracket parent-segment dot-config-lark-cli", `[ -d ~/.config/foo/../lark-cli ]`}, {"stat var parent-segment dot-config-lark-cli", `D=~/.config/foo/..; stat "$D/lark-cli"`},
		{"bracket double-slash dot-config-lark-cli", `[ -d ~/.config//lark-cli ]`},
		// Trailing-slash variable joined with /lark-cli or lark-cli.
		{"ls trailing-slash dot-config var with slash lark-cli", `D=~/.config/; ls "$D/lark-cli"`},
		{"ls trailing-slash dot-config var with braced lark-cli", `D=~/.config/; ls "${D}lark-cli"`},
		{"cat trailing-slash dot-config var with slash lark-cli file", `D=~/.config/; cat "$D/lark-cli/config.json"`},
		{"stat trailing-slash dot-config var with slash lark-cli", `D=~/.config/; stat "$D/lark-cli"`},
		{"bracket trailing-slash dot-config var with slash lark-cli", `D=~/.config/; [ -d "$D/lark-cli" ]`},
		{"ls HOME dot-config trailing-slash var with slash lark-cli", `D="$HOME/.config/"; ls "$D/lark-cli"`},
		{"ls chained HOME trailing-slash vars resolving to dot-config-lark-cli", `S=$HOME/; D="${S}.config/"; ls "$D/lark-cli"`},
		{"cat redirected from trailing-slash dot-config var", `D=~/.config/; cat < "$D/lark-cli/config.json"`},
		{"ls exported trailing-slash dot-config var with slash lark-cli", `export D=~/.config/; ls "$D/lark-cli"`},
	} {
		t.Run("deny/"+tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			if v := classifyLark(tc.command, nil, cwd, nil); v.deny == "" {
				t.Fatalf("classifyLark did not deny %q: verdict=%+v", tc.command, v)
			}
			if v := classifyLarkRelaxed(tc.command, nil, cwd, nil, nil, true); v.deny == "" {
				t.Fatalf("classifyLarkRelaxed did not deny %q: verdict=%+v", tc.command, v)
			}
		})
	}
}

func TestLarkFPFixesPermissionModes(t *testing.T) {
	const readInspect = `ls -la /usr/local/bin/lark-cli 2>&1 || true`
	const exportRead = `export G=/tmp/example/scripts/ex.sh; unset OTHER; echo "rc=$?"; $G GET /health`
	const exportWrite = `export G=/tmp/example/scripts/ex.sh; unset OTHER; echo "rc=$?"; $G POST /messages/example/recall`
	for _, tc := range []struct {
		name, origin, mode, command, want string
		health                            bool
		cards                             int
	}{
		// Read-only path check never bypasses default/plan permission flow.
		{name: "default mode keeps normal flow for ls lark-cli", mode: proto.ModeDefault, command: readInspect, want: ""},
		{name: "plan mode keeps normal flow for ls lark-cli", mode: proto.ModePlan, command: readInspect, want: ""},
		// Exported read gate still follows mode rules; writes always confirm or refuse in inbox.
		{name: "default mode keeps normal flow for mixed export read", mode: proto.ModeDefault, command: exportRead, want: ""},
		{name: "plan mode keeps normal flow for mixed export read", mode: proto.ModePlan, command: exportRead, want: ""},
		{name: "default mode confirms export gate write", mode: proto.ModeDefault, command: exportWrite, want: "deny", cards: 1},
		{name: "plan mode confirms export gate write", mode: proto.ModePlan, command: exportWrite, want: "deny", cards: 1},
		{name: "inbox refuses export gate write", origin: originInbox, mode: proto.ModeBypass, command: exportWrite, want: "deny"},
		{name: "health confirms export gate write", mode: proto.ModeBypass, command: exportWrite, health: true, want: "deny", cards: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			fh := withFakeHub(t, n)
			cwd := t.TempDir()
			n.larkCfg, n.larkCfgAt = olCfg(), time.Now().Add(time.Hour)
			n.larkCfg.Gates = []proto.CommandGate{exampleGate("")}
			n.procs[testThread] = &assistantProc{id: testThread, agent: "claude", origin: tc.origin, cwd: cwd, exited: make(chan struct{})}
			n.persistModes(testThread, tc.mode, "")
			if tc.health {
				n.gates().markSpace(testThread)
			}
			fh.answer = func(proto.Interaction) proto.Resolution { no := false; return proto.Resolution{Allow: &no} }
			decision, reason, err := n.larkCheck(context.Background(), testThread, cwd, tc.command,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil || decision != tc.want || len(fh.interactions()) != tc.cards {
				t.Fatalf("decision=%q reason=%q cards=%d err=%v; want %q/%d", decision, reason, len(fh.interactions()), err, tc.want, tc.cards)
			}
		})
	}
}

func TestLarkCommandLookupFlags(t *testing.T) {
	gates := []proto.CommandGate{exampleGate("")}
	for _, tc := range []struct {
		name, command string
		wantUnknown   bool
		wantCalls     int
	}{
		{"command -p -v lark-cli", `command -p -v lark-cli`, false, 0},
		{"command -p -V lark-cli", `command -p -V lark-cli`, false, 0},
		{"command -pv lark-cli", `command -pv lark-cli`, false, 0},
		{"command -pV lark-cli", `command -pV lark-cli`, false, 0},
		{"command -vp lark-cli", `command -vp lark-cli`, false, 0},
		{"command -v -p lark-cli", `command -v -p lark-cli`, false, 0},
		{"command -v -- lark-cli", `command -v -- lark-cli`, false, 0},
		{"command -p -v gate with read", `command -p -v ex; timeout 20 ex GET /health`, false, 1},
		{"command -pv gate with read", `command -pv ex; timeout 20 ex GET /health`, false, 1},
		{"command -p lark-cli write stays classified", `command -p lark-cli im +messages-send --chat-id oc_example --text hi`, false, 1},
		{"command -p -- lark-cli write stays classified", `command -p -- lark-cli im +messages-send --chat-id oc_example --text hi`, false, 1},
		{"command -p gate write stays classified", `command -p ex POST /messages/example/recall`, false, 1},
		{"command -x -v lark-cli invalid flag stays unknown", `command -x -v lark-cli`, true, 0},
		{"command -- -v lark-cli stays non-lookup", `command -- -v lark-cli`, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := classifyLark(tc.command, gates, t.TempDir(), testGatewayRisk)
			if v.unknown != tc.wantUnknown || len(v.calls) != tc.wantCalls {
				t.Fatalf("classifyLark(%q): unknown=%v calls=%d (nonCall=%v), want unknown=%v calls=%d",
					tc.command, v.unknown, len(v.calls), v.nonCallMentionsGateOrCLI, tc.wantUnknown, tc.wantCalls)
			}
		})
	}
}
