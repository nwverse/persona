package setupservice

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	artifactrules "github.com/nwverse/persona/server/internal/hub/artifacts/rules"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
)

// ErrPrivateNetworkConflicts marks a hub.json that reaches past an office-only network.
var ErrPrivateNetworkConflicts = errors.New("security.private_network_only is on, and hub.json reaches past the private network")

// PrivateNetworkConfig is the hub.json surface the startup conflict check reads.
type PrivateNetworkConfig = privateNetworkConfig

type privateNetworkConfig struct {
	Enabled bool
	// AllowPublicPlaintext permits plaintext from the internet.
	AllowPublicPlaintext bool
	PublicURL            string
	Advertise            []string
	LinkAdvertise        []string
	AdvertiseIPv6        *bool
	DDNS                 bool
	SharingPublicOrigin  string
	ArtifactPublicOrigin string
	ArtifactAliases      []string
	Development          bool
	Machines             []PrivateNetworkMachine
}

// PrivateNetworkMachine is the machine transport facts relevant to the conflict check.
type PrivateNetworkMachine = privateNetworkMachine

type privateNetworkMachine struct {
	ID          string
	Kind        string
	TailcatAddr string
}

// CheckPrivateNetworkOnly reports every configured setting that reaches outside the private network.
func CheckPrivateNetworkOnly(c PrivateNetworkConfig) error {
	if !c.Enabled {
		return nil
	}
	var conflicts []string
	if c.AllowPublicPlaintext {
		conflicts = append(conflicts, "security.allow_public_plaintext: remove it")
	}
	if c.DDNS {
		conflicts = append(conflicts, "public.ddns publishes the hub's address in public DNS: remove it")
	}
	if c.AdvertiseIPv6 != nil && *c.AdvertiseIPv6 {
		conflicts = append(conflicts, "public.advertise_ipv6 hands out global IPv6 addresses: remove it or set it to false")
	}
	for _, raw := range slices.Concat([]string{c.PublicURL}, c.Advertise, c.LinkAdvertise) {
		if ip, ok := PublicAddressIn(raw); ok {
			conflicts = append(conflicts, fmt.Sprintf("%q names the public address %s: use a private address or an internal name", raw, ip))
		}
	}
	if strings.TrimSpace(c.SharingPublicOrigin) != "" {
		conflicts = append(conflicts, "sharing.public_origin publishes shared sessions to viewers without credentials: remove it")
	}
	if artifactrules.PrivateNetworkPublishingConflict(c.ArtifactPublicOrigin, c.ArtifactAliases) {
		conflicts = append(conflicts, "artifacts.public_origin publishes static web pages to viewers without credentials: remove it")
	}
	if c.Development {
		conflicts = append(conflicts, "update.development fetches from github.com: remove it")
	}
	for _, m := range c.Machines {
		switch {
		case m.Kind == "tailcat":
			conflicts = append(conflicts, fmt.Sprintf("machines %q is kind tailcat, which relays over the internet: use kind service or link", m.ID))
		case strings.TrimSpace(m.TailcatAddr) != "":
			conflicts = append(conflicts, fmt.Sprintf("machines %q has tailcat_addr, which relays over the internet: remove it", m.ID))
		}
	}
	if len(conflicts) == 0 {
		return nil
	}
	return fmt.Errorf("%w:\n- %s", ErrPrivateNetworkConflicts, strings.Join(conflicts, "\n- "))
}

// PublicAddressIn classifies literal addresses only. Internal DNS owns hostnames.
func PublicAddressIn(raw string) (netip.Addr, bool) {
	host := strings.TrimSpace(raw)
	if scheme, authority, absolute := strings.Cut(host, "://"); absolute {
		if scheme == "http" || scheme == "https" {
			if ap, err := netip.ParseAddrPort(authority); err == nil && ap.Addr().Zone() == "" {
				return publicshare.PublicIP(ap.Addr())
			}
		}
		u, err := url.Parse(host)
		if err != nil {
			return netip.Addr{}, false
		}
		host = u.Hostname()
	} else {
		if strings.HasPrefix(host, "[") || strings.Count(host, ":") == 1 {
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
		}
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	ip, _ := netip.ParseAddr(host)
	return publicshare.PublicIP(ip)
}
