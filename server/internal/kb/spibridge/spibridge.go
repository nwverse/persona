// Package spibridge implements the opt-in, domain-neutral, fail-closed local
// Unix-socket and loopback HTTP runtime bridge (kb-spi/v1) for kbwire.BlobCodec
// and kbwire.ContextBackend.
//
//persona:layer application
package spibridge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/localpath"
)

const (
	// ProtocolVersion identifies the JSON-over-HTTP wire contract spoken by this bridge.
	ProtocolVersion = "kb-spi/v1"

	// DefaultTimeout is applied when timeout_ms is omitted or zero.
	DefaultTimeout = 5 * time.Second
	// MaxTimeout is the hard upper bound for timeout_ms.
	MaxTimeout = 30 * time.Second

	// DefaultTimeoutMS and MaxTimeoutMS mirror the duration bounds in milliseconds.
	DefaultTimeoutMS = 5000
	MaxTimeoutMS     = 30000

	// MaxBlobPayloadBytes caps raw plaintext/ciphertext input and decoded output for BlobCodec calls.
	// Base64 expansion is ~4/3 plus JSON envelope overhead, so MaxBlobHTTPBodyBytes is bounded accordingly.
	MaxBlobPayloadBytes  = 32 << 20 // 32 MiB
	MaxBlobHTTPBodyBytes = 48 << 20 // 48 MiB (covers 32 MiB base64 + JSON framing)

	// MaxContextRequestBytes and MaxContextResponseBytes cap ContextBackend HTTP payloads.
	MaxContextRequestBytes  = 4 << 20 // 4 MiB
	MaxContextResponseBytes = 4 << 20 // 4 MiB

	// MaxTokenFileBytes bounds the size of token_file reads.
	MaxTokenFileBytes = 64 << 10 // 64 KiB
)

// ValidateConfig checks a kb.spi configuration block without performing network I/O.
// When an endpoint block is present, its endpoint URL, timeout_ms, and optional token_file
// path syntax are validated fail-closed. An explicitly present but empty kb.spi block is
// rejected so misconfigured blocks never silently fall back to plaintext.
func ValidateConfig(cfg *kbwire.SPIConfig) error {
	if cfg == nil {
		return nil
	}
	if cfg.IsZero() {
		return errors.New("kb.spi: at least one of blob_codec or context_backend must be configured")
	}
	if cfg.BlobCodec != nil {
		if _, err := parseEndpointConfig("kb.spi.blob_codec", *cfg.BlobCodec); err != nil {
			return err
		}
	}
	if cfg.ContextBackend != nil {
		if _, err := parseEndpointConfig("kb.spi.context_backend", *cfg.ContextBackend); err != nil {
			return err
		}
	}
	return nil
}

