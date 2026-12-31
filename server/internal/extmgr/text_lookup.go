package extmgr

import (
	"net/http"
	"sort"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/peoplelookup"
	"github.com/nwverse/persona/server/internal/extmgr/textlookup"
	"github.com/nwverse/persona/server/internal/extwire"
)

func (h *Manager) textLookupRoutes(api *http.ServeMux) {
	textlookup.New(
		h.activeTextLookup,
		func(r *http.Request) string { return string(h.requestLang(r)) },
		h.textLookupChanged,
		func(format string, args ...any) {
			if h.extensions != nil {
				h.extensions.logf(format, args...)
			}
		},
	).RegisterRoutes(api)
}

func (h *Manager) activeTextLookup() (textlookup.Provider, bool) {
	if h.extensions == nil || h.extensions.reg == nil {
		return textlookup.Provider{}, false
	}
	type item struct{ ext, contrib, name string }
	var out []item
	for _, p := range h.extensions.reg.List() {
		if !p.Record.Enabled || p.Problem != "" || p.Manifest == nil {
			continue
		}
		for _, it := range p.Manifest.TextLookups() {
			out = append(out, item{ext: p.Record.ID, contrib: it.ID.String(), name: it.Name})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ext != out[j].ext {
			return out[i].ext < out[j].ext
		}
		return out[i].contrib < out[j].contrib
	})
	for _, r := range out {
		hp := h.extensions.get(r.ext)
		if hp != nil && hp.proc != nil && hp.proc.Ready() {
			return textlookup.NewProvider(r.ext, r.contrib, r.name, hp.proc.Call), true
		}
	}
	return textlookup.Provider{}, false
}

func (h *Manager) textLookupChanged() {
	h.broadcast(extwire.TextLookupChanged{Type: extwire.EventTextLookupChanged})
}

func textLookupTouched(old *extension.Extension, id string, reg *extension.Registry) bool {
	return textlookup.Touched(old, id, reg)
}

func (h *Manager) peopleLookupRoutes(api *http.ServeMux) {
	if h.peopleLookup == nil {
		h.peopleLookup = peoplelookup.New(
			h.peopleLookupProviders,
			func(r *http.Request) string { return string(h.requestLang(r)) },
			func(r *http.Request) bool {
				p := principalOf(r.Context())
				return p.Role == roleFull && p.Extension == ""
			},
			func(format string, args ...any) {
				if h.extensions != nil {
					h.extensions.logf(format, args...)
				}
			},
		)
	}
	h.peopleLookup.RegisterRoutes(api)
}

func (h *Manager) peopleLookupProviders() []peoplelookup.Provider {
	if h.extensions == nil || h.extensions.reg == nil {
		return nil
	}
	var out []peoplelookup.Provider
	for _, p := range h.extensions.reg.List() {
		if !p.Record.Enabled || p.Problem != "" || p.Manifest == nil {
			continue
		}
		hp := h.extensions.get(p.Record.ID)
		if hp == nil || hp.proc == nil || !hp.proc.Ready() {
			continue
		}
		avatarSource, avatarQuery := p.Record.ID, ""
		if conns := p.Manifest.Connectors(); len(conns) > 0 {
			avatarSource = conns[0].ID
		} else if msgs := p.Manifest.Messaging(); len(msgs) > 0 {
			avatarSource, avatarQuery = msgs[0].ID, "messaging=1"
		}
		for _, it := range p.Manifest.PeopleLookups() {
			out = append(out, peoplelookup.NewProvider(
				p.Record.ID, it.ID, it.Name, it.Prefixes, avatarSource, avatarQuery, hp.proc.Call,
			))
		}
	}
	return out
}

func (ps *extensions) hasPeopleLookupExtension(id string) bool {
	if ps == nil || ps.reg == nil {
		return false
	}
	p := ps.reg.Get(id)
	return p != nil && p.Record.Enabled && p.Problem == "" && p.Manifest != nil && len(p.Manifest.PeopleLookups()) > 0
}

func (h *Manager) peopleLookupChanged() {
	if h.peopleLookup != nil {
		h.peopleLookup.Invalidate()
	}
	h.broadcast(extwire.PeopleLookupChanged{Type: extwire.EventPeopleLookupChanged})
}
