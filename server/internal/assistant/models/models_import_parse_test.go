package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// gateway is a Claude Code gateway draft's provider.
func gateway(base, auth, key string) pastedProvider {
	return pastedProvider{Kind: "launcher", Agent: "claude", API: "messages", BaseURL: base, Auth: auth, APIKey: key}
}

// withModels is p with models (the first is its model).
func withModels(p pastedProvider, ids ...string) pastedProvider {
	for _, id := range ids {
		p.Models = append(p.Models, proto.ProviderModel{ID: id})
	}
	if len(ids) > 0 {
		p.Model = ids[0]
	}
	return p
}

func checkPaste(t *testing.T, text string, want PasteResult) {
	t.Helper()
	got := ParsePaste(text)
	if !reflect.DeepEqual(got, want) {
		gj, _ := json.MarshalIndent(got, "", " ")
		wj, _ := json.MarshalIndent(want, "", " ")
		t.Fatalf("got  %s\nwant %s", gj, wj)
	}
}

func notes(n ...pasteNote) []pasteNote { return n }

func TestParsePasteShell(t *testing.T) {
	kimi := gateway("https://gw.example.com", "bearer", pasteKeyA)
	kimi.Name, kimi.Model, kimi.Args = "kimi", "kimi-k3", []string{"--dangerously-skip-permissions"}
	kimi.Models = []proto.ProviderModel{{ID: "kimi-k3", ContextWindow: 1000000}}
	cases := []struct {
		name, text string
		want       PasteResult
	}{
		{
			name: "a single-quoted alias with a /v1 address",
			text: `alias kimi='ANTHROPIC_BASE_URL=https://gw.example.com/v1/ ANTHROPIC_AUTH_TOKEN="Bearer ` + pasteKeyA + `" ANTHROPIC_MODEL=kimi-k3[1m] claude --dangerously-skip-permissions'`,
			want: PasteResult{Format: "shell", Notes: []pasteNote{}, Drafts: []pasteDraft{{Label: "kimi", Aliases: []string{"kimi"}, Provider: kimi}}},
		},
		{
			name: "double quotes, no quotes, an alias without a key",
			text: "alias a=\"ANTHROPIC_BASE_URL=https://a.example.com ANTHROPIC_API_KEY=" + pasteKeyA + " claude\"\n" +
				`alias b=ANTHROPIC_BASE_URL=https://b.example.com\ claude`,
			want: PasteResult{Format: "shell", Notes: []pasteNote{}, Drafts: []pasteDraft{
				{Label: "a", Aliases: []string{"a"}, Provider: pastedProvider{Kind: "launcher", Agent: "claude", API: "messages", Name: "a",
					BaseURL: "https://a.example.com", Auth: "api_key", APIKey: pasteKeyA, Args: []string{}}},
				{Label: "b", Aliases: []string{"b"}, Provider: pastedProvider{Kind: "launcher", Agent: "claude", API: "messages", Name: "b",
					BaseURL: "https://b.example.com", Auth: "api_key", Args: []string{}}, Notes: notes(pasteNote{Code: NoteNoKey})},
			}},
		},
		{
			name: "exports and a command line with its own variables",
			text: "export ANTHROPIC_BASE_URL=https://gw.example.com\nexport ANTHROPIC_AUTH_TOKEN=\"" + pasteKeyA + "\" DISABLE_TELEMETRY=1\n" +
				"ANTHROPIC_MODEL=glm-5 claude -c",
			want: PasteResult{Format: "shell", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: func() pastedProvider {
					p := withModels(gateway("https://gw.example.com", "bearer", pasteKeyA), "glm-5")
					p.Args, p.Env = []string{"-c"}, "DISABLE_TELEMETRY=1"
					return p
				}(),
				EnvNames: []string{"DISABLE_TELEMETRY"},
			}}},
		},
		{
			name: ".env lines with quotes and comments",
			text: "# the team's gateway\nANTHROPIC_BASE_URL=\"https://gw.example.com/anthropic\"  # it's ours\n" +
				"export ANTHROPIC_API_KEY='" + pasteKeyA + "'\nAPI_TIMEOUT_MS=600000\nGATEWAY_LABEL=\"team blue\"\nAWS_SECRET_ACCESS_KEY=sk-example-aws\n",
			want: PasteResult{Format: "shell", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: func() pastedProvider {
					p := gateway("https://gw.example.com/anthropic", "api_key", pasteKeyA)
					p.TimeoutMS, p.Env = 600000, `GATEWAY_LABEL="team blue"`
					return p
				}(),
				EnvNames: []string{"GATEWAY_LABEL"}, SkippedEnv: []SkippedEnv{{Name: "AWS_SECRET_ACCESS_KEY", Reason: "credential"}},
			}}},
		},
		{
			name: "line continuations, CRLF",
			text: "ANTHROPIC_BASE_URL=https://gw.example.com \\\r\n  ANTHROPIC_AUTH_TOKEN=" + pasteKeyA + " \\\r\n  claude --model x\r\nfi\r\n",
			want: PasteResult{Format: "shell", Notes: notes(pasteNote{Code: NoteNotClaude, Line: 4}), Drafts: []pasteDraft{{
				Provider: func() pastedProvider {
					p := gateway("https://gw.example.com", "bearer", pasteKeyA)
					p.Args = []string{"--model", "x"}
					return p
				}(),
			}}},
		},
		{
			name: "aliases on one gateway and key are one draft; another key another",
			text: "alias k1='ANTHROPIC_BASE_URL=https://gw.example.com ANTHROPIC_AUTH_TOKEN=" + pasteKeyA + " ANTHROPIC_MODEL=m1 claude'\n" +
				"alias k2='ANTHROPIC_BASE_URL=https://gw.example.com/ ANTHROPIC_AUTH_TOKEN=" + pasteKeyA + " ANTHROPIC_MODEL=m2 claude'\n" +
				"alias k3='ANTHROPIC_BASE_URL=https://gw.example.com ANTHROPIC_AUTH_TOKEN=" + pasteKeyB + " ANTHROPIC_MODEL=m1 claude'\n",
			want: PasteResult{Format: "shell", Notes: []pasteNote{}, Drafts: []pasteDraft{
				{Label: "k1, k2", Aliases: []string{"k1", "k2"}, Provider: func() pastedProvider {
					p := withModels(gateway("https://gw.example.com", "bearer", pasteKeyA), "m1", "m2")
					p.Name, p.Args = "k1", []string{}
					return p
				}()},
				{Label: "k3", Aliases: []string{"k3"}, Provider: func() pastedProvider {
					p := withModels(gateway("https://gw.example.com", "bearer", pasteKeyB), "m1")
					p.Name, p.Args = "k3", []string{}
					return p
				}()},
			}},
		},
		{
			name: "aliases that differ in more than the model are a draft each",
			text: "export ANTHROPIC_BASE_URL=https://gw.example.com ANTHROPIC_AUTH_TOKEN=" + pasteKeyA + "\n" +
				"alias d1='ANTHROPIC_MODEL=m1 claude'\nalias d2='CLAUDE_CODE_EFFORT_LEVEL=high ANTHROPIC_MODEL=m2 claude'\n",
			want: PasteResult{Format: "shell", Notes: []pasteNote{}, Drafts: []pasteDraft{
				{Label: "d1", Aliases: []string{"d1"}, Provider: func() pastedProvider {
					p := withModels(gateway("https://gw.example.com", "bearer", pasteKeyA), "m1")
					p.Name, p.Args = "d1", []string{}
					return p
				}()},
				{Label: "d2", Aliases: []string{"d2"}, Provider: func() pastedProvider {
					p := withModels(gateway("https://gw.example.com", "bearer", pasteKeyA), "m2")
					p.Name, p.Args, p.Effort = "d2", []string{}, "high"
					return p
				}()},
			}},
		},
		{
			name: "other aliases and commands, Claude Code's own sign-in, shell expansions, a user in the address",
			text: "alias ll='ls -la'\nalias cx='OPENAI_API_KEY=sk-example-codex codex'\nalias plain='claude'\n" +
				"alias v='ANTHROPIC_BASE_URL=$GATEWAY claude'\nalias u='ANTHROPIC_BASE_URL=https://user:pw-example@gw.example.com claude'\n" +
				"alias w='ANTHROPIC_BASE_URL=https://gw.example.com ANTHROPIC_AUTH_TOKEN=$(cat ~/.key) claude'\n" +
				"claude\nf() { claude; }\nalias -g\nsource ~/.zshrc.local\n",
			want: PasteResult{Format: "shell", Notes: notes( // in text order
				pasteNote{Code: NoteNotClaude, Name: "ll"}, pasteNote{Code: NoteNotClaude, Name: "cx"},
				pasteNote{Code: NoteNoGateway, Name: "plain"}, pasteNote{Code: NoteURLShell, Name: "v"}, pasteNote{Code: NoteURLUser, Name: "u"},
				pasteNote{Code: NoteNoGateway, Line: 7}, pasteNote{Code: NoteLineUnused, Line: 8}, pasteNote{Code: NoteLineUnused, Line: 9},
				pasteNote{Code: NoteNotClaude, Line: 10},
			), Drafts: []pasteDraft{{Label: "w", Aliases: []string{"w"}, Provider: func() pastedProvider {
				p := gateway("https://gw.example.com", "bearer", "")
				p.Name, p.Args = "w", []string{}
				return p
			}(), Notes: notes(pasteNote{Code: NoteKeyShell})}}},
		},
		{
			name: "aliases see every export, a command line only the ones before it",
			text: "alias late='claude'\nclaude\nexport ANTHROPIC_BASE_URL=https://gw.example.com\n",
			want: PasteResult{Format: "shell", Notes: notes(pasteNote{Code: NoteNoGateway, Line: 2}), Drafts: []pasteDraft{{
				Label: "late", Aliases: []string{"late"}, Provider: func() pastedProvider {
					p := gateway("https://gw.example.com", "api_key", "")
					p.Name, p.Args = "late", []string{}
					return p
				}(), Notes: notes(pasteNote{Code: NoteNoKey})}}},
		},
		{
			name: "an alias defined again counts where its last definition is",
			text: "alias k='ANTHROPIC_BASE_URL=https://old.example.com claude'\nalias j='ANTHROPIC_BASE_URL=https://j.example.com claude'\n" +
				"alias k='ANTHROPIC_BASE_URL=https://new.example.com claude'\n",
			want: PasteResult{Format: "shell", Notes: []pasteNote{}, Drafts: []pasteDraft{
				{Label: "j", Aliases: []string{"j"}, Provider: func() pastedProvider {
					p := gateway("https://j.example.com", "api_key", "")
					p.Name, p.Args = "j", []string{}
					return p
				}(), Notes: notes(pasteNote{Code: NoteNoKey})},
				{Label: "k", Aliases: []string{"k"}, Provider: func() pastedProvider {
					p := gateway("https://new.example.com", "api_key", "")
					p.Name, p.Args = "k", []string{}
					return p
				}(), Notes: notes(pasteNote{Code: NoteNoKey})},
			}},
		},
		{
			name: "an alias defined again as something else is no longer a claude alias",
			text: "alias k='ANTHROPIC_BASE_URL=https://gw.example.com claude'\nalias k='ls -la'\n",
			want: PasteResult{Format: "shell", Notes: notes(pasteNote{Code: NoteNotClaude, Name: "k"}), Drafts: []pasteDraft{}},
		},
		{
			name: "variables without a gateway",
			text: "export ANTHROPIC_MODEL=opus\n",
			want: PasteResult{Format: "shell", Notes: notes(pasteNote{Code: NoteNoGateway}), Drafts: []pasteDraft{}},
		},
		{
			name: "an address set to an expansion",
			text: "export ANTHROPIC_BASE_URL=\"${GATEWAY}\"\n",
			want: PasteResult{Format: "shell", Notes: notes(pasteNote{Code: NoteURLShell, Line: 1}), Drafts: []pasteDraft{}},
		},
		{name: "variables of something else", text: "DATABASE_URL=postgres://db.example.com\n", want: PasteResult{Notes: notes(pasteNote{Code: NoteUnrecognized}), Drafts: []pasteDraft{}}},
		{name: "prose", text: "hello there\nit's a key\n", want: PasteResult{Notes: notes(pasteNote{Code: NoteUnrecognized}), Drafts: []pasteDraft{}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { checkPaste(t, c.text, c.want) })
	}
}

