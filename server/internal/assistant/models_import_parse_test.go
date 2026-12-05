//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
)

// Fake keys and hosts only: nothing here is a real gateway, key or header.
const (
	pasteKeyA = "sk-example-paste-a"
	pasteKeyB = "sk-example-paste-b"
)

// Nothing of the text but the key comes back: each case's secret is in no part of the answer, and the answer says
// what was left out (the fragments).
func TestParsePasteLeavesSecretsOut(t *testing.T) {
	const gw = "export ANTHROPIC_BASE_URL=https://gw.example.com\nexport ANTHROPIC_AUTH_TOKEN=" + pasteKeyA + "\n"
	const curl = "curl https://gw.example.com/v1/messages -H 'x-api-key: " + pasteKeyA + "' "
	cindy := func(endpoint string) string {
		return `{"kind": "custom", "name": "Ex", "auth": {"apiKey": "` + pasteKeyA + `"}, "endpoints": [` + endpoint + `]}`
	}
	const s = "sk-example-hidden"
	cases := []struct {
		name, text string
		want       []string // fragments of the answer
	}{
		// A header with a line break, a backslash or a $ in its value is unsafe (with a Bearer one in it, a credential);
		// one whose name is no plain token is not even named.
		{"cindy header value with a line break", cindy(`{"protocol": "anthropic-messages", "baseUrl": "https://gw.example.com",
			"headers": {"X-Org": "a\nAuthorization: Bearer ` + s + `", "X-Note": "a\nX-Other: ` + s + `", "X-Team": "blue"}}`),
			[]string{`"headers":"X-Team: blue"`, `{"name":"X-Note","reason":"unsafe"}`, `{"name":"X-Org","reason":"credential"}`}},
		{"cindy header name with a line break", cindy(`{"protocol": "anthropic-messages", "baseUrl": "https://gw.example.com",
			"headers": {"X-Org: a\nAuthorization": "Bearer ` + s + `", "X Org": "` + s + `"}}`),
			[]string{`"notes":[{"code":"header_unreadable"}]`}},
		{"curl header names that are no token", curl + `-H 'X Api Key: ` + s + `' -H '$X-Org: a\nAuthorization: Bearer ` + s + `' -H 'x.api.key: ` + s + `'`,
			[]string{`{"code":"header_unreadable"}`}},
		// ANSI-C quoting ($'…') is not read at all (shellcmd fails closed on it since #17598): the command makes no draft.
		{"curl with ANSI-C quoting", curl + `-H $'X-Org: a\nAuthorization: Bearer ` + s + `'`,
			[]string{`"drafts":[]`, `"notes":[{"code":"unrecognized"}]`}},
		{"curl header over two lines", curl + "-H 'X-Org: a\nAuthorization: Bearer " + s + "' -H 'X-Note: a\nX-Other: " + s + "'",
			[]string{`{"name":"X-Org","reason":"credential"}`, `{"name":"X-Note","reason":"unsafe"}`}},
		{"a literal backslash-n or a $ in ANTHROPIC_CUSTOM_HEADERS", gw + `export ANTHROPIC_CUSTOM_HEADERS="X-Org: a\nX-Other: ` + s + `"` + "\n" +
			"claude\nexport ANTHROPIC_CUSTOM_HEADERS='X-Team: $" + s + "'\nclaude\n",
			[]string{`{"name":"X-Org","reason":"unsafe"}`, `{"name":"X-Team","reason":"unsafe"}`}},
		// --opt=value names only the option.
		{"curl --opt=value", curl + "--header=Authorization:Bearer-" + s + " --user=me:" + s + " --oauth2-bearer=" + s + " --data-urlencode=key=" + s,
			[]string{`{"code":"curl_option","name":"--header"}`, `{"code":"curl_option","name":"--user"}`,
				`{"code":"curl_option","name":"--oauth2-bearer"}`, `{"code":"curl_option","name":"--data-urlencode"}`}},
		// Header names that hold a secret's word, however they are written.
		{"credential header names", curl + "-H 'XApiKey: " + s + "' -H 'X-AccessToken: " + s + "' -H 'X-Authentication: " + s +
			"' -H 'Authorisation: Bearer " + s + "' -H 'X-Session: " + s + "'",
			[]string{`{"name":"XApiKey","reason":"credential"}`, `{"name":"X-AccessToken","reason":"credential"}`,
				`{"name":"X-Authentication","reason":"credential"}`, `{"name":"Authorisation","reason":"credential"}`,
				`{"name":"X-Session","reason":"credential"}`}},
		{"cindy camelCase header names", cindy(`{"protocol": "anthropic-messages", "baseUrl": "https://gw.example.com",
			"headers": {"accessToken": "` + s + `", "authToken": "` + s + `"}}`),
			[]string{`{"name":"accessToken","reason":"credential"}`, `{"name":"authToken","reason":"credential"}`}},
		// Arguments that may hold a secret or a setting's text: none kept.
		{"args with a setting's JSON", `alias kimi='ANTHROPIC_BASE_URL=https://gw.example.com claude --settings "{\"env\":{\"OTHER\":\"` + s + `\"}}"'`,
			[]string{`{"code":"args_left_out"}`}},
		{"args with a key", gw + "claude --api-key " + s + " --mcp-config '{\"headers\":{\"Authorization\":\"Bearer " + s + "\"}}'",
			[]string{`{"code":"args_left_out"}`}},
		{"args with =", gw + "claude --append=" + s, []string{`{"code":"args_left_out"}`}},
		{"args after a flag named like a key", gw + "claude --gateway-key " + s, []string{`{"code":"args_left_out"}`}},
		// An address with a query or fragment makes no draft; a proxy with one is left out.
		{"shell address with a query", "alias q='ANTHROPIC_BASE_URL=https://gw.example.com/?key=" + s + " claude'\n" +
			"export ANTHROPIC_BASE_URL='https://gw.example.com/#" + s + "'\nclaude\n",
			[]string{`{"code":"url_query","name":"q"}`, `{"code":"url_query","line":3}`}},
		{"settings address with a query", `{"env": {"ANTHROPIC_BASE_URL": "https://gw.example.com/?key=` + s + `"}}`,
			[]string{`"notes":[{"code":"url_query"}]`}},
		{"cindy address with a query", cindy(`{"protocol": "openai-chat", "baseUrl": "https://gw.example.com/v1?key=` + s + `#` + s + `"}`),
			[]string{`"drafts":[]`, `{"code":"url_query","name":"Ex"}`}},
		{"proxy with a query", gw + "export HTTPS_PROXY='http://proxy.example.com:8080/?token=" + s + "' HTTP_PROXY=http://plain.example.com:1\n",
			[]string{`{"name":"HTTPS_PROXY","reason":"credential"}`, `"auth":"bearer","api_key":"` + pasteKeyA + `"}`}},
		{"curl proxy with a query", curl + "-x 'http://proxy.example.com:1/?token=" + s + "'", []string{`{"code":"curl_option","name":"-x"}`}},
		// Variables named like secrets, beyond the import's words.
		{"variable names", gw + "export GITHUB_PAT=" + s + " OPENAIKEY=" + s + " ACCESSTOKEN=" + s + " RELAY_AUTH=" + s + " X_AUTHORIZATION=" + s +
			" DB_PASS=" + s + " JWT=" + s + " BEARER=" + s + " SESSIONID=" + s + " ANTHROPIC_APIKEY2=" + s + " MY_PWD=" + s +
			" CLAUDE_CODE_MAX_OUTPUT_TOKENS=64000\n",
			[]string{`"env":"CLAUDE_CODE_MAX_OUTPUT_TOKENS=64000"`, `{"name":"ACCESSTOKEN","reason":"credential"}`,
				`{"name":"ANTHROPIC_APIKEY2","reason":"credential"}`, `{"name":"BEARER","reason":"credential"}`,
				`{"name":"DB_PASS","reason":"credential"}`, `{"name":"GITHUB_PAT","reason":"credential"}`,
				`{"name":"JWT","reason":"credential"}`, `{"name":"MY_PWD","reason":"credential"}`,
				`{"name":"OPENAIKEY","reason":"credential"}`, `{"name":"RELAY_AUTH","reason":"credential"}`,
				`{"name":"SESSIONID","reason":"credential"}`, `{"name":"X_AUTHORIZATION","reason":"credential"}`}},
		// Values shaped like a secret, whatever they are named, and variables of headers.
		{"variable values", gw + "export OPENROUTER=" + s + " GH=ghp_" + s + " RELAY=\"Bearer " + s + "\" OTEL_EXPORTER_OTLP_HEADERS='x-honeycomb-team=" + s +
			"' NOTE=plain\n",
			[]string{`"env":"NOTE=plain"`, `{"name":"GH","reason":"credential"}`, `{"name":"OPENROUTER","reason":"credential"}`,
				`{"name":"OTEL_EXPORTER_OTLP_HEADERS","reason":"credential"}`, `{"name":"RELAY","reason":"credential"}`}},
		{"header names and values", gw + "export ANTHROPIC_CUSTOM_HEADERS='X-Pwd: v" + s + "\nX-Hmac: v" + s + "\nX-Sig: v" + s + "\nX-Access: v" + s +
			"\nX-Sid: v" + s + "\nX-Otp: v" + s + "\nX-Api: v" + s + "\nX-Org: bearer " + s + "\nX-Ref: " + s + "\nX-Org-Id: org-1\nX-Title: My App'\n",
			[]string{`"headers":"X-Org-Id: org-1\nX-Title: My App"`, `{"name":"X-Pwd","reason":"credential"}`, `{"name":"X-Hmac","reason":"credential"}`,
				`{"name":"X-Sig","reason":"credential"}`, `{"name":"X-Access","reason":"credential"}`, `{"name":"X-Sid","reason":"credential"}`,
				`{"name":"X-Otp","reason":"credential"}`, `{"name":"X-Api","reason":"credential"}`, `{"name":"X-Org","reason":"credential"}`,
				`{"name":"X-Ref","reason":"credential"}`}},
		// A key with a line break in it is no key.
		{"a key running on", "curl https://gw.example.com/v1/messages -H 'x-api-key: " + pasteKeyB + "\nAuthorization: Bearer " + s + "'",
			[]string{`{"code":"no_key"}`}},
		// cindy names what it defines only.
		{"cindy values it does not define", `{"providers": [{"kind": "` + s + `"}, {"kind": "custom", "endpoints": [{"protocol": "` + s +
			`", "baseUrl": "https://a.example.com"}]}, {"kind": "custom", "endpoints": [{"protocol": "anthropic-messages",
			"baseUrl": "https://b.example.com"}, {"protocol": "` + s + `"}]}]}`,
			[]string{`"notes":[{"code":"cindy_kind"},{"code":"cindy_endpoint"}]`, `"notes":[{"code":"no_key"},{"code":"cindy_endpoint"}]`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, _ := json.Marshal(models.ParsePaste(c.text))
			if strings.Contains(string(b), s) {
				t.Fatalf("the answer carries the secret: %s", b)
			}
			for _, w := range c.want {
				if !strings.Contains(string(b), w) {
					t.Fatalf("no %s in %s", w, b)
				}
			}
		})
	}
}

