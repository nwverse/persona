package assistant

import (
	"errors"
	"fmt"
	"mime"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// MCPUIResourceURIMost bounds the length of an MCP ui:// resource URI.
	MCPUIResourceURIMost = 2048
	// MCPUIResourceBytesDefault is the default body size cap for fetched MCP ui:// resources (512 KiB).
	MCPUIResourceBytesDefault = 512 << 10
	// MCPUIResourceBytesHardMax is the hard ceiling for any MCP ui:// resource body (1 MiB).
	MCPUIResourceBytesHardMax = 1 << 20

	// DefaultMCPUICSP is the strict fail-closed Content-Security-Policy applied to MCP ui:// documents
	// in zero-config single-domain mode.
	DefaultMCPUICSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'"
)

// MCPUIExecutionTier names the server-recommended execution tier/lane for an MCP ui:// resource.
type MCPUIExecutionTier string

const (
	MCPUIExecutionTierNative  MCPUIExecutionTier = "tier_1"
	MCPUIExecutionTierLane2A  MCPUIExecutionTier = "lane_2a"
	MCPUIExecutionTierLane2B  MCPUIExecutionTier = "lane_2b"
	MCPUIExecutionTierLane2C  MCPUIExecutionTier = "lane_2c"
)

var allowedMCPUIMIMETypes = map[string]bool{
	"text/html":     true,
	"image/svg+xml": true,
	"application/json": true,
	"text/plain":    true,
}

// MCPUIResourceInput is a fetched MCP ui:// resource submitted to server-side proxy validation.
type MCPUIResourceInput struct {
	URI                   string
	MIMEType              string
	Body                  []byte
	DeclaredCSP           string
	MaxBytes              int
	SensitivityContext    ViewSensitivityContext
	NativeContainerClient bool
	Lane2BEnabled         bool
	SandboxOriginVerified bool
}

// ValidatedMCPUIResource is the sanitized metadata and verdict returned by ValidateMCPUIResource.
type ValidatedMCPUIResource struct {
	URI             string
	MediaType       string
	CSP             string
	Sensitivity     string
	RecommendedTier MCPUIExecutionTier
	SizeBytes       int
}