func TestParsePasteSettings(t *testing.T) {
	cases := []struct {
		name, text string
		want       PasteResult
	}{
		{
			name: "env, model, headers, values that are no strings; with a key in env, apiKeyHelper says nothing",
			text: `{"env": {"ANTHROPIC_BASE_URL": "https://gw.example.com/", "ANTHROPIC_AUTH_TOKEN": "` + pasteKeyA + `",
				"ANTHROPIC_CUSTOM_HEADERS": "X-Team: blue\nX-Api-Key: sk-example-hdr\nAuthorization: Basic sk-example-basic",
				"API_TIMEOUT_MS": 600000, "DISABLE_TELEMETRY": "1", "ENABLE_X": true},
				"model": "glm-5", "apiKeyHelper": "~/bin/key.sh", "permissions": {"allow": []}}`,
			want: PasteResult{Format: "settings", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: func() pastedProvider {
					p := withModels(gateway("https://gw.example.com", "bearer", pasteKeyA), "glm-5")
					p.Headers, p.Env = "X-Team: blue", "DISABLE_TELEMETRY=1"
					return p
				}(),
				EnvNames:       []string{"DISABLE_TELEMETRY"},
				SkippedHeaders: []skippedHeader{{Name: "X-Api-Key", Reason: "credential"}, {Name: "Authorization", Reason: "credential"}},
			}}},
		},
		{
			name: "no key in env: apiKeyHelper says why",
			text: `{"env": {"ANTHROPIC_BASE_URL": "https://gw.example.com"}, "apiKeyHelper": "~/bin/key.sh"}`,
			want: PasteResult{Format: "settings", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: gateway("https://gw.example.com", "api_key", ""), Notes: notes(pasteNote{Code: NoteKeyHelper}),
			}}},
		},
		{
			name: "env's model wins; no key",
			text: `{"env": {"ANTHROPIC_BASE_URL": "https://gw.example.com", "ANTHROPIC_MODEL": "m-env"}, "model": "m-top"}`,
			want: PasteResult{Format: "settings", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: withModels(gateway("https://gw.example.com", "api_key", ""), "m-env"), Notes: notes(pasteNote{Code: NoteNoKey}),
			}}},
		},
		{name: "Claude Code's own sign-in", text: `{"model": "opus"}`, want: PasteResult{Format: "settings", Notes: notes(pasteNote{Code: NoteNoGateway}), Drafts: []pasteDraft{}}},
		{name: "invalid JSON", text: `{"env": {"ANTHROPIC_BASE_URL": "https://gw.example.com",`, want: PasteResult{Notes: notes(pasteNote{Code: NoteInvalidJSON}), Drafts: []pasteDraft{}}},
		{name: "other JSON", text: `[{"env": {}}]`, want: PasteResult{Notes: notes(pasteNote{Code: NoteUnrecognized}), Drafts: []pasteDraft{}}},
		{name: "an object of something else", text: `{"name": "x"}`, want: PasteResult{Notes: notes(pasteNote{Code: NoteUnrecognized}), Drafts: []pasteDraft{}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { checkPaste(t, c.text, c.want) })
	}
}

