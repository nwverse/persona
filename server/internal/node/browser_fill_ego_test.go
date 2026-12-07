package node

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// TestBrowserFillRealEgo runs a fill through the ego lite on this Mac, against a sign-in page served on loopback, in a
// task space of its own that it closes after. Opt-in (PERSONA_REAL_EGO_TEST=1): it opens a tab in the user's ego.
func TestBrowserFillRealEgo(t *testing.T) {
	if os.Getenv("PERSONA_REAL_EGO_TEST") != "1" || egoBin() == "" {
		t.Skip("PERSONA_REAL_EGO_TEST=1 and ego lite are needed")
	}
	page := `<!doctype html><title>Sign in test</title><form onsubmit="event.preventDefault()">
<input id="user" name="user" type="email"><input id="pw" name="pw" type="password">
<button type="button" id="show" onclick="pw.type = pw.type === 'password' ? 'text' : 'password'">Show</button>
<input id="otp" name="otp" type="text" inputmode="numeric"><input id="q" name="q" type="search"><button>Sign in</button></form>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(page))
	}))
	defer srv.Close()
	old := fillSiteOrigin
	fillSiteOrigin = func(s string) (string, error) { return s, nil }
	defer func() { fillSiteOrigin = old }()
	n := fillTestNode(t)
	session := "persona-real-ego-fill-test"
	defer func() {
		_, _, _ = callBrowser(t, map[string]any{"session": session, "script": `await task.finish({ keep: [] }); return 1;`})
	}()
	if _, _, err := callBrowser(t, map[string]any{"session": session, "script": `await page.goto(` + jsString(srv.URL+"/") + `); return 1;`}); err != nil {
		t.Fatal(err)
	}
	staged, err := stageFillForTest(t, n, fillTestUser, fillTestPassword, fillTestOTP)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"session": session, "screenshot": true, "script": `
const snap = await page.snapshot();
const ref = (name) => "@" + snap.match(new RegExp("ref=(\\d+), loc=css:input\\[name=\"" + name + "\"\\]"))[1];
await page.fill(ref("user"), {secret: "op://Personal/Example Login/username"});
await page.fill("#pw", {secret: "op://Personal/Example Login/password"});
await page.fill("#otp", {secret: "op://Personal/Example Login/one-time password", otp: true});
const refused = [];
try { await page.fill("#q", {secret: "op://Personal/Example Login/password"}); } catch (e) { refused.push(e.code); }
try { await page.evaluate(() => 1); } catch (e) { refused.push(e.code); }
await page.click("#show");
return { refused, snapshot: await page.snapshot() };`,
		"secrets": map[string]any{"ticket": staged.Ticket, "site": srv.URL, "items": fillItems()}})
	res, err := browserCall(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	out := string(res.Output)
	t.Logf("result: %s", out)
	noValues(t, "the result", out)
	var r map[string]any
	_ = json.Unmarshal(res.Output, &r)
	if r["secret_fills"] != float64(3) || r["secret_fields_cleared"] != float64(3) || res.Image == nil {
		t.Fatalf("result %s (image %v)", out, res.Image != nil)
	}
	if !strings.Contains(out, `"refused":["type","browser_secret_mode"]`) {
		t.Fatalf("refusals: %s", out)
	}
	_, after, err := callBrowser(t, map[string]any{"session": session,
		"script": `return await page.evaluate(() => [user.value, pw.value, otp.value].map((v) => v.length));`})
	if err != nil || after["value"] == nil {
		t.Fatal(after, err)
	}
	if lens, _ := json.Marshal(after["value"]); string(lens) != "[0,0,0]" {
		t.Fatalf("fields after the call: %s", lens)
	}
}
