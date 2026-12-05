package assistant

import (
	"bytes"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestValidateMCPUIRef(t *testing.T) {
	for _, good := range []string{
		"ui://chart-server/views/roofline.html",
		"ui://demo.mcp/app/index?theme=dark",
	} {
		if err := ValidateMCPUIRef(good); err != nil {
			t.Errorf("ValidateMCPUIRef(%q) failed: %v", good, err)
		}
	}
	for _, bad := range []string{
		"",
		"https://example.com/app.html",
		"ui://user:pass@server/app.html",
		"ui://server/",
		"ui://server/../secret",
		"ui://server/%2e%2e/secret",
		"ui://server/app.html#frag",
		"ui://server/app\n.html",
		"ui://server/a\\b",
	} {
		if err := ValidateMCPUIRef(bad); err == nil {
			t.Errorf("ValidateMCPUIRef(%q) succeeded, want error", bad)
		}
	}
}

func TestValidateMCPUIResourceGuardrailsAndTiers(t *testing.T) {
	body := []byte("<!doctype html><html><body><div>Roofline</div></body></html>")

	// 1. Default unclassified context -> fail-closed sensitive -> Lane 2A even if Lane 2B flag is on.
	res, err := ValidateMCPUIResource(MCPUIResourceInput{
		URI:           "ui://calc/roofline.html",
		MIMEType:      "text/html; profile=mcp-app; charset=utf-8",
		Body:          body,
		Lane2BEnabled: true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Sensitivity != wire.ViewSensitivitySensitive || res.RecommendedTier != MCPUIExecutionTierLane2A {
		t.Fatalf("expected sensitive/lane_2a, got %+v", res)
	}

	// 2. Explicitly non-sensitive + Lane 2B enabled -> Lane 2B.
	res, err = ValidateMCPUIResource(MCPUIResourceInput{
		URI:                "ui://calc/roofline.html",
		MIMEType:           "text/html",
		Body:               body,
		Lane2BEnabled:      true,
		SensitivityContext: ViewSensitivityContext{ExplicitlyClassified: true, Channel: "chat"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Sensitivity != wire.ViewSensitivityNonSensitive || res.RecommendedTier != MCPUIExecutionTierLane2B {
		t.Fatalf("expected non_sensitive/lane_2b, got %+v", res)
	}

	// 3. Verified sandbox_origin -> Lane 2C.
	res, err = ValidateMCPUIResource(MCPUIResourceInput{
		URI:                   "ui://calc/roofline.html",
		MIMEType:              "text/html",
		Body:                  body,
		SandboxOriginVerified: true,
		SensitivityContext:    ViewSensitivityContext{ExplicitlyClassified: true, Channel: "chat"},
	})
	if err != nil || res.RecommendedTier != MCPUIExecutionTierLane2C {
		t.Fatalf("expected lane_2c, got res=%+v err=%v", res, err)
	}

	// 4. Native container client (Electron/iOS/Android/Harmony) -> Tier 1.
	res, err = ValidateMCPUIResource(MCPUIResourceInput{
		URI:                   "ui://calc/roofline.html",
		MIMEType:              "text/html",
		Body:                  body,
		NativeContainerClient: true,
	})
	if err != nil || res.RecommendedTier != MCPUIExecutionTierNative {
		t.Fatalf("expected tier_1, got res=%+v err=%v", res, err)
	}

	// 5. Reject oversized payload, forbidden MIME, meta refresh, <base>, and weak CSP.
	if _, err := ValidateMCPUIResource(MCPUIResourceInput{
		URI: "ui://calc/big.html", MIMEType: "text/html", Body: bytes.Repeat([]byte("a"), MCPUIResourceBytesDefault+1),
	}); err == nil {
		t.Fatal("expected oversized resource to be rejected")
	}
	if _, err := ValidateMCPUIResource(MCPUIResourceInput{
		URI: "ui://calc/app.js", MIMEType: "application/javascript", Body: []byte("alert(1)"),
	}); err == nil {
		t.Fatal("expected application/javascript MIME to be rejected")
	}
	if _, err := ValidateMCPUIResource(MCPUIResourceInput{
		URI: "ui://calc/redir.html", MIMEType: "text/html", Body: []byte(`<meta http-equiv="refresh" content="0;url=https://evil.example">`),
	}); err == nil {
		t.Fatal("expected meta refresh HTML to be rejected")
	}
	if _, err := ValidateMCPUIResource(MCPUIResourceInput{
		URI: "ui://calc/base.html", MIMEType: "text/html", Body: []byte(`<base href="https://evil.example/">`),
	}); err == nil {
		t.Fatal("expected <base> tag HTML to be rejected")
	}
	if _, err := ValidateMCPUIResource(MCPUIResourceInput{
		URI: "ui://calc/weak.html", MIMEType: "text/html", Body: body,
		DeclaredCSP: "default-src 'none'; script-src 'unsafe-eval'",
	}); err == nil {
		t.Fatal("expected unsafe-eval CSP to be rejected")
	}
	if _, err := ValidateMCPUIResource(MCPUIResourceInput{
		URI: "ui://calc/net.html", MIMEType: "text/html", Body: body,
		DeclaredCSP: "default-src 'none'; connect-src https://api.example.com",
	}); err == nil {
		t.Fatal("expected external connect-src in strict offline mode to be rejected")
	}
}
