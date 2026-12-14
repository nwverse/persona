package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/lark"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// Sentinels of what the fake extension hands out or is handed: none may show in a log line, an answer, an error or
// the saved settings.
const (
	sentinelBotTenant  = "synthetic-tenant-token-e2f1"
	sentinelBotUser    = "synthetic-user-token-0b7c"
	sentinelBotRefresh = "synthetic-refresh-token-a913"
	sentinelBotCode    = "synthetic-auth-code-33d0"
	testTokenProvider  = "example-tokens/feishu"
)

// fakeLarkTokens stands in for an installed lark_token_providers extension (botHub.tokenCalls).
type fakeLarkTokens struct {
	mu                     sync.Mutex
	tenant, user, endpoint int
	providers              []string
	err                    error
	userParams             []wire.LarkUserTokenParams
}

func (f *fakeLarkTokens) larkTenantToken(_ context.Context, provider, appID, domain string) (wire.LarkTenantTokenResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tenant++
	f.providers = append(f.providers, provider)
	if f.err != nil {
		return wire.LarkTenantTokenResult{}, f.err
	}
	return wire.LarkTenantTokenResult{AccessToken: sentinelBotTenant, ExpiresIn: 7200}, nil
}

func (f *fakeLarkTokens) larkUserToken(_ context.Context, provider string, p wire.LarkUserTokenParams) (wire.LarkUserTokenResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.user++
	f.userParams = append(f.userParams, p)
	if f.err != nil {
		return wire.LarkUserTokenResult{}, f.err
	}
	return wire.LarkUserTokenResult{AccessToken: sentinelBotUser, ExpiresIn: 7200, RefreshToken: sentinelBotRefresh}, nil
}

func (f *fakeLarkTokens) larkEndpoint(context.Context, string, string, string) (wire.LarkEndpointResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endpoint++
	if f.err != nil {
		return wire.LarkEndpointResult{}, f.err
	}
	return wire.LarkEndpointResult{}, errors.New("no long connection in tests")
}

func (f *fakeLarkTokens) counts() (tenant, user, endpoint int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tenant, f.user, f.endpoint
}

func (f *fakeLarkTokens) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// logLines keeps every log line of a manager.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// newTokenBotWorld is newBotWorld (the bot on with its app secret) with the provider calls faked and every log line
// kept.
func newTokenBotWorld(t *testing.T) (*botWorld, *fakeLarkTokens, *logLines) {
	t.Helper()
	needsLarkModule(t)
	h := newTestManager(t)
	logs := &logLines{}
	prev := h.opts.Logf
	h.opts.Logf = func(format string, args ...any) {
		logs.mu.Lock()
		logs.lines = append(logs.lines, fmt.Sprintf(format, args...))
		logs.mu.Unlock()
		prev(format, args...)
	}
	fake := &fakeLarkTokens{}
	h.bots.tokenCalls = fake
	st := newBotStore()
	h.store = st
	a := withAssistant(h)
	api := newFakeOpenAPI(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.startBots(ctx)
	mux := http.NewServeMux()
	h.botRoutes(mux)
	w := &botWorld{h: h, st: st, api: api, a: a, mux: mux, ctx: ctx}
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu",
		fmt.Sprintf(`{"enabled":true,"app_id":"cli_test","app_secret":"s3cret","domain":%q,"features":{"main":true}}`, api.srv.URL)); code != 200 {
		t.Fatalf("enable: %d %v", code, out)
	}
	w.botStarted(t)
	return w, fake, logs
}