// DecodeConfig strictly decodes a raw JSON kb.spi object with DisallowUnknownFields and validates it.
// An omitted or JSON null kb.spi value returns (nil, nil); an empty object or misspelled key fails closed.
func DecodeConfig(raw json.RawMessage) (*kbwire.SPIConfig, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var cfg kbwire.SPIConfig
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("kb.spi: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("kb.spi: trailing data after JSON object")
	}
	if err := ValidateConfig(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

type parsedEndpoint struct {
	isUnix    bool
	unixPath  string
	baseURL   string
	tokenFile string
	timeout   time.Duration
}

func parseEndpointConfig(field string, cfg kbwire.SPIEndpointConfig) (parsedEndpoint, error) {
	if cfg.TimeoutMS < 0 || cfg.TimeoutMS > MaxTimeoutMS {
		return parsedEndpoint{}, fmt.Errorf("%s.timeout_ms must be between 0 and %d", field, MaxTimeoutMS)
	}
	timeout := DefaultTimeout
	if cfg.TimeoutMS > 0 {
		timeout = time.Duration(cfg.TimeoutMS) * time.Millisecond
	}

	if hasControlChar(cfg.Endpoint) {
		return parsedEndpoint{}, fmt.Errorf("%s.endpoint contains control characters", field)
	}
	rawEndpoint := strings.TrimSpace(cfg.Endpoint)
	if rawEndpoint == "" {
		return parsedEndpoint{}, fmt.Errorf("%s.endpoint is required", field)
	}

	if hasControlChar(cfg.TokenFile) {
		return parsedEndpoint{}, fmt.Errorf("%s.token_file contains control characters", field)
	}
	tokenFile := strings.TrimSpace(cfg.TokenFile)
	if tokenFile != "" {
		if err := validateLocalPath(field+".token_file", tokenFile); err != nil {
			return parsedEndpoint{}, err
		}
	}

	if strings.HasPrefix(rawEndpoint, "unix://") {
		sockPath, err := parseUnixEndpoint(field, rawEndpoint)
		if err != nil {
			return parsedEndpoint{}, err
		}
		return parsedEndpoint{
			isUnix:    true,
			unixPath:  sockPath,
			baseURL:   "http://unix",
			tokenFile: tokenFile,
			timeout:   timeout,
		}, nil
	}

	baseURL, err := parseLoopbackHTTPEndpoint(field, rawEndpoint)
	if err != nil {
		return parsedEndpoint{}, err
	}
	return parsedEndpoint{
		baseURL:   baseURL,
		tokenFile: tokenFile,
		timeout:   timeout,
	}, nil
}

func parseUnixEndpoint(field, raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%s.endpoint: invalid unix URL: %w", field, err)
	}
	if u.Scheme != "unix" {
		return "", fmt.Errorf("%s.endpoint: unsupported scheme %q", field, u.Scheme)
	}
	if u.User != nil {
		return "", fmt.Errorf("%s.endpoint: userinfo is not allowed", field)
	}
	if u.Host != "" {
		return "", fmt.Errorf("%s.endpoint: unix socket URL must use absolute path unix:///path", field)
	}
	if u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "?#") {
		return "", fmt.Errorf("%s.endpoint: query and fragment are not allowed on unix socket endpoints", field)
	}
	if u.Opaque != "" {
		return "", fmt.Errorf("%s.endpoint: unix socket URL must use absolute path unix:///path", field)
	}
	sockPath := u.Path
	if err := validateLocalPath(field+".endpoint", sockPath); err != nil {
		return "", err
	}
	return sockPath, nil
}

