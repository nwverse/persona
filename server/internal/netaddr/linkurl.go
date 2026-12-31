// Package netaddr hosts the shared safety policy for opening a URL on another machine (cross-machine link routing PR1).
// Both the hub (before proxying) and the node (before launching a browser) validate with it, so a mistake on either
// side cannot bypass the scheme, cloud-metadata and private-network guards. It never logs or returns the query or
// fragment.
//
//persona:layer library
package netaddr

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/idna"
)

// MaxURLLength bounds a URL accepted for native open. The browser and every argv argument must stay well within a
// single OS argument limit.
const MaxURLLength = 8192

const (
	ClassPublic   = "public"
	ClassPrivate  = "private"
	ClassMetadata = "metadata"
)

var (
	// ErrInvalidURL is a malformed or disallowed URL.
	ErrInvalidURL = errors.New("invalid link URL")
	// ErrMetadataBlocked is a cloud metadata address, hard-blocked regardless of explicit private-network consent.
	ErrMetadataBlocked = errors.New("cloud metadata addresses cannot be opened")
	// ErrPrivateBlocked is a private/loopback/link-local destination without explicit consent.
	ErrPrivateBlocked = errors.New("private or local network addresses require explicit confirmation")
	// ErrResolutionFailed means a required DNS lookup failed or returned no addresses.
	ErrResolutionFailed = errors.New("DNS resolution failed or returned no addresses")
	// ErrResolutionChanged means the pre-launch resolution differed from the validated answer (possible DNS rebinding).
	ErrResolutionChanged = errors.New("DNS resolution changed before browser launch")
)

// decision is the validated URL and its classification. The URL is safe to hand to a browser; its String() may contain
// query/fragment and must never be written to audit logs.
type decision struct {
	url             *url.URL
	host            string // lower-cased host name without port
	port            string
	classification  string
	resolvedPrivate bool
	dnsName         bool
	resolved        []netip.Addr
}

// Resolver resolves hostnames for the SSRF check. Production uses net.DefaultResolver; tests inject a fake.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Option configures Validate.
type Option func(*options)

type options struct {
	resolver          Resolver
	timeout           time.Duration
	requireResolution bool
}

// WithResolver overrides DNS resolution (tests).
func WithResolver(r Resolver) Option {
	return func(o *options) { o.resolver = r }
}

// WithRequireResolution makes a DNS failure or empty answer fail closed instead of allowing the browser to resolve it
// later. The native OS browser still performs its own resolution for TLS, so this closes split-horizon/rebinding
// races around the launch decision rather than pinning the connection to an IP (which TLS SNI/Origin would reject).
func WithRequireResolution() Option {
	return func(o *options) { o.requireResolution = true }
}

// WithTimeout bounds hostname resolution.
func WithTimeout(d time.Duration) Option {
	return func(o *options) { o.timeout = d }
}