func TestParsePasteCurl(t *testing.T) {
	cases := []struct {
		name, text string
		want       PasteResult
	}{
		{
			name: "Messages: x-api-key, headers, a proxy, a JSON body over several lines",
			text: "curl https://gw.example.com/v1/messages \\\n  -H \"x-api-key: " + pasteKeyA + "\" \\\n" +
				"  -H 'anthropic-version: 2023-06-01' -H \"content-type: application/json\" \\\n" +
				"  -H \"X-Team: blue\" -H \"X-Org-Token: sk-example-org\" -x http://proxy.example.com:8080 --noproxy localhost \\\n" +
				"  -u user:pw-example -k -sS -X POST --cert /tmp/c.pem \\\n  -d '{\n    \"model\": \"claude-x\",\n    \"max_tokens\": 10\n  }'\n",
			want: PasteResult{Format: "curl", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: func() pastedProvider {
					p := withModels(gateway("https://gw.example.com", "api_key", pasteKeyA), "claude-x")
					p.Headers, p.Proxy, p.NoProxy = "X-Team: blue", "http://proxy.example.com:8080", "localhost"
					return p
				}(),
				SkippedHeaders: []skippedHeader{{Name: "anthropic-version", Reason: "protocol"}, {Name: "content-type", Reason: "protocol"},
					{Name: "X-Org-Token", Reason: "credential"}},
				Notes: notes(pasteNote{Code: NoteCurlOption, Name: "-u"}, pasteNote{Code: NoteCurlOption, Name: "-k"},
					pasteNote{Code: NoteCurlOption, Name: "--cert"}),
			}}},
		},
		{
			name: "Chat Completions: Bearer and custom headers, proxy options noted",
			text: "KEY=1 curl -sSL https://api.example.com/v1/chat/completions -H \"Authorization: Bearer " + pasteKeyB + "\" -H \"X-Team: blue\" " +
				"-x http://proxy.example.com:1 --noproxy localhost --json '{\"model\":\"gpt-x\"}'\necho done\n",
			want: PasteResult{Format: "curl", Notes: notes(pasteNote{Code: NoteLineUnused, Line: 2}), Drafts: []pasteDraft{{
				Provider: func() pastedProvider {
					p := withModels(pastedProvider{Kind: "api", API: "chat", BaseURL: "https://api.example.com/v1", Auth: "bearer", APIKey: pasteKeyB}, "gpt-x")
					p.Headers = "X-Team: blue"
					return p
				}(),
				Notes: notes(pasteNote{Code: NoteCurlOption, Name: "-x"}, pasteNote{Code: NoteCurlOption, Name: "--noproxy"}),
			}}},
		},
		{
			name: "Responses, the key a variable",
			text: `curl https://api.example.com/prefix/v1/responses/ -H 'Authorization: Bearer $OPENAI_API_KEY'`,
			want: PasteResult{Format: "curl", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: pastedProvider{Kind: "api", API: "responses", BaseURL: "https://api.example.com/prefix/v1", Auth: "bearer"},
				Notes:    notes(pasteNote{Code: NoteKeyShell}),
			}}},
		},
		{
			name: "Chat Completions without /v1",
			text: `curl https://api.example.com/chat/completions -H 'Authorization: Bearer ` + pasteKeyB + `' -d '{"model":"chat-x"}'`,
			want: PasteResult{Format: "curl", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: withModels(pastedProvider{Kind: "api", API: "chat", BaseURL: "https://api.example.com", Auth: "bearer", APIKey: pasteKeyB}, "chat-x"),
			}}},
		},
		{
			name: "Chat Completions under another version prefix",
			text: `curl "https://api.example.com/v1beta/openai/chat/completions" -H "Authorization: Bearer ` + pasteKeyB + `"`,
			want: PasteResult{Format: "curl", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: pastedProvider{Kind: "api", API: "chat", BaseURL: "https://api.example.com/v1beta/openai", Auth: "bearer", APIKey: pasteKeyB},
			}}},
		},
		{
			name: "Responses without /v1",
			text: `curl https://gw.example.com/openai/responses -H "Authorization: Bearer ` + pasteKeyB + `"`,
			want: PasteResult{Format: "curl", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: pastedProvider{Kind: "api", API: "responses", BaseURL: "https://gw.example.com/openai", Auth: "bearer", APIKey: pasteKeyB},
			}}},
		},
		{
			name: "models, -H run together",
			text: `curl "https://gw.example.com/anthropic/v1/models" -H"x-api-key: ` + pasteKeyA + `"`,
			want: PasteResult{Format: "curl", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: gateway("https://gw.example.com/anthropic", "api_key", pasteKeyA),
			}}},
		},
		{
			name: "messages without /v1, no key",
			text: `curl --url https://gw.example.com/api/messages -d @body.json`,
			want: PasteResult{Format: "curl", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: gateway("https://gw.example.com/api", "", ""), Notes: notes(pasteNote{Code: NoteNoKey}),
			}}},
		},
		{
			name: "another path",
			text: `curl "https://gw.example.com/proxy/run/?debug=1#x" -H "x-api-key: ` + pasteKeyA + `"`,
			want: PasteResult{Format: "curl", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Provider: gateway("https://gw.example.com/proxy/run", "api_key", pasteKeyA),
				Notes:    notes(pasteNote{Code: NoteCurlPath, Name: "/proxy/run/"}),
			}}},
		},
		{name: "the URL a variable", text: "# call it\ncurl $GATEWAY/v1/messages -H \"x-api-key: " + pasteKeyA + "\"",
			want: PasteResult{Format: "curl", Notes: notes(pasteNote{Code: NoteURLShell, Line: 2}), Drafts: []pasteDraft{}}},
		{name: "a user in the URL", text: "curl https://user:pw-example@gw.example.com/v1/messages",
			want: PasteResult{Format: "curl", Notes: notes(pasteNote{Code: NoteURLUser, Line: 1}), Drafts: []pasteDraft{}}},
		{name: "no URL", text: "curl -sS", want: PasteResult{Notes: notes(pasteNote{Code: NoteUnrecognized}), Drafts: []pasteDraft{}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { checkPaste(t, c.text, c.want) })
	}
}

