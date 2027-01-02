package extension

import "slices"

// ChannelAcceptsMentionsFrom reads the accepts_mentions_from wake-trust lists of a manifest's channel
// contributions, keyed by channel id. A channel that declares no list is omitted. The composition root uses it to
// provide, for a built-in channel, the same declaration an extension holder reads from its installed Manifest;
// extension holders read Manifest.Channels() directly.
func ChannelAcceptsMentionsFrom(raw []byte) (map[string][]string, error) {
	m, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string)
	for _, c := range m.Channels() {
		if len(c.AcceptsMentionsFrom) > 0 {
			out[c.ID] = slices.Clone(c.AcceptsMentionsFrom)
		}
	}
	return out, nil
}

// MustChannelAcceptsMentionsFrom is for composition roots parsing an embedded manifest that CI and the schema keep
// valid; it panics when that constant manifest cannot be parsed, which is a build-time defect.
func MustChannelAcceptsMentionsFrom(raw []byte) map[string][]string {
	out, err := ChannelAcceptsMentionsFrom(raw)
	if err != nil {
		panic("embedded extension manifest: " + err.Error())
	}
	return out
}