// noSentinel fails the test when any of the fake extension's values shows in s.
func noSentinel(t *testing.T, where, s string) {
	t.Helper()
	for _, v := range []string{sentinelBotTenant, sentinelBotUser, sentinelBotRefresh, sentinelBotCode, "s3cret"} {
		if strings.Contains(s, v) {
			t.Fatalf("%s carries %q:\n%s", where, v, s)
		}
	}
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// Switching tries one tenant token through the extension and the bot's info with it; then the choice is saved, the
// kept secret deleted, and the bot runs on the extension's tokens: the secret exchange is never called again.
func TestBotSwitchesToTokensFromAnExtension(t *testing.T) {
	w, fake, logs := newTokenBotWorld(t)
	secretExchanges := w.api.count("/open-apis/auth/v3/tenant_access_token/internal")
	botInfos := w.api.count("/open-apis/bot/v3/info")

	code, out := w.do(t, "POST", "/api/v1/bots/feishu/token-source", `{"provider":"`+testTokenProvider+`"}`)
	if code != http.StatusOK {
		t.Fatalf("switch: %d %v", code, out)
	}
	if out["token_source"] != "extension" || out["token_provider"] != testTokenProvider || out["has_secret"] != false {
		t.Fatalf("view after the switch: %v", out)
	}
	// The status is the provider's last answer: the switch's test, or already the reconnected bot's first call (its
	// long connection fails in this world).
	status, _ := out["token_status"].(map[string]any)
	if status == nil || status["at"] == nil || (status["ok"] != true && status["call"] != botTokenCallEndpoint) {
		t.Fatalf("status after the switch: %v", out["token_status"])
	}
	set := w.settings()
	if set.SecretEnc != "" || set.TokenSource != botTokenSourceExtension || set.TokenProvider != testTokenProvider || set.AppID != "cli_test" {
		t.Fatalf("saved: %+v", set)
	}
	if strings.Contains(storedBotSettings(w), "secret_enc") {
		t.Fatalf("the stored settings still hold a secret: %s", storedBotSettings(w))
	}
	if w.api.count("/open-apis/bot/v3/info") <= botInfos {
		t.Fatal("the switch did not call bot info")
	}
	w.botStarted(t)
	eventually(t, 5*time.Second, "the restarted bot's token and endpoint from the extension", func() bool {
		tenant, _, endpoint := fake.counts()
		return tenant >= 2 && endpoint >= 1
	})
	if n := w.api.count("/open-apis/auth/v3/tenant_access_token/internal"); n != secretExchanges {
		t.Fatalf("the app secret was exchanged %d more times", n-secretExchanges)
	}
	fake.mu.Lock()
	for _, p := range fake.providers {
		if p != testTokenProvider {
			t.Fatalf("asked provider %q", p)
		}
	}
	fake.mu.Unlock()
	_, view := w.do(t, "GET", "/api/v1/bots/feishu", "")
	noSentinel(t, "the bot view", asJSON(view))
	noSentinel(t, "the saved settings", storedBotSettings(w))
	noSentinel(t, "the log", logs.all())
	w.st.mu.Lock()
	audit := asJSON(w.st.audit)
	w.st.mu.Unlock()
	if !strings.Contains(audit, testTokenProvider) {
		t.Fatalf("the switch was not recorded: %s", audit)
	}
	noSentinel(t, "the audit", audit)
}

// storedBotSettings is the bot's settings as stored.
func storedBotSettings(w *botWorld) string {
	w.st.mu.Lock()
	defer w.st.mu.Unlock()
	return string(w.st.vals[botSettingsKey])
}

// A failed try changes nothing: the secret stays, the bot keeps it, and the answer says why without any value.
func TestBotTokenSwitchFailureChangesNothing(t *testing.T) {
	w, fake, logs := newTokenBotWorld(t)
	fake.fail(errors.New("the provider refused this app"))
	before := w.settings()
	code, out := w.do(t, "POST", "/api/v1/bots/feishu/token-source", `{"provider":"`+testTokenProvider+`"}`)
	if code != http.StatusBadGateway || !strings.Contains(fmt.Sprint(out["error"]), "the provider refused this app") {
		t.Fatalf("switch: %d %v", code, out)
	}
	after := w.settings()
	if after.SecretEnc == "" || after.SecretEnc != before.SecretEnc || after.TokenSource != "" || after.TokenProvider != "" {
		t.Fatalf("a failed try changed the settings: %+v", after)
	}
	if code, out := w.do(t, "POST", "/api/v1/bots/feishu/token-source", `{}`); code != http.StatusBadRequest {
		t.Fatalf("no provider: %d %v", code, out)
	}
	noSentinel(t, "the answer", asJSON(out))
	noSentinel(t, "the log", logs.all())
}

// With tokens from an extension, its failure fails the bot's calls: nothing falls back to a secret, neither the one
// deleted nor one left in hub.json, and the status says what failed.
func TestBotTokensNeverFallBackToASecret(t *testing.T) {
	w, fake, logs := newTokenBotWorld(t)
	if code, out := w.do(t, "POST", "/api/v1/bots/feishu/token-source", `{"provider":"`+testTokenProvider+`"}`); code != 200 {
		t.Fatalf("switch: %d %v", code, out)
	}
	w.botStarted(t)
	w.h.cfg.Bots.Feishu = FeishuBotConfig{AppID: "cli_test", AppSecret: "s3cret", Domain: w.api.srv.URL}
	secretExchanges := w.api.count("/open-apis/auth/v3/tenant_access_token/internal")
	fake.fail(errors.New("provider unavailable"))
	w.h.restartBot()
	w.h.bots.mu.Lock()
	api := w.h.bots.api
	w.h.bots.mu.Unlock()
	if api == nil {
		t.Fatal("no client")
	}
	if _, err := api.BotInfo(t.Context()); err == nil || !strings.Contains(err.Error(), "provider unavailable") {
		t.Fatalf("bot info with a failing extension: %v", err)
	}
	if n := w.api.count("/open-apis/auth/v3/tenant_access_token/internal"); n != secretExchanges {
		t.Fatalf("fell back to the secret %d times", n-secretExchanges)
	}
	_, view := w.do(t, "GET", "/api/v1/bots/feishu", "")
	status, _ := view["token_status"].(map[string]any)
	if status == nil || status["ok"] != false || !strings.Contains(fmt.Sprint(status["error"]), "provider unavailable") {
		t.Fatalf("status: %v", view["token_status"])
	}
	noSentinel(t, "the log", logs.all())
}

// The user sync's primary app gets the extension's tokens, and a user token from a code or a refresh token goes
// through it with the grant's own fields.
func TestBotTokensServeTheUserSync(t *testing.T) {
	w, fake, _ := newTokenBotWorld(t)
	if w.h.botAppTokens(t.Context()) != nil {
		t.Fatal("a token source with the app secret")
	}
	if code, out := w.do(t, "POST", "/api/v1/bots/feishu/token-source", `{"provider":"`+testTokenProvider+`"}`); code != 200 {
		t.Fatalf("switch: %d %v", code, out)
	}
	host := larkSyncHost{h: w.h}
	if id, secret, _ := host.PrimaryApp(t.Context()); id != "cli_test" || secret != "" {
		t.Fatalf("primary app: %q %q", id, secret)
	}
	src := host.PrimaryTokens(t.Context())
	if src == nil {
		t.Fatal("no token source for the primary app")
	}
	ans, err := src.UserToken(t.Context(), larksyncwire.UserTokenGrant{GrantType: larksyncwire.GrantAuthorizationCode,
		Code: sentinelBotCode, RedirectURI: "https://hub.example/lark-oauth", CodeVerifier: "verifier"})
	if err != nil || ans.AccessToken != sentinelBotUser || ans.RefreshToken != sentinelBotRefresh {
		t.Fatalf("user token: %+v %v", ans, err)
	}
	fake.mu.Lock()
	p := fake.userParams[0]
	fake.mu.Unlock()
	if string(p.AppID) != "cli_test" || string(p.GrantType) != "authorization_code" || p.Code != sentinelBotCode || p.RedirectUri != "https://hub.example/lark-oauth" ||
		p.Domain != w.api.srv.URL {
		t.Fatalf("user token params: %+v", p)
	}
}

// Saving the same app keeps the extension; another app needs the source chosen again; an app secret switches back.
func TestBotTokensSettingsRules(t *testing.T) {
	w, _, _ := newTokenBotWorld(t)
	if code, out := w.do(t, "POST", "/api/v1/bots/feishu/token-source", `{"provider":"`+testTokenProvider+`"}`); code != 200 {
		t.Fatalf("switch: %d %v", code, out)
	}
	same := fmt.Sprintf(`{"app_id":"cli_test","domain":%q}`, w.api.srv.URL)
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", same); code != 200 || w.settings().TokenSource != botTokenSourceExtension {
		t.Fatalf("same app: %d %v %+v", code, out, w.settings())
	}
	other := fmt.Sprintf(`{"app_id":"cli_other","domain":%q}`, w.api.srv.URL)
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", other); code == 200 || w.settings().AppID != "cli_test" {
		t.Fatalf("another app without a secret: %d %v", code, out)
	}
	if p, ok := w.h.beginFeishuRegistration(t.Context(), ""); ok || p.Error == "" {
		t.Fatalf("registration with tokens from an extension: %+v %v", p, ok)
	}
	w.h.cfg.Lark.CLI = &lark.CLIConfig{Bin: "lark-cli-not-installed"}
	if profile, err := w.h.resolveLarkCLIProfile(t.Context()); err != nil || profile == managedLarkCLIProfile {
		t.Fatalf("lark-cli profile with tokens from an extension: %q %v", profile, err)
	}
	w.h.cfg.Lark.CLI = nil
	back := fmt.Sprintf(`{"app_id":"cli_test","app_secret":"n3w-secret","domain":%q}`, w.api.srv.URL)
	if code, out := w.do(t, "PUT", "/api/v1/bots/feishu", back); code != 200 {
		t.Fatalf("back to the secret: %d %v", code, out)
	}
	if set := w.settings(); set.TokenSource != "" || set.TokenProvider != "" || set.SecretEnc == "" {
		t.Fatalf("after entering a secret: %+v", set)
	}
	_, view := w.do(t, "GET", "/api/v1/bots/feishu", "")
	if view["token_source"] != "secret" || view["has_secret"] != true {
		t.Fatalf("view: %v", view)
	}
}

