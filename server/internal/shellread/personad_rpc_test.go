package shellread

import "testing"

func TestPersonadJSONRPCBypassBlocksRawProtocolExecution(t *testing.T) {
	cases := []struct {
		name    string
		command string
	}{
		{"mcp pipeline", `printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"tools/call"}' | personad mcp`},
		{"absolute executable", `echo '{"jsonrpc":"2.0","method":"initialize"}' | /usr/local/bin/personad mcp`},
		{"here string", `personad mcp <<< '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'`},
		{"environment and uppercase", `PERSONA_HOME=/tmp/persona Personad MCP`},
		{"sudo wrapper", `sudo -n personad mcp < request.json`},
		{"sudo user wrapper", `sudo -u nobody personad mcp`},
		{"timeout wrapper", `timeout 10s personad mcp`},
		{"subshell pipeline", `( printf '%s\n' '{"jsonrpc":"2.0","method":"tools/call"}' | personad mcp )`},
		{"nested bash", `bash -c 'printf "%s" "{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\"}" | personad mcp'`},
		{"bash login flags", `bash -lc 'personad mcp'`},
		{"sh errexit flags", `sh -ec 'personad mcp'`},
		{"zsh interactive flags", `zsh -ic 'personad mcp'`},
		{"sudo shell wrapper", `sudo bash -c 'personad mcp'`},
		{"eval", `eval "personad mcp"`},
		{"command eval", `command eval 'personad mcp'`},
		{"python subprocess list", `python3 -c 'import subprocess; subprocess.run(["personad","mcp"])'`},
		{"node execSync", `node -e 'require("child_process").execSync("personad mcp")'`},
		{"command substitution executable", `$(command -v personad) mcp`},
		{"parameter expansion executable", `$P mcp`},
		{"escaped executable letters", `pers\onad mcp`},
		{"legacy daemon binary", `jarvisd mcp`},
		{"node stdio", `cat request.json | personad node --stdio`},
		{"node defaults to stdio", `personad node < request.json`},
		{"windows executable", `C:\Persona\personad.exe mcp < request.json`},
		{"shell heredoc", "bash <<'EOF'\npersonad mcp\nEOF\n"},
		{"pipe into shell", `echo 'personad mcp' | bash`},
		{"unix socket client", `printf '%s\n' '{"jsonrpc":"2.0","method":"tools/call"}' | socat - UNIX-CONNECT:/tmp/.persona/node.sock`},
		{"python unix socket", `python3 -c 'import socket; s=socket.socket(socket.AF_UNIX); s.connect("/tmp/node.sock"); s.sendall(b"{\"kind\":\"mcp.tools/call\"}")'`},
		{"curl unix socket", `curl --unix-socket /tmp/node.sock -d '{"jsonrpc":"2.0","method":"tools/call"}' http://localhost/rpc`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !PersonadJSONRPCBypass(tc.command) {
				t.Fatalf("allowed a raw personad RPC bypass: %s", tc.command)
			}
		})
	}
}

func TestPersonadJSONRPCBypassAllowsSupportedAndTextCommands(t *testing.T) {
	cases := []struct {
		name    string
		command string
	}{
		{"tool with JSON argument", `personad tool kb_search '{"query":"meeting notes"}'`},
		{"tool report and jq", `personad tool report_to_supervisor '{"kind":"done","text":"finished"}' | jq .`},
		{"tool arguments mention protocol", `personad tool kb_search '{"query":"\"jsonrpc\" and personad mcp"}'`},
		{"status", `personad status`},
		{"hub status pipeline", `personad hub status | jq .`},
		{"version", `personad --version`},
		{"node doctor", `personad node doctor --json`},
		{"node attach", `personad node --attach`},
		{"node help", `personad node --help`},
		{"mcp help", `personad mcp --help`},
		{"search source", `rg personad docs/`},
		{"prose echo", `echo 'do not pipe JSON-RPC into personad mcp'`},
		{"commit message", `git commit -m "fix retrieval of personad mcp"`},
		{"pull request body", `gh pr create --body "example bash -c 'personad mcp' and eval personad mcp"`},
		{"ripgrep pattern", `rg 'bash -c.*personad mcp' docs`},
		{"grep pattern", `grep -R "personad mcp" .`},
		{"command lookup", `command -v personad mcp`},
		{"timeout grep", `timeout 30 grep -rn personad mcp`},
		{"python print", `python3 -c 'print("personad mcp")'`},
		{"python search list", `python3 -c 'import subprocess; subprocess.run(["rg","personad","mcp"])'`},
		{"shell script file", `bash scripts/check_personad_mcp.sh`},
		{"malformed shell text", `echo "unterminated personad mcp`},
		{"state directory listing", `ls -la ~/.persona`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if PersonadJSONRPCBypass(tc.command) {
				t.Fatalf("blocked a supported or text-only command: %s", tc.command)
			}
		})
	}
}