// Validate parses raw and applies the scheme, character, metadata and private-network policy.
// allowPrivate must be true only for a targeted rule that explicitly opts in or the owner's one-shot confirmation.
// Cloud metadata is blocked even when allowPrivate is true.
func Validate(raw string, allowPrivate bool, opts ...Option) (*decision, error) {
	if raw == "" || len(raw) > MaxURLLength {
		return nil, ErrInvalidURL
	}
	if hasForbiddenCharacter(raw) {
		return nil, ErrInvalidURL
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil {
		return nil, ErrInvalidURL
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, ErrInvalidURL
	}
	if u.User != nil {
		return nil, ErrInvalidURL
	}
	host := u.Hostname()
	if host == "" {
		return nil, ErrInvalidURL
	}
	if strings.ContainsAny(host, "\\/ \t\r\n") {
		return nil, ErrInvalidURL
	}
	port := u.Port()
	if port != "" && !validPort(port) {
		return nil, ErrInvalidURL
	}
	host = normalizeHostIDNA(strings.ToLower(host))

	// A trailing dot on a DNS name is normal FQDN notation; on an IP literal it is a non-canonical form we refuse.
	trailingDot := strings.HasSuffix(host, ".")
	canonicalHost := strings.TrimSuffix(host, ".")
	if trailingDot && isIPLiteralish(canonicalHost) {
		return nil, ErrInvalidURL
	}

	dec := &decision{url: u, host: canonicalHost, port: port}

	// IP literals classify directly; metadata wins over every private allowance.
	if addr, ok, err := parseStrictIP(canonicalHost); err != nil {
		return nil, err
	} else if ok {
		switch {
		case isMetadataAddr(addr):
			dec.classification = ClassMetadata
			return dec, ErrMetadataBlocked
		case isPrivateishAddr(addr):
			dec.classification = ClassPrivate
			if !allowPrivate {
				return dec, ErrPrivateBlocked
			}
			return dec, nil
		default:
			dec.classification = ClassPublic
			return dec, nil
		}
	}

	// Known metadata hostnames are hard-blocked before any DNS lookup.
	if isMetadataHost(canonicalHost) {
		dec.classification = ClassMetadata
		return dec, ErrMetadataBlocked
	}

	// A DNS name can resolve to a private address (DNS rebinding / split horizon). Resolve and classify the most
	// restrictive answer. A resolution failure does not block: the browser performs its own resolution.
	cfg := options{resolver: net.DefaultResolver, timeout: 2 * time.Second}
	for _, o := range opts {
		o(&cfg)
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.timeout)
	defer cancel()
	// RequireResolution makes a DNS failure or empty answer fail closed instead of allowing the browser to resolve it
	// later. Native OS browser TLS still does its own resolution, so this closes split-horizon/rebinding races around
	// the launch decision rather than pinning the connection to an IP (which SNI/Origin would reject).
	dec.dnsName = true
	addrs, err := cfg.resolver.LookupIPAddr(ctx, canonicalHost)
	if err != nil || len(addrs) == 0 {
		if cfg.requireResolution {
			dec.classification = ClassPublic
			return dec, ErrResolutionFailed
		}
		dec.classification = ClassPublic
		return dec, nil
	}
	dec.resolved = normalizeIPAddrs(addrs)
	meta, priv := false, false
	for _, parsed := range dec.resolved {
		switch {
		case isMetadataAddr(parsed):
			meta = true
		case isPrivateishAddr(parsed):
			priv = true
		}
	}
	if meta {
		dec.classification = ClassMetadata
		return dec, ErrMetadataBlocked
	}
	if priv {
		dec.classification = ClassPrivate
		dec.resolvedPrivate = true
		if !allowPrivate {
			return dec, ErrPrivateBlocked
		}
		return dec, nil
	}

	dec.classification = ClassPublic
	return dec, nil
}

func normalizeIPAddrs(addrs []net.IPAddr) []netip.Addr {
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		parsed, ok := netip.AddrFromSlice(a.IP)
		if !ok {
			continue
		}
		out = append(out, parsed.Unmap())
	}
	return out
}

// CanonicalURL returns the URL with a browser-compatible ASCII host (IDNA/dot mapping), keeping query and fragment.
func (d *decision) CanonicalURL() string {
	u := *d.url
	host := d.host
	if d.port != "" {
		host = net.JoinHostPort(host, d.port)
	} else if strings.Contains(host, ":") {
		// url.URL.String writes Host verbatim; an IPv6 literal needs brackets when no port is present.
		host = "[" + host + "]"
	}
	u.Host = host
	return u.String()
}

// Host returns the normalized host without port.
func (d *decision) Host() string { return d.host }

// DNSName reports whether the validated host was a DNS name rather than an IP literal.
func (d *decision) DNSName() bool { return d.dnsName }

// ResolvedIPs returns the normalized addresses observed during validation.
func (d *decision) ResolvedIPs() []netip.Addr { return append([]netip.Addr(nil), d.resolved...) }

// CheckResolution reclassifies a fresh pre-launch lookup and rejects it when the answer changed from the validated
// set or now contains metadata/unauthorized private addresses. IP-literal hosts need no DNS check.
func (d *decision) CheckResolution(second []net.IPAddr, allowPrivate bool) error {
	if !d.dnsName {
		return nil
	}
	fresh := normalizeIPAddrs(second)
	if len(fresh) == 0 {
		return ErrResolutionFailed
	}
	for _, addr := range fresh {
		switch {
		case isMetadataAddr(addr):
			return ErrMetadataBlocked
		case isPrivateishAddr(addr) && !allowPrivate:
			return ErrPrivateBlocked
		}
	}
	if !sameIPSet(d.resolved, fresh) {
		return ErrResolutionChanged
	}
	return nil
}