// hub.json may choose the extension too: its secret, if still there, is ignored and the page says so.
func TestBotTokensFromHubJSONIgnoreItsSecret(t *testing.T) {
	needsLarkModule(t)
	h := newTestManager(t)
	h.store = newBotStore()
	h.cfg.Bots.Feishu = FeishuBotConfig{AppID: "cli_cfg", AppSecret: "cfg-s3cret", TokenSource: "extension", TokenProvider: testTokenProvider}
	h.bots.mu.Lock()
	if err := h.loadBotsLocked(t.Context()); err != nil {
		t.Fatal(err)
	}
	id, secret, _, fromConfig, err := h.botCredentialsLocked()
	provider, ok := h.botTokenProviderLocked()
	h.bots.mu.Unlock()
	if id != "cli_cfg" || secret != "" || !fromConfig || err != nil || provider != testTokenProvider || !ok {
		t.Fatalf("credentials: %q %q %v %v; provider %q %v", id, secret, fromConfig, err, provider, ok)
	}
	v := h.botView(t.Context())
	if v.TokenSource != "extension" || !v.ConfigSecretIgnored || v.HasSecret {
		t.Fatalf("view: %+v", v.botTokenFields)
	}
	if strings.Contains(asJSON(v), "cfg-s3cret") {
		t.Fatal("the view carries hub.json's secret")
	}
}
