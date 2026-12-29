package cloudkit

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"time"
)

// ProfileContract is the version of the provider profile this package reads.
const ProfileContract = 1

// Profile is a provider's cloud-provider.json: what its manifest has no place for. It says how the vendor's free use
// was read and when, what the provider can do, and the limits a person should know before relying on it. A provider
// embeds it beside its manifest; cloudkittest.CheckProfile holds it to the manifest and to the adapter.
type Profile struct {
	Contract int `json:"contract"`
	// Tier is how the vendor can be used without paying: free_allowance (a recurring allowance with no end date),
	// trial (a one-time credit or a limited time), paid (neither), not_a_computer (it cannot keep a program running).
	Tier string `json:"tier"`
	Free struct {
		Summary string `json:"summary"`
		// Card says whether the vendor wants a payment card before the free use: yes, no or unknown.
		Card       string   `json:"card"`
		VerifiedOn string   `json:"verified_on"`
		Sources    []string `json:"sources"`
	} `json:"free"`
	Capabilities []string `json:"capabilities"`
	Limits       []string `json:"limits"`
	// Hosts are the vendor addresses the program reaches: the manifest's permissions.network.
	Hosts []string `json:"hosts"`
}

// The closed words of a Profile.
var (
	ProfileTiers        = []string{"free_allowance", "trial", "paid", "not_a_computer"}
	ProfileCards        = []string{"yes", "no", "unknown"}
	ProfileCapabilities = []string{"list", "start", "stop", "console", "snapshots", "offers", "create", "delete"}
	// ProfileLimits: stop_destroys_disk (a stop loses what is on the machine), create_on_web_only (the vendor creates
	// only on its site), no_datacenter_start (the vendor refuses to start it from a datacenter, VPN or proxy address),
	// max_runtime (it is stopped after a fixed time however busy), idle_stop (it stops when unused), auto_delete (the
	// vendor deletes it by itself after a time), idle_delete (the vendor deletes it when it does too little),
	// manual_renewal (it is kept only while a person renews it), no_public_api (it can only be opened at the vendor).
	ProfileLimits = []string{"stop_destroys_disk", "create_on_web_only", "no_datacenter_start", "max_runtime", "idle_stop",
		"auto_delete", "idle_delete", "manual_renewal", "no_public_api"}
)

// ParseProfile reads and checks a cloud-provider.json.
func ParseProfile(raw []byte) (Profile, error) {
	var p Profile
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, fmt.Errorf("cloud-provider.json: %w", err)
	}
	words := func(what string, got, known []string) error {
		for i, w := range got {
			if !slices.Contains(known, w) || slices.Contains(got[:i], w) {
				return fmt.Errorf("cloud-provider.json: %s %q: each once, of %v", what, w, known)
			}
		}
		return nil
	}
	switch {
	case p.Contract != ProfileContract:
		return p, fmt.Errorf("cloud-provider.json: contract %d, this version reads %d", p.Contract, ProfileContract)
	case !slices.Contains(ProfileTiers, p.Tier):
		return p, fmt.Errorf("cloud-provider.json: tier %q: one of %v", p.Tier, ProfileTiers)
	case !slices.Contains(ProfileCards, p.Free.Card):
		return p, fmt.Errorf("cloud-provider.json: free.card %q: one of %v", p.Free.Card, ProfileCards)
	case p.Free.Summary == "" || len(p.Free.Summary) > 400:
		return p, fmt.Errorf("cloud-provider.json: free.summary of 1 to 400 characters")
	case len(p.Free.Sources) == 0 || len(p.Hosts) == 0 || !slices.Contains(p.Capabilities, "list"):
		return p, fmt.Errorf("cloud-provider.json: at least one source, one host and the list capability")
	}
	if _, err := time.Parse("2006-01-02", p.Free.VerifiedOn); err != nil {
		return p, fmt.Errorf("cloud-provider.json: free.verified_on %q is not a date", p.Free.VerifiedOn)
	}
	for _, s := range p.Free.Sources {
		if u, err := url.Parse(s); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return p, fmt.Errorf("cloud-provider.json: source %q is not an https address", s)
		}
	}
	if err := words("capability", p.Capabilities, ProfileCapabilities); err != nil {
		return p, err
	}
	return p, words("limit", p.Limits, ProfileLimits)
}