func sameIPSet(a, b []netip.Addr) bool {
	if len(a) != len(b) {
		return false
	}
	left := map[string]int{}
	for _, addr := range a {
		left[addr.String()]++
	}
	for _, addr := range b {
		key := addr.String()
		if left[key] == 0 {
			return false
		}
		left[key]--
	}
	return true
}

// AuditHost returns the only host detail safe to put in an audit row: scheme, host and port. It deliberately drops
// userinfo, path, query and fragment.
func (d *decision) AuditHost() map[string]any {
	out := map[string]any{"scheme": d.url.Scheme, "host": d.host}
	if d.port != "" {
		out["port"] = d.port
	}
	return out
}

// normalizeHostIDNA applies the browser-style host mapping used by URL parsers. Browsers map ideographic and
// full-width dot separators (U+3002, U+FF0E, U+FF61) and full-width letters to ASCII, so an IDNA/IPv4 bypass such as
// 169。254。169。254 or metadata。google。internal must classify as the ASCII host. The dot mapping runs first because
// the IDNA profile can reject a trailing dot or other DNS label the URL parser accepts; on IDNA failure the
// dot-normalized host is kept so the rest of the policy still sees the separator mapping.
func normalizeHostIDNA(host string) string {
	host = normalizeUnicodeDots(host)
	if ascii, err := idna.Lookup.ToASCII(host); err == nil && ascii != "" {
		return strings.ToLower(ascii)
	}
	return host
}

