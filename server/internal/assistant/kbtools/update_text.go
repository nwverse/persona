package kbtools

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// UpdateText is the words a kb_update writes (names, notes, summaries, log lines, profile items and relation basis),
// not its ids, links or settings. The assistant root's write-sensitivity check receives exactly this text.
func UpdateText(args json.RawMessage) string {
	var u kbwire.Update
	if json.Unmarshal(args, &u) != nil {
		return ""
	}
	parts := []string{u.Name, u.Status, u.Goal, u.MyRole, u.Note, u.Summary, u.Log}
	if u.Pinned != nil {
		parts = append(parts, *u.Pinned)
	}
	if u.CommunicationStyle != nil {
		parts = append(parts, *u.CommunicationStyle)
	}
	parts = append(parts, u.Aliases...)
	parts = append(parts, u.Tags...)
	if p := u.Profile; p != nil {
		for _, items := range [][]kbwire.ProfileItem{p.Facts, p.Views, p.Inferences} {
			for _, it := range items {
				parts = append(parts, it.Text, it.Basis)
			}
		}
		for _, c := range p.Commitments {
			parts = append(parts, c.Text)
		}
	}
	var relations struct {
		Add []struct {
			Basis  string `json:"basis"`
			Source string `json:"source"`
		} `json:"relations_add"`
	}
	if json.Unmarshal(args, &relations) == nil {
		for _, relation := range relations.Add {
			parts = append(parts, relation.Basis, relation.Source)
		}
	}
	var b strings.Builder
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			b.WriteString(p)
			b.WriteByte('\n')
		}
	}
	return strings.TrimSpace(b.String())
}
