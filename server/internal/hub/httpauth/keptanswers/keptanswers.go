// Package keptanswers keeps the last answers of the managers' extension lists, which the hub gives while a manager is
// away (extwire.KeptRoutes).
//
// The owner may have turned an extension's navigation badge off after a list was read (#53043), and an app that reconnects
// then must not get the badge back. Every badge event of a manager says whether the extension's badges count (extmgr's
// navbadge), so the hub notes the last one and puts it into the lists it read before that.
//
//persona:layer application
package keptanswers

import (
	"encoding/json"
	"net/http"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// Answers is the kept answers of every manager. The zero value keeps none yet.
type Answers struct {
	mu   sync.Mutex
	kept map[string]answer
	// badges is what each manager last said about its extensions' badges, and said counts those notes.
	badges map[badgeKey]badgeNote
	said   uint64
}

type answer struct {
	header        http.Header
	body          []byte
	manager, path string
	asked         uint64 // Answers.said when it was asked for: later notes are newer
}

// badgeKey is one manager's extension: two managers may run the same one.
type badgeKey struct{ manager, extension string }

type badgeNote struct {
	off bool
	at  uint64
}

// Ask is one request whose answer may be kept. A nil Ask is of a route whose answers are not.
type Ask struct {
	of                 *Answers
	key, manager, path string
	asked              uint64
}

// Of is r, asked of manager for platform's renderer with caps.
func (a *Answers) Of(r *http.Request, manager, platform string, caps extwire.UICapabilities) *Ask {
	if r.Method != http.MethodGet || !slices.Contains(extwire.KeptRoutes, r.URL.Path) {
		return nil
	}
	key := r.URL.Path + "?" + r.URL.RawQuery
	if manager != assistantwire.AssistantID {
		key = manager + " " + key
	}
	if platform != "" {
		key = platform + " " + key
	}
	if caps != "" {
		key = string(caps) + "\x00" + key
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return &Ask{of: a, key: key, manager: manager, path: r.URL.Path, asked: a.said}
}

// Replay answers with the last answer kept; false when there is none.
func (k *Ask) Replay(w http.ResponseWriter) bool {
	if k == nil {
		return false
	}
	a := k.of
	a.mu.Lock()
	kept, ok := a.kept[k.key]
	newer := map[string]bool{}
	for of, note := range a.badges {
		if of.manager == kept.manager && note.at > kept.asked {
			newer[of.extension] = note.off
		}
	}
	a.mu.Unlock()
	if !ok {
		return false
	}
	kept = kept.withBadges(newer)
	httpauth.WriteKeptResponse(w, kept.header, kept.body)
	return true
}

// Keep keeps an answer: whole, plain (no Content-Encoding) and with status 200.
func (k *Ask) Keep(header http.Header, body []byte) {
	a := k.of
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.kept == nil {
		a.kept = map[string]answer{}
	}
	a.kept[k.key] = answer{header: header, body: body, manager: k.manager, path: k.path, asked: k.asked}
}

// Heard takes an extension_ui event of manager.
func (a *Answers) Heard(manager string, event []byte) {
	var ev struct {
		Extension string `json:"extension"`
		BadgeOff  *bool  `json:"badge_off"`
	}
	if json.Unmarshal(event, &ev) != nil || ev.Extension == "" || ev.BadgeOff == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.badges == nil {
		a.badges = map[badgeKey]badgeNote{}
	}
	a.said++
	a.badges[badgeKey{manager, ev.Extension}] = badgeNote{off: *ev.BadgeOff, at: a.said}
}

// withBadges is k with newer, by extension whether navigation leaves its badges out, in the fields the manager answers it
// in (extmgr's UIPlace.BadgeOff and ExtensionView.NavBadge).
func (k answer) withBadges(newer map[string]bool) answer {
	var list, id string
	switch k.path {
	case "/api/v1/extensions/-/ui":
		list, id = "ui", "extension"
	case "/api/v1/extensions":
		list, id = "extensions", "id"
	}
	var whole map[string]json.RawMessage
	var entries []map[string]json.RawMessage
	if list == "" || len(newer) == 0 || json.Unmarshal(k.body, &whole) != nil || json.Unmarshal(whole[list], &entries) != nil {
		return k
	}
	for _, entry := range entries {
		var extension, placement string
		_ = json.Unmarshal(entry[id], &extension)
		_ = json.Unmarshal(entry["placement"], &placement)
		off, said := newer[extension]
		if !said {
			continue
		}
		if _, ok := entry["nav_badge"]; ok {
			entry["nav_badge"], _ = json.Marshal(!off)
		}
		if placement == "nav_page" {
			delete(entry, "badge_off")
			if off {
				entry["badge_off"] = json.RawMessage("true")
			}
		}
	}
	var err error
	if whole[list], err = json.Marshal(entries); err != nil {
		return k
	}
	body, err := json.Marshal(whole)
	if err != nil {
		return k
	}
	k.body, k.header = body, k.header.Clone()
	k.header.Del("Content-Length")
	return k
}
