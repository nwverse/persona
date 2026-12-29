// Package cloudhost is the part of the cloud_hosts extension point (docs/design/machine-cloud-ops.md) that needs
// nothing of the manager but a few questions: the re-checks every provider's answer is held to, and creating and
// deleting instances ("Creating and deleting"). The manager's routes, bindings, gate and audit for the instance a
// computer is bound to stay in server/internal/extmgr, which answers this package's Host.
//
//persona:layer application
package cloudhost

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	// bodyMost bounds a request's body.
	bodyMost = 16 << 10
	// TextMost and ShortTextMost bound a provider's lines.
	TextMost      = 300
	ShortTextMost = 80
	displayMost   = 200
	archMost      = 20
)

// Refresh reads ?refresh=1.
func Refresh(r *http.Request) bool {
	v := r.URL.Query().Get("refresh")
	return v == "1" || v == "true"
}

// Body reads a request's body held to def (cloud.schema.json) into out.
func Body(w http.ResponseWriter, r *http.Request, def string, out any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodyMost))
	if err != nil || wire.ValidateJSON(def, raw) != nil {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(out) == nil
}

// SchemaRule names where an answer broke def: the definition and the JSON path of the first error, never the value
// found there.
func SchemaRule(def string, err error) string {
	var ve *wire.ValidationError
	if !errors.As(err, &ve) || len(ve.Errors) == 0 {
		return "does not match " + def
	}
	path, _, _ := strings.Cut(ve.Errors[0], ": ")
	if !strings.HasPrefix(path, "$") {
		return "does not match " + def
	}
	return "does not match " + cmp.Or(ve.Def, def) + " at " + Line(path, TextMost)
}

// CheckInstance is inst as the hub passes it on: text on one line and clipped, only plain IP addresses, the console
// link only when it is https without credentials, only the standard actions (each once) and only the custom actions
// the provider's manifest declares.
func CheckInstance(declared []wire.CloudCustomAction, inst wire.CloudInstance) wire.CloudInstance {
	inst.DisplayName = Line(inst.DisplayName, displayMost)
	inst.StateDetail = Line(inst.StateDetail, TextMost)
	inst.Billing = Line(inst.Billing, TextMost)
	inst.Region = Line(inst.Region, ShortTextMost)
	inst.Zone = Line(inst.Zone, ShortTextMost)
	inst.PublicIps = IPs(inst.PublicIps)
	inst.PrivateIps = IPs(inst.PrivateIps)
	inst.Spec = CheckSpec(inst.Spec)
	if inst.Lifecycle != nil {
		l := *inst.Lifecycle
		inst.Lifecycle = &l
	}
	if !Link(inst.ConsoleURL) {
		inst.ConsoleURL = ""
	}
	var actions []wire.CloudActionKind
	for _, a := range inst.Actions {
		if slices.Contains(extension.CloudStandardActions, a) && !slices.Contains(actions, a) {
			actions = append(actions, a)
		}
	}
	inst.Actions = actions
	var custom []wire.CloudCustomActionID
	for _, id := range inst.CustomActions {
		known := id != "" && slices.ContainsFunc(declared, func(a wire.CloudCustomAction) bool { return a.ID == id })
		if known && !slices.Contains(custom, id) {
			custom = append(custom, id)
		}
	}
	inst.CustomActions = custom
	return inst
}

// CheckSpec is a copy of s with its words on one line and clipped; nil stays nil.
func CheckSpec(s *wire.CloudSpec) *wire.CloudSpec {
	if s == nil {
		return nil
	}
	c := *s
	c.Size, c.Arch, c.OS = Line(c.Size, ShortTextMost), Line(c.Arch, archMost), Line(c.OS, ShortTextMost)
	return &c
}

// IPs are the plain IPv4 and IPv6 addresses of list (no zone, no port, no name), each once, in their order.
func IPs(list []string) []string {
	var out []string
	for _, s := range list {
		a, err := netip.ParseAddr(strings.TrimSpace(s))
		if err != nil || a.Zone() != "" {
			continue
		}
		if v := a.String(); !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// Link reports whether s is an https address with a host and without credentials.
func Link(s string) bool {
	if s == "" || strings.ContainsFunc(s, unicode.IsControl) {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Host != ""
}

// Line is a provider's text on one line, its words joined by single spaces, clipped to most: without control
// characters, and without the format characters that are not seen but change what is (zero-width ones, and those that
// turn the direction of the text around), so that a provider's words cannot be dressed up as another line.
func Line(s string, most int) string {
	if s == "" {
		return ""
	}
	return textfmt.Clip(strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Cf, r):
			return -1
		case unicode.IsControl(r):
			return ' '
		}
		return r
	}, s)), " "), most)
}