func parseLoopbackHTTPEndpoint(field, raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%s.endpoint: invalid URL: %w", field, err)
	}
	if u.Scheme != "http" {
		return "", fmt.Errorf("%s.endpoint: only unix:// and loopback http:// endpoints are allowed (got scheme %q)", field, u.Scheme)
	}
	if u.User != nil {
		return "", fmt.Errorf("%s.endpoint: userinfo is not allowed", field)
	}
	if u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "?#") {
		return "", fmt.Errorf("%s.endpoint: query and fragment are not allowed", field)
	}
	if u.Path != "" && u.Path != "/" {
		return "", fmt.Errorf("%s.endpoint: endpoint must not include a base path", field)
	}
	if u.Host == "" {
		return "", fmt.Errorf("%s.endpoint: host and port are required", field)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		return "", fmt.Errorf("%s.endpoint: explicit host:port is required: %w", field, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("%s.endpoint: invalid port %q", field, portStr)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !isStrictLoopback(addr) {
		return "", fmt.Errorf("%s.endpoint: host must be literal 127.0.0.1 or ::1 (got %q)", field, host)
	}
	return "http://" + net.JoinHostPort(addr.String(), portStr), nil
}

func isStrictLoopback(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	if addr.Is4() {
		return addr == netip.AddrFrom4([4]byte{127, 0, 0, 1})
	}
	if addr.Is6() && !addr.Is4In6() {
		return addr == netip.IPv6Loopback()
	}
	return false
}

func validateLocalPath(field, p string) error {
	if p == "" {
		return fmt.Errorf("%s is empty", field)
	}
	if hasControlChar(p) {
		return fmt.Errorf("%s contains control characters", field)
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("%s must be an absolute path", field)
	}
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return fmt.Errorf("%s must not contain path traversal segments", field)
		}
	}
	if clean := filepath.Clean(p); clean == "/" || clean == "." {
		return fmt.Errorf("%s must point to a file or socket", field)
	}
	return nil
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func readTokenFile(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	f, err := localpath.OpenNoBlock(path)
	if err != nil {
		return "", fmt.Errorf("read token_file: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat token_file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("token_file must be a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxTokenFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("read token_file: %w", err)
	}
	if len(raw) > MaxTokenFileBytes {
		return "", fmt.Errorf("token_file exceeds %d bytes", MaxTokenFileBytes)
	}
	token := strings.TrimRight(string(raw), "\r\n")
	token = strings.TrimSpace(token)
	if token == "" {
		return "", errors.New("token_file is empty")
	}
	if hasControlChar(token) {
		return "", errors.New("token_file contains control characters")
	}
	return token, nil
}

// httpBridge is the shared fail-closed local HTTP transport for BlobCodec and ContextBackend clients.
type httpBridge struct {
	ep     parsedEndpoint
	client *http.Client
}

func newHTTPBridge(field string, cfg kbwire.SPIEndpointConfig) (*httpBridge, error) {
	ep, err := parseEndpointConfig(field, cfg)
	if err != nil {
		return nil, err
	}
	// Fail closed on construction if token_file is configured and unreadable or invalid.
	if ep.tokenFile != "" {
		if _, err := readTokenFile(ep.tokenFile); err != nil {
			return nil, fmt.Errorf("%s: %w", field, err)
		}
	}
	dialer := &net.Dialer{Timeout: ep.timeout}
	transport := &http.Transport{
		Proxy:                 nil, // never route local SPI traffic through HTTP_PROXY
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: ep.timeout,
	}
	if ep.isUnix {
		sockPath := ep.unixPath
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", sockPath)
		}
	} else {
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, splitErr := net.SplitHostPort(addr)
			if splitErr != nil {
				return nil, fmt.Errorf("kb-spi: invalid dial address %q", addr)
			}
			parsed, parseErr := netip.ParseAddr(host)
			if parseErr != nil || !isStrictLoopback(parsed) {
				return nil, fmt.Errorf("kb-spi: refusing non-loopback dial target %q", host)
			}
			return dialer.DialContext(ctx, network, addr)
		}
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   ep.timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("kb-spi: HTTP redirects are forbidden")
		},
	}
	return &httpBridge{ep: ep, client: client}, nil
}