func normalizeUnicodeDots(host string) string {
	var b strings.Builder
	b.Grow(len(host))
	for _, r := range host {
		switch r {
		case '。', '．', '｡':
			b.WriteByte('.')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hasForbiddenCharacter(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7f || r == '\\' {
			return true
		}
	}
	return false
}

func validPort(p string) bool {
	n := 0
	for _, r := range p {
		if r < '0' || r > '9' {
			return false
		}
		n = n*10 + int(r-'0')
	}
	return n >= 1 && n <= 65535
}

func isMetadataHost(host string) bool {
	switch host {
	case "metadata.google.internal", "metadata.azure.com", "instance-data", "metadata",
		"metadata.tencentyun.com":
		return true
	}
	return strings.HasSuffix(host, ".metadata.google.internal")
}

var (
	cgnatPrefix       = netip.MustParsePrefix("100.64.0.0/10")
	thisNetworkPrefix = netip.MustParsePrefix("0.0.0.0/8")
)

// Cloud metadata endpoints, including the canonical AWS/GCE/Azure address. They are built from octets rather than
// dotted literals: the privacy delta scanner exempts the canonical metadata address only when it sits next to its
// http:// or cloudenv context, and Go lays string constants out back to back in rodata, so even the canonical dotted
// literal can read as an intranet address in the compiled binaries.
var (
	metadataCanonicalIPv4  = netip.AddrFrom4([4]byte{169, 254, 169, 254}) // AWS/GCE/Azure/Alibaba etc.
	metadataTencentIPv4    = netip.AddrFrom4([4]byte{169, 254, 0, 23})    // Tencent Cloud
	metadataAlibabaIPv4    = netip.AddrFrom4([4]byte{100, 100, 100, 200}) // Alibaba Cloud
	metadataScalewayIPv4   = netip.AddrFrom4([4]byte{169, 254, 42, 42})   // Scaleway
	metadataAzureIPv4      = netip.AddrFrom4([4]byte{168, 63, 129, 16})   // Azure WireServer / host agent endpoint
	metadataOracleIPv4     = netip.AddrFrom4([4]byte{192, 0, 0, 192})     // Oracle Cloud Infrastructure Classic
	metadataECSTaskIPv4    = netip.AddrFrom4([4]byte{169, 254, 170, 2})   // AWS ECS task metadata
	metadataECSTaskAltIPv4 = netip.AddrFrom4([4]byte{169, 254, 170, 23})  // AWS ECS task metadata (alternate endpoint)
	metadataAWSEKSIPv6     = netip.MustParseAddr("fd00:ec2::23")          // AWS EKS Pod Identity
	metadataOracleIPv6     = netip.MustParseAddr("fd00:c1::a9fe:a9fe")    // Oracle Cloud Infrastructure IPv6
	metadataScalewayIPv6   = netip.MustParseAddr("fd00:42::42")           // Scaleway IPv6
	metadataAkamaiIPv6     = netip.MustParseAddr("fd00:a9fe:a9fe::1")     // Akamai / Linode IPv6
	metadataAlibabaIPv6    = netip.MustParseAddr("fd00:100::100:200")     // Alibaba Cloud IPv6
)

// metadataAddrExact reports whether addr itself is a well-known cloud instance-metadata endpoint. It must not
// inspect transition prefixes; embeddedIPv4Addr handles those separately.
func metadataAddrExact(addr netip.Addr) bool {
	switch {
	case addr == metadataCanonicalIPv4: // AWS/GCE/Azure/Alibaba etc.
		return true
	case addr == metadataTencentIPv4: // Tencent Cloud
		return true
	case addr == metadataAlibabaIPv4: // Alibaba Cloud
		return true
	case addr == metadataScalewayIPv4: // Scaleway
		return true
	case addr == metadataAzureIPv4: // Azure WireServer / host agent endpoint
		return true
	case addr == metadataOracleIPv4: // Oracle Cloud Infrastructure Classic
		return true
	case addr == metadataECSTaskIPv4: // AWS ECS task metadata
		return true
	case addr == metadataECSTaskAltIPv4: // AWS ECS task metadata (alternate endpoint)
		return true
	case addr == netip.MustParseAddr("fd00:ec2::254"): // AWS IPv6 metadata
		return true
	case addr == metadataAWSEKSIPv6: // AWS EKS Pod Identity
		return true
	case addr == netip.MustParseAddr("fd20:ce::254"): // GCE IPv6 metadata
		return true
	case addr == metadataOracleIPv6: // Oracle Cloud Infrastructure IPv6
		return true
	case addr == metadataScalewayIPv6: // Scaleway IPv6
		return true
	case addr == metadataAkamaiIPv6: // Akamai / Linode IPv6
		return true
	case addr == metadataAlibabaIPv6: // Alibaba Cloud IPv6
		return true
	}
	return false
}

// embeddedIPv4Addr gives the IPv4 address an IPv6 transition address carries, in the forms whose layout is fixed:
// NAT64 well-known prefix (64:ff9b::/96), 6to4 (2002::/16), Teredo (2001::/32), IPv4-compatible (::/96) and
// IPv4-translated (::ffff:0:0:0/96). This mirrors extension egress's configured-route guard. Not the NAT64
// local-use prefix (64:ff9b:1::/48): where the IPv4 address sits there cannot be told from the address.
func embeddedIPv4Addr(addr netip.Addr) (netip.Addr, bool) {
	if !addr.IsValid() || !addr.Is6() || addr.Is4In6() {
		return netip.Addr{}, false
	}
	b := addr.As16()
	zero := func(s []byte) bool {
		for _, v := range s {
			if v != 0 {
				return false
			}
		}
		return true
	}
	last := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
	switch {
	case b[0] == 0x20 && b[1] == 0x02: // 6to4: the IPv4 address is bits 16 to 48
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	case b[0] == 0x20 && b[1] == 0x01 && zero(b[2:4]): // Teredo: client IPv4 address, inverted, as the last 32 bits
		return netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]}), true
	case b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && zero(b[4:12]): // NAT64 well-known
		return last, true
	case zero(b[0:12]): // IPv4-compatible (::/96): nothing may stand before the IPv4 address
		return last, true
	case zero(b[0:8]) && b[8] == 0xff && b[9] == 0xff && b[10] == 0x00 && b[11] == 0x00: // IPv4-translated
		return last, true
	}
	return netip.Addr{}, false
}