func TestParsePasteCindy(t *testing.T) {
	cases := []struct {
		name, text string
		want       PasteResult
	}{
		{
			name: "one provider: its Messages endpoint, models as strings and objects, the other endpoint noted",
			text: `{"kind": "custom", "name": "Example AI", "auth": {"method": "apiKey", "apiKey": "` + pasteKeyA + `"},
				"endpoints": [
					{"protocol": "openai-responses", "baseUrl": "https://example.invalid/v1", "apiKey": "sk-example-codex"},
					{"protocol": "anthropic-messages", "baseUrl": "https://example.invalid/anthropic/v1", "headers": {"X-Tenant": "example"},
						"models": ["m1", {"id": "m2", "name": "M Two", "contextWindow": 1000000, "reasoningEfforts": ["low", "high", "turbo"],
							"reasoningDefaultEffort": "high"}, {"id": "m3", "reasoningEfforts": ["low"], "reasoningDefaultEffort": "max"}, "m1"]}
				]}`,
			want: PasteResult{Format: "cindy", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Label: "Example AI",
				Provider: pastedProvider{Kind: "launcher", Agent: "claude", API: "messages", DisplayName: "Example AI",
					BaseURL: "https://example.invalid/anthropic", APIKey: pasteKeyA, Model: "m1", Headers: "X-Tenant: example",
					Models: []proto.ProviderModel{{ID: "m1"}, {ID: "m2", Name: "M Two", ContextWindow: 1000000, Efforts: []string{"low", "high"},
						DefaultEffort: "high"}, {ID: "m3", Efforts: []string{"low"}}}},
				Notes: notes(pasteNote{Code: NoteCindyEndpoint, Name: "openai-responses"}),
			}}},
		},
		{
			name: "Responses only: a direct API, the provider's models",
			text: `{"name": "R", "auth": {"apiKey": "` + pasteKeyB + `"}, "models": ["r1"],
				"endpoints": [{"protocol": "openai-responses", "baseUrl": "https://example.invalid/v1/"}]}`,
			want: PasteResult{Format: "cindy", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Label:    "R",
				Provider: withModels(pastedProvider{Kind: "api", API: "responses", DisplayName: "R", BaseURL: "https://example.invalid/v1", Auth: "bearer", APIKey: pasteKeyB}, "r1"),
			}}},
		},
		{
			name: "Chat with headers, Google noted, no auth",
			text: `{"kind": "custom", "name": "C", "auth": {"method": "none"}, "endpoints": [
				{"protocol": "google-generative-ai", "baseUrl": "https://example.invalid/google"},
				{"protocol": "openai-chat", "baseUrl": "http://127.0.0.1:4000/v1", "headers": {"X-Tenant": "example", "X-Api-Key": "sk-example-h",
					"Content-Type": "application/json", "X-Count": 3}}]}`,
			want: PasteResult{Format: "cindy", Notes: []pasteNote{}, Drafts: []pasteDraft{{
				Label:          "C",
				Provider:       pastedProvider{Kind: "api", API: "chat", DisplayName: "C", BaseURL: "http://127.0.0.1:4000/v1", Headers: "X-Tenant: example"},
				SkippedHeaders: []skippedHeader{{Name: "Content-Type", Reason: "protocol"}, {Name: "X-Api-Key", Reason: "credential"}},
				Notes:          notes(pasteNote{Code: NoteCindyAuth, Name: "none"}, pasteNote{Code: NoteCindyEndpoint, Name: "google-generative-ai"}),
			}}},
		},
		{
			name: "a batch: Google only, presets, built-in keys, OAuth, a user in the address, a good one",
			text: `{"providers": [
				{"kind": "custom", "name": "G", "auth": {"method": "apiKey", "apiKey": "sk-example-g"},
					"endpoints": [{"protocol": "google-generative-ai", "baseUrl": "https://example.invalid/g"}]},
				{"kind": "preset", "preset": "openrouter", "apiKey": "sk-example-p"},
				{"kind": "builtin", "provider": "gemini", "apiKey": "sk-example-b"},
				{"kind": "custom", "name": "O", "auth": {"method": "oauth", "tokenUrl": "https://example.invalid/token"},
					"endpoints": [{"protocol": "anthropic-messages", "baseUrl": "https://example.invalid/o"}]},
				{"kind": "custom", "name": "U", "auth": {"apiKey": "sk-example-u"},
					"endpoints": [{"protocol": "anthropic-messages", "baseUrl": "https://user:pw-example@example.invalid/u"}]},
				{"kind": "custom", "name": "Good", "auth": {"apiKey": "` + pasteKeyA + `"},
					"endpoints": [{"protocol": "anthropic-messages", "baseUrl": "https://example.invalid/good", "apiKey": "` + pasteKeyB + `"}]}
			]}`,
			want: PasteResult{Format: "cindy", Notes: notes(pasteNote{Code: NoteCindyEndpoint, Name: "google-generative-ai"},
				pasteNote{Code: NoteCindyKind, Name: "preset"}, pasteNote{Code: NoteCindyKind, Name: "builtin"},
				pasteNote{Code: NoteCindyAuth, Name: "oauth"}, pasteNote{Code: NoteURLUser, Name: "U"}),
				Drafts: []pasteDraft{{Label: "Good", Provider: pastedProvider{Kind: "launcher", Agent: "claude", API: "messages", DisplayName: "Good",
					BaseURL: "https://example.invalid/good", APIKey: pasteKeyB}}}},
		},
		{name: "invalid JSON", text: `{"kind": "custom", "endpoints": [}`, want: PasteResult{Notes: notes(pasteNote{Code: NoteInvalidJSON}), Drafts: []pasteDraft{}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { checkPaste(t, c.text, c.want) })
	}
}