func (b *httpBridge) postJSON(ctx context.Context, path string, reqPayload any, maxReqBytes, maxRespBytes int64, allowNoContent bool, respOut any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	body, err := json.Marshal(reqPayload)
	if err != nil {
		return fmt.Errorf("kb-spi %s: encode request: %w", path, err)
	}
	if int64(len(body)) > maxReqBytes {
		return fmt.Errorf("kb-spi %s: request payload %d bytes exceeds limit %d", path, len(body), maxReqBytes)
	}

	var token string
	if b.ep.tokenFile != "" {
		token, err = readTokenFile(b.ep.tokenFile)
		if err != nil {
			return fmt.Errorf("kb-spi %s: %w", path, err)
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, b.ep.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, b.ep.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("kb-spi %s: build request: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Persona-KB-SPI-Version", ProtocolVersion)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("kb-spi %s: request failed: %w", path, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes+1))
	if err != nil {
		return fmt.Errorf("kb-spi %s: read response: %w", path, err)
	}
	if int64(len(respBody)) > maxRespBytes {
		return fmt.Errorf("kb-spi %s: response body exceeds limit %d bytes", path, maxRespBytes)
	}

	if resp.StatusCode == http.StatusNoContent && allowNoContent {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("kb-spi %s: unexpected HTTP status %d", path, resp.StatusCode)
	}
	if respOut == nil {
		return nil
	}
	if len(bytes.TrimSpace(respBody)) == 0 {
		return fmt.Errorf("kb-spi %s: empty response body", path)
	}
	dec := json.NewDecoder(bytes.NewReader(respBody))
	if err := dec.Decode(respOut); err != nil {
		return fmt.Errorf("kb-spi %s: decode response: %w", path, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fmt.Errorf("kb-spi %s: trailing data in JSON response", path)
	}
	return nil
}

// Close closes idle local HTTP connections held by the bridge.
func (b *httpBridge) close() {
	if b != nil && b.client != nil {
		b.client.CloseIdleConnections()
	}
}

// Close releases idle transport connections held by the BlobCodec client.
func (c *BlobCodecClient) Close() {
	if c != nil {
		c.bridge.close()
	}
}

// Close releases idle transport connections held by the ContextBackend client.
func (c *ContextBackendClient) Close() {
	if c != nil {
		c.bridge.close()
	}
}

// BlobCodecClient implements kbwire.BlobCodec over the local kb-spi/v1 JSON-over-HTTP contract.
type BlobCodecClient struct {
	bridge *httpBridge
}

var _ kbwire.BlobCodec = (*BlobCodecClient)(nil)

// NewBlobCodec constructs a fail-closed local kb-spi/v1 BlobCodec client.
func NewBlobCodec(cfg kbwire.SPIEndpointConfig) (*BlobCodecClient, error) {
	bridge, err := newHTTPBridge("kb.spi.blob_codec", cfg)
	if err != nil {
		return nil, err
	}
	return &BlobCodecClient{bridge: bridge}, nil
}

type blobSealRequest struct {
	Scope     kbwire.KeyScope `json:"scope"`
	AAD       string          `json:"aad"`
	Plaintext string          `json:"plaintext"`
}

type blobSealResponse struct {
	Ciphertext *string `json:"ciphertext"`
}

type blobOpenRequest struct {
	Scope      kbwire.KeyScope `json:"scope"`
	AAD        string          `json:"aad"`
	Ciphertext string          `json:"ciphertext"`
}

type blobOpenResponse struct {
	Plaintext *string `json:"plaintext"`
}

// Seal encodes plaintext through POST /v1/blob/seal, failing closed on any validation,
// transport, HTTP status, JSON, or base64 error.
func (c *BlobCodecClient) Seal(ctx context.Context, scope kbwire.KeyScope, aad []byte, plaintext []byte) ([]byte, error) {
	if c == nil || c.bridge == nil {
		return nil, errors.New("kb-spi: blob codec client is nil")
	}
	if !scope.Valid() {
		return nil, fmt.Errorf("kb-spi: invalid key scope %q", scope)
	}
	if len(plaintext) > MaxBlobPayloadBytes {
		return nil, fmt.Errorf("kb-spi: plaintext size %d exceeds limit %d", len(plaintext), MaxBlobPayloadBytes)
	}
	req := blobSealRequest{
		Scope:     scope,
		AAD:       base64.StdEncoding.EncodeToString(aad),
		Plaintext: base64.StdEncoding.EncodeToString(plaintext),
	}
	var resp blobSealResponse
	if err := c.bridge.postJSON(ctx, "/v1/blob/seal", req, MaxBlobHTTPBodyBytes, MaxBlobHTTPBodyBytes, false, &resp); err != nil {
		return nil, err
	}
	if resp.Ciphertext == nil {
		return nil, errors.New("kb-spi /v1/blob/seal: missing ciphertext field")
	}
	out, err := base64.StdEncoding.DecodeString(*resp.Ciphertext)
	if err != nil {
		return nil, fmt.Errorf("kb-spi /v1/blob/seal: invalid base64 ciphertext: %w", err)
	}
	if len(out) > MaxBlobPayloadBytes {
		return nil, fmt.Errorf("kb-spi /v1/blob/seal: decoded ciphertext %d bytes exceeds limit %d", len(out), MaxBlobPayloadBytes)
	}
	return out, nil
}

// Open decodes ciphertext through POST /v1/blob/open, failing closed on any validation,
// transport, HTTP status, JSON, or base64 error.
func (c *BlobCodecClient) Open(ctx context.Context, scope kbwire.KeyScope, aad []byte, ciphertext []byte) ([]byte, error) {
	if c == nil || c.bridge == nil {
		return nil, errors.New("kb-spi: blob codec client is nil")
	}
	if !scope.Valid() {
		return nil, fmt.Errorf("kb-spi: invalid key scope %q", scope)
	}
	if len(ciphertext) > MaxBlobPayloadBytes {
		return nil, fmt.Errorf("kb-spi: ciphertext size %d exceeds limit %d", len(ciphertext), MaxBlobPayloadBytes)
	}
	req := blobOpenRequest{
		Scope:      scope,
		AAD:        base64.StdEncoding.EncodeToString(aad),
		Ciphertext: base64.StdEncoding.EncodeToString(ciphertext),
	}
	var resp blobOpenResponse
	if err := c.bridge.postJSON(ctx, "/v1/blob/open", req, MaxBlobHTTPBodyBytes, MaxBlobHTTPBodyBytes, false, &resp); err != nil {
		return nil, err
	}
	if resp.Plaintext == nil {
		return nil, errors.New("kb-spi /v1/blob/open: missing plaintext field")
	}
	out, err := base64.StdEncoding.DecodeString(*resp.Plaintext)
	if err != nil {
		return nil, fmt.Errorf("kb-spi /v1/blob/open: invalid base64 plaintext: %w", err)
	}
	if len(out) > MaxBlobPayloadBytes {
		return nil, fmt.Errorf("kb-spi /v1/blob/open: decoded plaintext %d bytes exceeds limit %d", len(out), MaxBlobPayloadBytes)
	}
	return out, nil
}

// ContextBackendClient implements kbwire.ContextBackend over the local kb-spi/v1 JSON-over-HTTP contract.
type ContextBackendClient struct {
	bridge *httpBridge
}

var _ kbwire.ContextBackend = (*ContextBackendClient)(nil)

// NewContextBackend constructs a fail-closed local kb-spi/v1 ContextBackend client.
func NewContextBackend(cfg kbwire.SPIEndpointConfig) (*ContextBackendClient, error) {
	bridge, err := newHTTPBridge("kb.spi.context_backend", cfg)
	if err != nil {
		return nil, err
	}
	return &ContextBackendClient{bridge: bridge}, nil
}

type contextSearchResponse struct {
	Hits *[]kbwire.ContextHit `json:"hits"`
}

// PutEntity sends env to POST /v1/context/put.
func (c *ContextBackendClient) PutEntity(ctx context.Context, env kbwire.EntityEnvelope) error {
	if c == nil || c.bridge == nil {
		return errors.New("kb-spi: context backend client is nil")
	}
	if !env.Valid() {
		return fmt.Errorf("kb-spi /v1/context/put: invalid entity envelope %q/%q", env.Kind, env.ID)
	}
	return c.bridge.postJSON(ctx, "/v1/context/put", env, MaxContextRequestBytes, MaxContextResponseBytes, true, nil)
}

// DeleteEntity sends ref to POST /v1/context/delete.
func (c *ContextBackendClient) DeleteEntity(ctx context.Context, ref kbwire.EntityRef) error {
	if c == nil || c.bridge == nil {
		return errors.New("kb-spi: context backend client is nil")
	}
	if !ref.Valid() {
		return fmt.Errorf("kb-spi /v1/context/delete: invalid entity ref %q/%q", ref.Kind, ref.ID)
	}
	return c.bridge.postJSON(ctx, "/v1/context/delete", ref, MaxContextRequestBytes, MaxContextResponseBytes, true, nil)
}

// SearchContext sends q to POST /v1/context/search and validates every returned hit fail-closed.
func (c *ContextBackendClient) SearchContext(ctx context.Context, q kbwire.ContextQuery) ([]kbwire.ContextHit, error) {
	if c == nil || c.bridge == nil {
		return nil, errors.New("kb-spi: context backend client is nil")
	}
	if err := q.Validate(); err != nil {
		return nil, fmt.Errorf("kb-spi /v1/context/search: %w", err)
	}
	var resp contextSearchResponse
	if err := c.bridge.postJSON(ctx, "/v1/context/search", q, MaxContextRequestBytes, MaxContextResponseBytes, false, &resp); err != nil {
		return nil, err
	}
	if resp.Hits == nil {
		return nil, errors.New("kb-spi /v1/context/search: missing hits field")
	}
	hits := *resp.Hits
	for _, h := range hits {
		if !h.Valid() {
			return nil, fmt.Errorf("kb-spi /v1/context/search: invalid context hit %q/%q", h.Kind, h.ID)
		}
	}
	return hits, nil
}
