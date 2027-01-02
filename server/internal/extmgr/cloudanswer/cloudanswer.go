// Package cloudanswer reads what a cloud_hosts program answers (docs/design/machine-cloud-ops.md): which providers it
// says are set up, which addresses and links may be passed on, and where an answer broke the schema.
//
//persona:layer library
package cloudanswer

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// SetUp reports whether the user set provider id up, by the contributes of the program's initialize answer: the
// cloud_hosts named there are the ones with credentials or hosts. A program that says nothing of them, or has not
// answered yet, is taken to offer them all.
func SetUp(contributes map[string]json.RawMessage, id wire.CloudProviderID) bool {
	raw, ok := contributes["cloud_hosts"]
	if !ok {
		return true
	}
	var items []struct {
		ID wire.CloudProviderID `json:"id"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return true
	}
	for _, it := range items {
		if it.ID == id {
			return true
		}
	}
	return false
}

// SchemaRule names where an answer broke def: the definition and the JSON path of the first error, never the
// value found there. The caller clips it.
func SchemaRule(def string, err error) string {
	var ve *wire.ValidationError
	if !errors.As(err, &ve) || len(ve.Errors) == 0 {
		return "does not match " + def
	}
	path, _, _ := strings.Cut(ve.Errors[0], ": ")
	if !strings.HasPrefix(path, "$") {
		return "does not match " + def
	}
	return "does not match " + cmp.Or(ve.Def, def) + " at " + path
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

// Line is a provider's text on one line with no control characters, clipped to most.
func Line(s string, most int) string {
	return textfmt.Clip(strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " "), most)
}