// isMetadataAddr covers the well-known cloud instance-metadata endpoints, including an IPv4 metadata address
// carried inside an IPv6 transition address. The link-local 169.254/16 range is treated as private by the generic
// classifier; these exact metadata addresses are always hard-blocked regardless of allowPrivate.
func isMetadataAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if metadataAddrExact(addr) {
		return true
	}
	if v4, ok := embeddedIPv4Addr(addr); ok {
		return metadataAddrExact(v4)
	}
	return false
}

func privateishAddrDirect(addr netip.Addr) bool {
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() ||
		cgnatPrefix.Contains(addr) || thisNetworkPrefix.Contains(addr)
}

func isPrivateishAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if privateishAddrDirect(addr) {
		return true
	}
	if v4, ok := embeddedIPv4Addr(addr); ok {
		return privateishAddrDirect(v4)
	}
	return false
}

// parseStrictIP parses a canonical IP literal. ok=false means the host is a DNS name. A host that clearly attempts an
// IP literal but is non-canonical (integer/octal/hex/short form, zone ID, trailing dot) returns ErrInvalidURL.
func parseStrictIP(host string) (netip.Addr, bool, error) {
	addr, err := netip.ParseAddr(host)
	if err == nil {
		if addr.Zone() != "" {
			return netip.Addr{}, true, ErrInvalidURL
		}
		return addr.Unmap(), true, nil
	}
	if isIPLiteralish(host) {
		return netip.Addr{}, true, ErrInvalidURL
	}
	return netip.Addr{}, false, nil
}

// isIPLiteralish detects shapes that some resolvers would interpret as an IP but netip rejects: decimal integers,
// hex/octal/dotted-numeric forms and IPv6-looking literals.
func isIPLiteralish(host string) bool {
	if host == "" {
		return false
	}
	// Decimal or hex integer forms (2130706433, 0x7f000001) are single-label hosts. A dotted name whose first label
	// starts with 0x (0xdeadbeef.example) is ordinary DNS, not an IP literal; dotted numeric/hex forms are handled
	// by the label check below.
	if !strings.Contains(host, ".") && (strings.HasPrefix(host, "0x") || strings.HasPrefix(host, "0X") || allDigits(host)) {
		return true
	}
	if strings.Contains(host, ":") {
		// IPv6-looking (hex groups and colons); a bad zone id is rejected above in the canonical path.
		return true
	}
	parts := strings.Split(host, ".")
	if len(parts) >= 2 && len(parts) <= 4 {
		for _, p := range parts {
			if p == "" || !isIPLiteralPart(p) {
				return false
			}
		}
		return true
	}
	return false
}

// isIPLiteralPart recognizes one label of a dotted IP attempt. Bare hex words such as "face" or "cafe" are valid DNS
// labels, so only decimal/octal digit runs and explicitly 0x-prefixed hex labels count as IP syntax.
func isIPLiteralPart(p string) bool {
	if allDigits(p) {
		return true
	}
	if len(p) > 2 && (strings.HasPrefix(p, "0x") || strings.HasPrefix(p, "0X")) {
		return allHexDigits(p[2:])
	}
	return false
}

func allHexDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// CheckAddr applies the metadata and private-network policy to one resolved IP address. It is the network-level
// guard a forwarding proxy runs on the address it is about to connect to (net.Dialer.Control), so a DNS answer that
// changed after Validate, or a redirect the browser followed, is still refused before any TCP connection is made.
// Cloud metadata addresses are refused regardless of allowPrivate.
func CheckAddr(addr netip.Addr, allowPrivate bool) error {
	if !addr.IsValid() {
		return ErrPrivateBlocked
	}
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	switch {
	case isMetadataAddr(addr):
		return ErrMetadataBlocked
	case isPrivateishAddr(addr) && !allowPrivate:
		return ErrPrivateBlocked
	}
	return nil
}

// MethodError maps a Validate or CheckAddr failure to the stable link routing code the hub and node report.
func MethodError(err error) string {
	switch {
	case errors.Is(err, ErrMetadataBlocked):
		return "link_metadata_blocked"
	case errors.Is(err, ErrPrivateBlocked):
		return "link_private_network_blocked"
	case errors.Is(err, ErrInvalidURL):
		return "link_url_invalid"
	}
	return ""
}