func TestNameWords(t *testing.T) {
	for name, want := range map[string][]string{
		"XApiKey": {"X", "API", "KEY"}, "bypassPermissions": {"BYPASS", "PERMISSIONS"}, "X-Org-Id": {"X", "ORG", "ID"},
		"HTTPReferer": {"HTTP", "REFERER"}, "sha256Sig": {"SHA256", "SIG"}, "x.api key": {"X", "API", "KEY"}, "--": nil,
	} {
		if got := models.NameWords(name); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// Aliases are read however many there are (up to pasteLaunchMost): sixty on one gateway and key that differ only in
// the model are one draft with sixty models, and exports below them still count.
func TestParsePasteManyAliases(t *testing.T) {
	var b strings.Builder
	for i := range 60 {
		fmt.Fprintf(&b, "alias m%d='ANTHROPIC_MODEL=model-%d claude'\n", i, i)
	}
	b.WriteString("export ANTHROPIC_BASE_URL=https://gw.example.com ANTHROPIC_AUTH_TOKEN=" + pasteKeyA + "\n")
	res := models.ParsePaste(b.String())
	if len(res.Drafts) != 1 || len(res.Drafts[0].Provider.Models) != 60 || res.Drafts[0].Provider.APIKey != pasteKeyA || len(res.Notes) != 0 {
		t.Fatalf("%d drafts, notes %v", len(res.Drafts), res.Notes)
	}
}

func pasteRequest(s *Service, body string) *httptest.ResponseRecorder {
	return request(s, "POST", "/api/v1/launchers/import/parse", body)
}

func TestParsePasteRouteRefuses(t *testing.T) {
	s, _, _ := modelService(t)
	missing := pasteRequest(s, `{}`)
	for _, c := range []struct {
		body string
		code int
	}{
		{`{}`, 400},
		{`{"text": " \n\t "}`, 400},
		{`{"text": 5}`, 400},
		{`{"text": "` + strings.Repeat("x", 300<<10) + `"}`, 413},
	} {
		r := pasteRequest(s, c.body)
		// A refused text says what is missing, the same way each time, never what the decoder read.
		if r.Code != c.code || c.code == 400 && r.Body.String() != missing.Body.String() {
			t.Fatalf("%.40s: %d %s", c.body, r.Code, r.Body.String())
		}
	}
	if r := pasteRequest(s, `{"text": "hello"}`); r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"format":"","drafts":[],"notes":[{"code":"unrecognized"}]}` {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
}

// Matches: every stored provider on the draft's base URL (stored with a /v1 or not), the ones with its key first; a
// key that is a reference never matches. A shell alias's suggested name avoids every name Persona lists.
func TestParsePasteRouteMatchesAndNames(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	seal := func(key string) string {
		sealed, err := s.models().SealKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return sealed
	}
	ref := extension.SealedReference("op://vault/item/key")
	stored := []models.StoredLauncher{
		{KeySealed: seal(pasteKeyB), ManagedLauncher: proto.ManagedLauncher{Name: "other_key", BaseURL: "https://gw.example.com", Model: "x"}},
		{KeySealed: seal(ref), ManagedLauncher: proto.ManagedLauncher{Name: "by_ref", BaseURL: "https://gw.example.com", Model: "x"}},
		{KeySealed: seal(pasteKeyA), DisplayName: "Team gateway", ManagedLauncher: proto.ManagedLauncher{Name: "kimi", BaseURL: "https://gw.example.com/v1", Model: "x"}},
		{KeySealed: seal(pasteKeyA), ManagedLauncher: proto.ManagedLauncher{Name: "elsewhere", BaseURL: "https://other.example.com", Model: "x"}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "keyless", BaseURL: "https://gw.example.com", Model: "x"}},
	}
	if err := s.models().PutSetting(ctx, models.LaunchersManagedKey, stored); err != nil {
		t.Fatal(err)
	}
	text := "alias kimi='ANTHROPIC_BASE_URL=https://gw.example.com ANTHROPIC_AUTH_TOKEN=" + pasteKeyA + " claude'\n" +
		"alias kimi_2='ANTHROPIC_BASE_URL=https://gw.example.com claude'\n"
	cindy := `{"name": "R", "auth": {"apiKey": "` + strings.ReplaceAll(ref, "\x00", `\u0000`) + `"},
		"endpoints": [{"protocol": "anthropic-messages", "baseUrl": "https://gw.example.com"}]}`
	for _, c := range []struct {
		text  string
		names []string
		want  [][]models.PasteMatch
	}{
		{text, []string{"kimi-2", "kimi_2"}, [][]models.PasteMatch{
			{{Name: "kimi", DisplayName: "Team gateway", SameKey: true}, {Name: "other_key"}, {Name: "by_ref"}, {Name: "keyless"}},
			{{Name: "other_key"}, {Name: "by_ref"}, {Name: "kimi", DisplayName: "Team gateway"}, {Name: "keyless"}},
		}},
		{cindy, []string{""}, [][]models.PasteMatch{{{Name: "other_key"}, {Name: "by_ref"}, {Name: "kimi", DisplayName: "Team gateway"}, {Name: "keyless"}}}},
	} {
		body, _ := json.Marshal(map[string]string{"text": c.text})
		r := pasteRequest(s, string(body))
		var out models.PasteResult
		if err := json.Unmarshal(r.Body.Bytes(), &out); r.Code != 200 || err != nil || len(out.Drafts) != len(c.want) {
			t.Fatalf("%d %s", r.Code, r.Body.String())
		}
		for i, d := range out.Drafts {
			if d.Provider.Name != c.names[i] || !reflect.DeepEqual(d.Matches, c.want[i]) {
				t.Fatalf("draft %d: %q %+v", i, d.Provider.Name, d.Matches)
			}
		}
		if strings.Contains(r.Body.String(), pasteKeyB) || strings.Contains(r.Body.String(), "op://") && !strings.Contains(c.text, "op://") {
			t.Fatalf("a stored key left the manager: %s", r.Body.String())
		}
	}
}

// The answer carries the pasted key and no other secret of the text: not a credential variable, header, a proxy's or
// address's password, or curl's -u.
func TestParsePasteRouteKeepsSecrets(t *testing.T) {
	s, _, _ := modelService(t)
	const secret = "pw-example-secret"
	for _, text := range []string{
		"alias s='ANTHROPIC_BASE_URL=https://gw.example.com ANTHROPIC_AUTH_TOKEN=" + pasteKeyA + " AWS_SECRET_ACCESS_KEY=" + secret +
			" HTTPS_PROXY=http://u:" + secret + "@proxy.example.com:1 ANTHROPIC_CUSTOM_HEADERS=\"X-Org-Token: " + secret + "\" claude'\n" +
			"alias t='ANTHROPIC_BASE_URL=https://u:" + secret + "@gw.example.com claude'\n",
		`{"env": {"ANTHROPIC_BASE_URL": "https://gw.example.com", "ANTHROPIC_API_KEY": "` + pasteKeyA + `", "MY_PASSWORD": "` + secret + `",
			"ANTHROPIC_CUSTOM_HEADERS": "Authorization: Bearer ` + secret + `"}}`,
		"curl https://gw.example.com/v1/messages -H 'x-api-key: " + pasteKeyA + "' -H 'X-Session-Cookie: " + secret + "' -u u:" + secret +
			" -x http://u:" + secret + "@proxy.example.com:1 -H 'Authorization: Bearer " + secret + "'",
		"curl https://u:" + secret + "@gw.example.com/v1/messages",
		`{"providers": [{"name": "A", "auth": {"apiKey": "` + pasteKeyA + `"}, "endpoints": [{"protocol": "anthropic-messages",
			"baseUrl": "https://gw.example.com", "headers": {"X-Auth-Token": "` + secret + `"}}]},
			{"name": "B", "endpoints": [{"protocol": "anthropic-messages", "baseUrl": "https://u:` + secret + `@gw.example.com"}]}]}`,
	} {
		body, _ := json.Marshal(map[string]string{"text": text})
		r := pasteRequest(s, string(body))
		if r.Code != 200 || strings.Contains(r.Body.String(), secret) {
			t.Fatalf("%d %s", r.Code, r.Body.String())
		}
		if strings.Contains(text, pasteKeyA) && !strings.Contains(r.Body.String(), pasteKeyA) {
			t.Fatalf("the pasted key is not in the answer: %s", r.Body.String())
		}
	}
}

// alias on the import reads only that alias of the machine: one it does not have previews nothing and imports nothing.
func TestLauncherImportOneAlias(t *testing.T) {
	s, mux := importTestHub(t, importAliases, nil)
	get := func(alias string) []models.ImportedProvider {
		t.Helper()
		r := httptest.NewRecorder()
		mux.ServeHTTP(r, httptest.NewRequest("GET", "/api/v1/launchers/import?machine=m1&alias="+alias, nil))
		var out struct {
			Providers []models.ImportedProvider `json:"providers"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &out); r.Code != 200 || err != nil || out.Providers == nil {
			t.Fatalf("%d %s", r.Code, r.Body.String())
		}
		return out.Providers
	}
	if got := get("gcc2"); len(got) != 1 || !reflect.DeepEqual(got[0].Aliases, []string{"gcc2"}) || got[0].Variants != nil {
		t.Fatalf("%+v", got)
	}
	if got := get("nope"); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	if got := get(""); len(got) != 2 {
		t.Fatalf("without alias: %+v", got)
	}
	if r := importRequest(mux, "POST", `{"machine":"m1","alias":"kcc","providers":["gcc"]}`); r.Code != 400 {
		t.Fatalf("an alias not asked for imported: %d %s", r.Code, r.Body.String())
	}
	r := importRequest(mux, "POST", `{"machine":"m1","alias":"gcc2","providers":["gcc2"]}`)
	if r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"created":["gcc2"],"updated":[],"hidden":[],"kept":[]}` {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	if list := s.models().StoredLaunchers(context.Background()); len(list) != 1 || len(list[0].Models) != 1 || list[0].Models[0].ID != "glm-air" {
		t.Fatalf("%+v", list)
	}
}

func TestParsePasteShellEnvironmentReset(t *testing.T) {
	for _, launch := range []string{
		"env -i ANTHROPIC_BASE_URL=https://explicit.example.com claude",
		"alias clean='env --ignore-environment ANTHROPIC_BASE_URL=https://explicit.example.com claude'",
		"alias clean='export ANTHROPIC_MODEL=old; env - ANTHROPIC_BASE_URL=https://explicit.example.com claude'",
	} {
		got := models.ParsePaste("export ANTHROPIC_BASE_URL=https://old.example.com ANTHROPIC_API_KEY=" + pasteKeyA + " ANTHROPIC_MODEL=old\n" + launch)
		if len(got.Drafts) != 1 {
			t.Fatalf("%s: got %d drafts", launch, len(got.Drafts))
		}
		p := got.Drafts[0].Provider
		if p.BaseURL != "https://explicit.example.com" || p.APIKey != "" || p.Model != "" {
			t.Errorf("%s: incorrect provider after environment reset", launch)
		}
	}
}
