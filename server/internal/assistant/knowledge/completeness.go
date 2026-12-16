package knowledge

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func BodyInfo(x kb.Entry) string {
	switch x.Kind {
	case kb.KindDoc, kb.KindMeeting, kb.KindEvent:
	default:
		return ""
	}
	it := kb.Item{Kind: x.Kind, BodyState: x.BodyState, BodyBytes: x.BodyBytes, BodyFetchedAt: x.BodyFetchedAt, BodySourceUpdatedAt: x.BodySourceUpdatedAt, ModifiedAt: x.ModifiedAt}
	return bodyInfo(it)
}

func bodyInfo(it kb.Item) string {
	if it.BodyState == "" && it.Content != "" {
		it.BodyState = "complete"
	}
	if it.BodyBytes == 0 {
		it.BodyBytes = len(it.Content)
	}
	if it.BodySourceUpdatedAt.IsZero() {
		it.BodySourceUpdatedAt = it.ModifiedAt
	}
	raw, _ := json.Marshal(struct {
		State    string    `json:"body_state"`
		Bytes    int       `json:"body_bytes"`
		Stale    bool      `json:"stale"`
		Metadata bool      `json:"metadata_only"`
		Fetched  time.Time `json:"body_fetched_at,omitzero"`
		Updated  time.Time `json:"body_source_updated_at,omitzero"`
	}{it.BodyState, it.BodyBytes, it.Stale(), it.MetadataOnly(), it.BodyFetchedAt, it.BodySourceUpdatedAt})
	return " " + string(raw)
}

func detailBody(e *kb.Engine, kind string, d *kb.Detail) string {
	switch kind {
	case kb.KindRecording:
		return RecordingInfo(e, d)
	case kb.KindDoc, kb.KindMeeting, kb.KindEvent:
		var it kb.Item
		if json.Unmarshal(d.Meta, &it) == nil {
			it.Kind = kind
			return bodyInfo(it)
		}
	}
	return ""
}

// RecordingInfo reads the same recording snapshot as the rendered minutes.
func RecordingInfo(e *kb.Engine, d *kb.Detail) string {
	var r kb.Recording
	var m kb.Minutes
	var recap kb.DayRecap
	_ = json.Unmarshal(d.Meta, &r)
	_ = json.Unmarshal(d.Recap, &recap)
	state := "no_minutes"
	if json.Unmarshal(d.Minutes, &m) == nil {
		state = "complete"
		if m.Partial || m.MaterialsTruncated {
			state = "truncated"
		}
	} else if r.MinutesState == recordingwire.MinutesPending {
		state = "pending_sync"
	}
	gaps := recap.Gaps
	if len(gaps) == 0 && r.Coverage != nil {
		gaps = r.Coverage.Gaps
	}
	recState := "pending_sync"
	if r.Complete && (r.Segments > 0 || len(d.Segments) > 0 || d.Recent != "") {
		recState = "complete"
	}
	if r.Trimmed() {
		recState = "not_found"
	} else if len(gaps) > 0 {
		recState = "truncated"
	}
	info := map[string]any{"body_state": recState, "paused": d.Paused, "partial": m.Partial || recap.Partial, "materials_truncated": m.MaterialsTruncated, "gaps": gaps, "minutes": map[string]string{"body_state": state}}
	if tr := recordingwire.HubTranscription(&r); tr != nil && len(tr.Gaps) > 0 {
		info["transcription_gaps"] = tr.Gaps
		info["body_state"] = "truncated"
	}
	for _, ref := range []*recordingwire.MeetingRef{r.Meeting, r.ImportedMeeting} {
		if ref != nil && (string(ref.Kind) == kb.KindMeeting || string(ref.Kind) == kb.KindEvent) {
			if it, ok := e.Store.Item(string(ref.Kind), string(ref.ID)); ok {
				info[string(ref.Kind)] = map[string]string{"id": it.ID, "body_state": it.BodyState}
			}
		}
	}
	if docs := linkedDocuments(e, d, m.References); len(docs) > 0 {
		info["documents"] = docs
	}
	raw, _ := json.Marshal(info)
	return " " + string(raw)
}

// Only identify documents that are explicitly linked or match a shared URL.
// A meeting must never become an alternate way to enumerate sensitive documents.
func linkedDocuments(e *kb.Engine, d *kb.Detail, refs []recordingwire.MinutesReference) map[string]string {
	states := map[string]string{}
	for _, link := range d.Links {
		if link.Kind == kb.KindDoc && !DocSensitive(link.Sensitive, link.Category) {
			states[link.ID] = link.BodyState
		}
	}
	var urls []string
	for _, ref := range refs {
		if ref.URL != "" {
			urls = append(urls, ref.URL)
		}
	}
	if len(urls) == 0 {
		return states
	}
	for _, doc := range e.List(kb.KindDoc, "", true) {
		if doc.Extra == "" || DocSensitive(doc.Sensitive, doc.Category) {
			continue
		}
		for _, url := range urls {
			if recordingwire.SameArtifactURL(doc.Extra, url) {
				states[doc.ID] = doc.BodyState
				break
			}
		}
	}
	return states
}