// More than pasteMost drafts: the first ones, and too_many; what comes after the one past them is not read.
func TestParsePasteTooMany(t *testing.T) {
	var b strings.Builder
	var providers []string
	for i := range PasteMost + 1 {
		fmt.Fprintf(&b, "alias a%d='ANTHROPIC_BASE_URL=https://gw%d.example.com claude'\n", i, i)
		providers = append(providers, fmt.Sprintf(`{"name": "p%d", "endpoints": [{"protocol": "openai-chat", "baseUrl": "https://p%d.example.com/v1"}]}`, i, i))
	}
	providers = append(providers, `{"kind": "preset"}`) // past the one past pasteMost drafts, not read: no cindy_kind
	for _, text := range []string{b.String(), `{"providers": [` + strings.Join(providers, ",") + `]}`} {
		res := ParsePaste(text)
		if len(res.Drafts) != PasteMost || res.Drafts[PasteMost-1].Provider.BaseURL == "" ||
			!reflect.DeepEqual(res.Notes, notes(pasteNote{Code: NoteTooMany})) {
			t.Fatalf("%d drafts, notes %+v", len(res.Drafts), res.Notes)
		}
	}
}

// A paste of the body's size stays a small answer: reading stops past pasteMost launches, and notes and the
// variables left out of a draft are capped.
func TestParsePasteIsBounded(t *testing.T) {
	const gw = "export ANTHROPIC_BASE_URL=https://gw.example.com\n"
	var cmds, opts, headers, aliases, vars strings.Builder
	cmds.WriteString(gw)
	vars.WriteString(gw)
	for i := range 3000 {
		fmt.Fprintf(&cmds, "V%d=1\n", i)
		fmt.Fprintf(&opts, " --o%d", i)
		fmt.Fprintf(&headers, " -H 'X-Key-%d: v'", i)
		fmt.Fprintf(&aliases, "alias a%d=x\n", i)
		if i < 400 {
			fmt.Fprintf(&vars, "export V%d=1\n", i)
		}
	}
	cmds.WriteString(strings.Repeat("claude\n", 3000) + "fi\n") // past pasteEnvMost variables nothing is read
	vars.WriteString("claude\n")
	for _, c := range []struct {
		name, text   string
		drafts       int
		top          []pasteNote // nil: any, pasteNotesMost at most
		skipped      int         // variables and headers each draft names as left out
		skippedFirst string
	}{
		{"variables past the bound", cmds.String(), 1, notes(pasteNote{Code: NoteTooMany}), PasteSkippedMost, "V143"},
		{"launches past the bound", gw + strings.Repeat("claude\n", PasteLaunchMost+1) + "fi\n", PasteMost, notes(pasteNote{Code: NoteTooMany}), 0, ""},
		{"curl options", "curl https://gw.example.com/v1/messages" + opts.String(), 1, []pasteNote{}, 0, ""},
		{"curl headers", "curl https://gw.example.com/v1/messages" + headers.String(), 1, []pasteNote{}, PasteSkippedMost, "X-Key-0"},
		{"aliases of something else", aliases.String(), 0, nil, 0, ""},
		{"notes, then too many", aliases.String() + "export ANTHROPIC_BASE_URL=https://gw.example.com\n" + strings.Repeat("claude\n", PasteMost+1),
			PasteMost, nil, 0, ""},
		{"variables", vars.String(), 1, []pasteNote{}, PasteSkippedMost, "V143"},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := ParsePaste(c.text)
			all := len(res.Notes)
			for _, d := range res.Drafts {
				all += len(d.Notes)
				skipped, first := len(d.SkippedEnv)+len(d.SkippedHeaders), ""
				if len(d.SkippedEnv) > 0 {
					first = d.SkippedEnv[0].Name // by name, after the 50 the env takes
				} else if len(d.SkippedHeaders) > 0 {
					first = d.SkippedHeaders[0].Name
				}
				if skipped != c.skipped || first != c.skippedFirst {
					t.Fatalf("%d named as left out, the first %q", skipped, first)
				}
			}
			tooMany := len(res.Drafts) == PasteMost && res.Notes[len(res.Notes)-1] != pasteNote{Code: NoteTooMany} // kept past the cap
			if tooMany || len(res.Drafts) != c.drafts || all > PasteNotesMost || c.top != nil && !reflect.DeepEqual(res.Notes, c.top) {
				t.Fatalf("%d drafts, %d notes, top %v", len(res.Drafts), all, res.Notes[:min(len(res.Notes), 3)])
			}
		})
	}
}