// ValidateMCPUIRef strictly validates a SEP-1865 MCP ui:// resource URI.
func ValidateMCPUIRef(raw string) error {
	if raw == "" || utf8.RuneCountInString(raw) > MCPUIResourceURIMost {
		return fmt.Errorf("ui:// uri must be 1..%d characters", MCPUIResourceURIMost)
	}
	if strings.IndexFunc(raw, unicode.IsControl) >= 0 || strings.Contains(raw, "\\") {
		return errors.New("ui:// uri must not contain control characters or backslashes")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("ui:// uri invalid: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "ui") {
		return fmt.Errorf("ui:// uri must use the ui scheme, got %q", u.Scheme)
	}
	if u.User != nil {
		return errors.New("ui:// uri must not contain credentials")
	}
	if u.Host == "" {
		return errors.New("ui:// uri requires a server/authority host")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("ui:// uri must not contain a fragment")
	}
	if u.Path == "" || u.Path == "/" {
		return errors.New("ui:// uri requires a non-empty resource path")
	}
	// Reject raw and percent-encoded path traversal segments.
	rawPath := u.EscapedPath()
	for _, seg := range strings.Split(strings.TrimPrefix(rawPath, "/"), "/") {
		decoded, err := url.PathUnescape(seg)
		if err != nil || decoded == ".." || decoded == "." || strings.Contains(decoded, "/") || strings.Contains(decoded, "\\") {
			return errors.New("ui:// uri path must not traverse directories")
		}
	}
	return nil
}

// ValidateMCPUIResource applies size, MIME, CSP, static-markup, and sensitivity guardrails to an MCP ui:// payload.
func ValidateMCPUIResource(in MCPUIResourceInput) (*ValidatedMCPUIResource, error) {
	if err := ValidateMCPUIRef(in.URI); err != nil {
		return nil, err
	}
	limit := in.MaxBytes
	if limit <= 0 {
		limit = MCPUIResourceBytesDefault
	}
	if limit > MCPUIResourceBytesHardMax {
		limit = MCPUIResourceBytesHardMax
	}
	if len(in.Body) == 0 {
		return nil, errors.New("mcp ui resource body is empty")
	}
	if len(in.Body) > limit {
		return nil, fmt.Errorf("mcp ui resource size %d exceeds limit %d bytes", len(in.Body), limit)
	}

	mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(in.MIMEType))
	if err != nil {
		return nil, fmt.Errorf("mcp ui resource invalid mime type %q: %w", in.MIMEType, err)
	}
	mediaType = strings.ToLower(mediaType)
	if !allowedMCPUIMIMETypes[mediaType] {
		return nil, fmt.Errorf("mcp ui resource mime type %q is not allowlisted", mediaType)
	}
	if profile := strings.ToLower(params["profile"]); profile != "" && profile != "mcp-app" {
		return nil, fmt.Errorf("mcp ui resource unsupported mime profile %q", profile)
	}

	if mediaType == "text/html" {
		if err := checkMCPHTMLStaticSafety(in.Body); err != nil {
			return nil, err
		}
	}

	sensitivity := ClassifyViewSensitivity(in.SensitivityContext)

	csp := DefaultMCPUICSP
	if strings.TrimSpace(in.DeclaredCSP) != "" {
		if err := validateMCPUICSP(in.DeclaredCSP, sensitivity == wire.ViewSensitivitySensitive || !in.SandboxOriginVerified); err != nil {
			return nil, err
		}
		csp = strings.TrimSpace(in.DeclaredCSP)
	}

	tier := MCPUIExecutionTierLane2A
	switch {
	case in.NativeContainerClient:
		tier = MCPUIExecutionTierNative
	case in.SandboxOriginVerified:
		tier = MCPUIExecutionTierLane2C
	case sensitivity == wire.ViewSensitivityNonSensitive && in.Lane2BEnabled:
		tier = MCPUIExecutionTierLane2B
	default:
		tier = MCPUIExecutionTierLane2A
	}

	return &ValidatedMCPUIResource{
		URI:             in.URI,
		MediaType:       mediaType,
		CSP:             csp,
		Sensitivity:     sensitivity,
		RecommendedTier: tier,
		SizeBytes:       len(in.Body),
	}, nil
}

func checkMCPHTMLStaticSafety(body []byte) error {
	low := strings.ToLower(string(body))
	if strings.Contains(low, "http-equiv=\"refresh\"") || strings.Contains(low, "http-equiv='refresh'") || strings.Contains(low, "http-equiv=refresh") {
		return errors.New("mcp ui html must not include meta refresh redirects")
	}
	if strings.Contains(low, "<base ") || strings.Contains(low, "<base\t") || strings.Contains(low, "<base\n") {
		return errors.New("mcp ui html must not include a <base> tag")
	}
	return nil
}

func validateMCPUICSP(csp string, strictOffline bool) error {
	if strings.IndexFunc(csp, unicode.IsControl) >= 0 {
		return errors.New("mcp ui csp must not contain control characters")
	}
	low := strings.ToLower(csp)
	for _, bad := range []string{"unsafe-eval", "wasm-unsafe-eval"} {
		if strings.Contains(low, bad) {
			return fmt.Errorf("mcp ui csp forbids %q", bad)
		}
	}
	directives := map[string]string{}
	for _, part := range strings.Split(low, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		fields := strings.Fields(part)
		directives[fields[0]] = strings.Join(fields[1:], " ")
	}
	if _, ok := directives["default-src"]; !ok {
		return errors.New("mcp ui csp must declare default-src")
	}
	for _, d := range []string{"default-src", "script-src", "connect-src", "frame-ancestors"} {
		val := directives[d]
		for _, tok := range strings.Fields(val) {
			if tok == "*" || tok == "http:" || tok == "https:" {
				return fmt.Errorf("mcp ui csp directive %s forbids wildcard/scheme source %q", d, tok)
			}
			if strictOffline && (d == "connect-src" || d == "script-src" || d == "default-src") &&
				(strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") || strings.HasPrefix(tok, "ws://") || strings.HasPrefix(tok, "wss://")) {
				return fmt.Errorf("mcp ui csp directive %s forbids network origin %q in strict offline mode", d, tok)
			}
		}
	}
	return nil
}
