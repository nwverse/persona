package httpauth

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	proxyOnTLS  = "tls"
	proxyOnHTTP = "http"
)

// ProxyProtocolConfig selects trusted upstreams and the listeners that require their PROXY headers.
// Exported as an alias of the unexported record to keep the application-layer ratchet clean.
type ProxyProtocolConfig = proxyProtocolConfig

type proxyProtocolConfig struct {
	// From lists upstream addresses or CIDRs whose connections must begin with a header.
	From []string `json:"from,omitempty"`
	// Listeners defaults to TLS. HTTP must remain available to headerless loopback tools.
	Listeners []string `json:"listeners,omitempty"`
	// Public applies public ingress rules to every relayed client, regardless of its address.
	Public bool `json:"public,omitempty"`
}

// ProxyProtocolPolicy is security.proxy_protocol validated; nil when unset.
type ProxyProtocolPolicy struct {
	from      []netip.Prefix
	tls, http bool
	public    bool
}

// Policy validates c fail-closed and returns the compiled ProxyProtocolPolicy.
func (c *ProxyProtocolConfig) Policy() (*ProxyProtocolPolicy, error) {
	if c == nil {
		return nil, nil
	}
	from, err := ParseCIDRs(c.From)
	if err != nil {
		return nil, fmt.Errorf("security.proxy_protocol.from: %w", err)
	}
	if len(from) == 0 {
		return nil, errors.New("security.proxy_protocol.from is empty: list the addresses the proxy connects to the hub from, e.g. 127.0.0.1/32")
	}
	p := &ProxyProtocolPolicy{from: from, public: c.Public}
	for _, prefix := range from {
		if prefix.Bits() == 0 {
			return nil, fmt.Errorf("security.proxy_protocol.from: %s would let anyone name any address, loopback included: list the proxy's own address", prefix)
		}
	}
	listeners := c.Listeners
	if len(listeners) == 0 {
		listeners = []string{proxyOnTLS}
	}
	for _, l := range listeners {
		switch strings.ToLower(strings.TrimSpace(l)) {
		case proxyOnTLS:
			p.tls = true
		case proxyOnHTTP:
			p.http = true
		default:
			return nil, fmt.Errorf("security.proxy_protocol.listeners: %q is not tls or http", l)
		}
	}
	if p.http && p.coversLoopback() {
		return nil, errors.New(`security.proxy_protocol: "http" in listeners with a loopback address in from would refuse the hub's own tools (hub pair, hub admin, plugins call the HTTP port over loopback, without a header): the proxy belongs in front of the TLS port`)
	}
	return p, nil
}

func (p *ProxyProtocolPolicy) coversLoopback() bool {
	loopback := netip.MustParsePrefix("127.0.0.0/8")
	return slices.ContainsFunc(p.from, func(prefix netip.Prefix) bool {
		return prefix.Overlaps(loopback) || prefix.Contains(netip.IPv6Loopback())
	})
}

func (p *ProxyProtocolPolicy) From() []netip.Prefix { return p.from }
func (p *ProxyProtocolPolicy) OnTLS() bool          { return p.tls }
func (p *ProxyProtocolPolicy) OnHTTP() bool         { return p.http }
func (p *ProxyProtocolPolicy) IsPublic() bool       { return p.public }

func (p *ProxyProtocolPolicy) String() string {
	var on []string
	if p.tls {
		on = append(on, "the TLS listener")
	}
	if p.http {
		on = append(on, "the HTTP listener")
	}
	from := make([]string, len(p.from))
	for i, prefix := range p.from {
		from[i] = prefix.String()
	}
	return fmt.Sprintf("on %s, from %s", strings.Join(on, " and "), strings.Join(from, ", "))
}

// ReportDoctorProxyConfig checks security.proxy_protocol and security.trusted_proxy for personad hub doctor.
func ReportDoctorProxyConfig(
	l i18n.Lang,
	pp *ProxyProtocolConfig,
	tp *TrustedProxyConfig,
	tlsListen string,
	okFn, problemFn func(item, detail string),
) {
	if pp != nil {
		switch p, err := pp.Policy(); {
		case err != nil:
			problemFn("security.proxy_protocol", i18n.T(l, "hub-doctor.proxy_protocol_invalid", i18n.Args{"error": err.Error()}))
		case p.OnTLS() && !p.OnHTTP() && tlsListen == "":
			problemFn("security.proxy_protocol", i18n.T(l, "hub-doctor.proxy_protocol_idle"))
		default:
			okFn("security.proxy_protocol", i18n.T(l, "hub-doctor.proxy_protocol_ok",
				i18n.Args{"sources": strings.Join(pp.From, i18n.T(l, "hub-doctor.list_separator"))}))
		}
	}
	if tp != nil {
		if v, err := NewProxyAssertionVerifier(tp, nil); err != nil {
			problemFn("security.trusted_proxy", i18n.T(l, "hub-doctor.trusted_proxy_invalid", i18n.Args{"error": err.Error()}))
		} else {
			okFn("security.trusted_proxy", i18n.T(l, "hub-doctor.trusted_proxy_ok", i18n.Args{
				"header":  v.HeaderName(),
				"sources": strings.Join(v.FromStrings(), i18n.T(l, "hub-doctor.list_separator")),
				"keys":    v.KeyCount(),
			}))
		}
	}
}