// Arguments are left out for an option named for a secret or a value shaped like one, not for words that only
// contain one (bypassPermissions, --fork-session).
func TestParsePasteArgs(t *testing.T) {
	for _, c := range []struct {
		args string
		kept []string
	}{
		{"--permission-mode bypassPermissions --fork-session --continue", []string{"--permission-mode", "bypassPermissions", "--fork-session", "--continue"}},
		{`--model opus[1m] --add-dir ~/work --allowedTools "Bash(git:*)" --append-system-prompt "Be brief"`,
			[]string{"--model", "opus[1m]", "--add-dir", "~/work", "--allowedTools", "Bash(git:*)", "--append-system-prompt", "Be brief"}},
		{"--dangerously-skip-permissions --verbose", []string{"--dangerously-skip-permissions", "--verbose"}},
		{"--api-key hidden", nil},
		{"--apiKey hidden", nil},
		{"--token=hidden", nil},
		{"--auth hidden", nil},
		{"--client-secret hidden", nil},
		{"--resume sk-ant-hidden", nil},
		{"--header 'Authorization: Bearer hidden'", nil},
		{`--settings '{"a":1}'`, nil},
		{"--settings={}", nil},
		{"--append=plain --x=a=b", nil}, // a value with an = (KEY=value) may set anything
		{"--append=plain", []string{"--append=plain"}},
	} {
		res := ParsePaste("export ANTHROPIC_BASE_URL=https://gw.example.com\nclaude " + c.args)
		d := res.Drafts[0]
		if !slices.Equal(d.Provider.Args, c.kept) || (c.kept == nil) != slices.Contains(d.Notes, pasteNote{Code: NoteArgsLeftOut}) {
			t.Errorf("%s: args %q, notes %v", c.args, d.Provider.Args, d.Notes)
		}
	}
}

