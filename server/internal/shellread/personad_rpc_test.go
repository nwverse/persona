package shellread

import "testing"

func TestPersonadJSONRPCBypassBlocksRawProtocolPipes(t *testing.T) {
	cases := []struct {
		name    string
		command string
	}{
		{"mcp pipeline", `printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"tools/call"}' | personad mcp`},
		{"absolute executable", `echo '{"jsonrpc":"2.0","method":"initialize"}' | /usr/local/bin/personad mcp`},
		{"here string", `personad mcp <<< '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'`},
		{"environment and uppercase", `PERSONA_HOME=/tmp/persona Personad MCP`},
		{"sudo wrapper", `sudo -n personad mcp < request.json`},
		{"timeout wrapper", `timeout 10s personad mcp`},
		{"subshell pipeline", `( printf '%s\n' '{"jsonrpc":"2.0","method":"tools/call"}' | personad mcp )`},
		{"nested bash", `bash -c 'printf "%s" "{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\"}" | personad mcp'`},
		{"python subprocess", `python3 -c 'import subprocess; subprocess.run("personad mcp", shell=True)'`},
		{"eval", `eval "personad mcp"`},
		{"node stdio", `cat request.json | personad node --stdio`},
		{"node defaults to stdio", `personad node < request.json`},
		{"windows executable", `C:\Persona\personad.exe mcp < request.json`},
		{"unix socket client", `printf '%s\n' '{"jsonrpc":"2.0","method":"tools/call"}' | socat - UNIX-CONNECT:/tmp/.persona/node.sock`},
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

func TestPersonadJSONRPCBypassAllowsSupportedCLI(t *testing.T) {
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
		{"state directory listing", `ls -la ~/.persona`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if PersonadJSONRPCBypass(tc.command) {
				t.Fatalf("blocked a supported command: %s", tc.command)
			}
		})
	}
}