// A draft meets only the stored providers that call its API at its address (a Codex launcher is no direct Responses
// API), and only their keys are opened, only for a draft with a key.
func TestMatchPasteByAPI(t *testing.T) {
	const base, v1 = "https://gw.example.com", "https://gw.example.com/v1"
	stored := []StoredLauncher{
		{KeySealed: "claude", ManagedLauncher: proto.ManagedLauncher{Name: "claude_gw", BaseURL: v1}}, // a Messages base: /v1 dropped
		{KeySealed: "omp", ManagedLauncher: proto.ManagedLauncher{Name: "omp_gw", Agent: "omp", BaseURL: base}},
		{KeySealed: "msg", ManagedLauncher: proto.ManagedLauncher{Name: "msg_api", Kind: "api", API: "messages", BaseURL: base}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "keyless", BaseURL: base}},
		{KeySealed: "codex", ManagedLauncher: proto.ManagedLauncher{Name: "codex_gw", Agent: "codex", API: "responses", BaseURL: v1}},
		{KeySealed: "resp", ManagedLauncher: proto.ManagedLauncher{Name: "resp_api", Kind: "api", API: "responses", BaseURL: v1}},
		{KeySealed: "chat", ManagedLauncher: proto.ManagedLauncher{Name: "chat_api", Kind: "api", API: "chat", BaseURL: v1}},
		{KeySealed: "far", ManagedLauncher: proto.ManagedLauncher{Name: "far", BaseURL: "https://far.example.com"}},
	}
	keys := map[string]string{"claude": pasteKeyA, "omp": pasteKeyB, "msg": pasteKeyA, "codex": pasteKeyB, "resp": pasteKeyB,
		"chat": pasteKeyA, "far": pasteKeyA}
	var opened []string
	open := func(sealed string) (string, error) {
		opened = append(opened, sealed)
		return keys[sealed], nil
	}
	drafts := []pasteDraft{
		{Provider: pastedProvider{Kind: "launcher", Agent: "claude", API: "messages", BaseURL: base, APIKey: pasteKeyA}},
		{Provider: pastedProvider{Kind: "api", API: "responses", BaseURL: v1, APIKey: pasteKeyB}},
		{Provider: pastedProvider{Kind: "api", API: "chat", BaseURL: v1, APIKey: pasteKeyA}},
		{Provider: pastedProvider{Kind: "api", API: "chat", BaseURL: v1}}, // no key: nothing opened for it
	}
	if err := MatchPaste(drafts, stored, open); err != nil {
		t.Fatal(err)
	}
	want := [][]PasteMatch{
		{{Name: "claude_gw", SameKey: true}, {Name: "msg_api", SameKey: true}, {Name: "omp_gw"}, {Name: "keyless"}},
		{{Name: "resp_api", SameKey: true}},
		{{Name: "chat_api", SameKey: true}},
		{{Name: "chat_api"}},
	}
	for i, d := range drafts {
		if !reflect.DeepEqual(d.Matches, want[i]) {
			t.Errorf("draft %d: %+v, want %+v", i, d.Matches, want[i])
		}
	}
	if want := []string{"claude", "omp", "msg", "resp", "chat"}; !slices.Equal(opened, want) {
		t.Fatalf("opened %v, want %v", opened, want)
	}
	failing := func(string) (string, error) { return "", errors.New("sealed with another key") }
	if err := MatchPaste(drafts[:1], stored, failing); err == nil {
		t.Fatal("a key that does not open matched")
	}
}
