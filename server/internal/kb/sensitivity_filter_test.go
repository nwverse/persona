package kb

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestFilterDetailScrubsTopicPointsOrganizingAndMergedInto(t *testing.T) {
	hiddenSet := map[string]bool{
		KindProject + "/proj-secret": true,
		KindChat + "/chat-secret":    true,
		KindTopic + "/topic-secret":  true,
	}
	hidden := func(kind, id string) bool { return hiddenSet[kind+"/"+id] }

	secretParent := "topic-secret"
	publicParent := "topic-public-parent"
	origPoints := []TopicPoint{
		{
			ID:   "p1",
			Kind: "fact",
			Text: "Mixed provenance point",
			Sources: []TopicSource{
				{Kind: KindProject, ID: "proj-secret", Day: "2026-12-19"},
				{Kind: KindChat, ID: "chat-secret", Day: "2026-12-19"},
				{Kind: KindProject, ID: "proj-public", Day: "2026-12-20"},
			},
		},
		{
			ID:   "p2",
			Kind: "decision",
			Text: "Secret-only provenance point",
			Sources: []TopicSource{
				{Kind: KindChat, ID: "chat-secret", Day: "2026-12-18"},
			},
		},
	}
	rawMeta, err := json.Marshal(map[string]any{
		"slug":        "topic-public",
		"merged_into": "topic-secret",
		"projects":    []string{"proj-public", "proj-secret"},
		"chats":       []string{"chat-public", "chat-secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := &Detail{
		Kind:   KindTopic,
		ID:     "topic-public",
		Meta:   rawMeta,
		Points: origPoints,
		Organizing: []kbwire.TopicBatch{
			{
				ID:    "b-visible",
				Why:   "group under visible parent",
				State: kbwire.TopicBatchPending,
				Edits: []kbwire.TopicBatchEdit{
					{Topic: "topic-public", TopicEdits: kbwire.TopicEdits{Parent: &publicParent}},
				},
			},
			{
				ID:    "b-hidden-parent",
				Why:   "move under topic-secret",
				State: kbwire.TopicBatchPending,
				Edits: []kbwire.TopicBatchEdit{
					{Topic: "topic-public", TopicEdits: kbwire.TopicEdits{Parent: &secretParent}},
				},
			},
			{
				ID:    "b-hidden-merge",
				Why:   "merge into topic-secret",
				State: kbwire.TopicBatchPending,
				Edits: []kbwire.TopicBatchEdit{
					{Topic: "topic-public", MergeInto: "topic-secret"},
				},
			},
			{
				ID:    "b-hidden-sibling",
				Why:   "co-reorganize with topic-secret",
				State: kbwire.TopicBatchPending,
				Edits: []kbwire.TopicBatchEdit{
					{Topic: "topic-public"},
					{Topic: "topic-secret"},
				},
			},
		},
	}

	FilterDetail(d, hidden)

	if len(d.Points) != 2 {
		t.Fatalf("FilterDetail Points len = %d, want 2", len(d.Points))
	}
	if len(d.Points[0].Sources) != 1 || d.Points[0].Sources[0].ID != "proj-public" {
		t.Fatalf("FilterDetail Points[0].Sources = %+v, want only proj-public", d.Points[0].Sources)
	}
	if len(d.Points[1].Sources) != 0 {
		t.Fatalf("FilterDetail Points[1].Sources = %+v, want empty", d.Points[1].Sources)
	}
	// Caller-owned backing slice must not be mutated.
	if len(origPoints[0].Sources) != 3 {
		t.Fatalf("FilterDetail mutated caller Points slice: %+v", origPoints[0].Sources)
	}
	if len(d.Organizing) != 1 || d.Organizing[0].ID != "b-visible" {
		t.Fatalf("FilterDetail Organizing = %+v, want only b-visible", d.Organizing)
	}
	metaStr := string(d.Meta)
	for _, secret := range []string{"topic-secret", "proj-secret", "chat-secret", "merged_into"} {
		if strings.Contains(metaStr, secret) {
			t.Fatalf("FilterDetail Topic Meta leaked %q: %s", secret, metaStr)
		}
	}
}

func TestFilterDetailScrubsPersonProfileSources(t *testing.T) {
	hiddenSet := map[string]bool{
		KindChat + "/chat-secret":     true,
		KindRecording + "/rec-secret": true,
		KindDoc + "/doc-secret":       true,
		KindProject + "/proj-secret":  true,
		KindEvent + "/ev-secret":      true,
		KindMeeting + "/meet-secret":  true,
	}
	hidden := func(kind, id string) bool { return hiddenSet[kind+"/"+id] }

	origProfiles := map[string]kbwire.ProfileRecord{
		"user": {
			Profile: PersonProfile{
				Facts: []ProfileItem{{
					Text: "Works on platform",
					Sources: []string{
						"chats/chat-secret/messages/2026-12-19.md",
						"recordings/rec-secret",
						"docs/doc-secret.json",
						"docs/doc-secret.md",
						"docs/doc-secret",
						"chats/chat-public/messages/2026-12-20.md",
						"user",
					},
				}},
				Views: []ProfileItem{{
					Text:    "Detail oriented",
					Sources: []string{"projects/proj-secret/summary.md", "https://example.com/public"},
				}},
				Inferences: []ProfileItem{{
					Text:    "Prefers written notes",
					Basis:   "Observed in recent exchanges",
					Sources: []string{"events/ev-secret.json", "meetings/meet-secret"},
				}},
				Commitments: []ProfileCommitment{{
					Text:    "Share roadmap",
					Owes:    "them",
					Sources: []string{"recordings/rec-secret/transcript.md", "recordings/rec-public"},
				}},
			},
		},
	}

	d := &Detail{
		Kind:     KindPerson,
		ID:       "person-public",
		Profiles: origProfiles,
	}
	FilterDetail(d, hidden)

	got := d.Profiles["user"].Profile
	wantFacts := []string{"chats/chat-public/messages/2026-12-20.md", "user"}
	if !slices.Equal(got.Facts[0].Sources, wantFacts) {
		t.Fatalf("Facts[0].Sources = %v, want %v", got.Facts[0].Sources, wantFacts)
	}
	wantViews := []string{"https://example.com/public"}
	if !slices.Equal(got.Views[0].Sources, wantViews) {
		t.Fatalf("Views[0].Sources = %v, want %v", got.Views[0].Sources, wantViews)
	}
	if len(got.Inferences[0].Sources) != 0 {
		t.Fatalf("Inferences[0].Sources = %v, want empty", got.Inferences[0].Sources)
	}
	wantCommitments := []string{"recordings/rec-public"}
	if !slices.Equal(got.Commitments[0].Sources, wantCommitments) {
		t.Fatalf("Commitments[0].Sources = %v, want %v", got.Commitments[0].Sources, wantCommitments)
	}
	if len(origProfiles["user"].Profile.Facts[0].Sources) != 7 {
		t.Fatalf("FilterDetail mutated caller Profiles slice: %v", origProfiles["user"].Profile.Facts[0].Sources)
	}
}

func TestFilterDetailAndEntriesScrubHiddenRecordingMeetings(t *testing.T) {
	hiddenSet := map[string]bool{
		KindEvent + "/ev-secret":     true,
		KindMeeting + "/meet-secret": true,
	}
	hidden := func(kind, id string) bool { return hiddenSet[kind+"/"+id] }

	t.Run("recording_detail_meta_and_links", func(t *testing.T) {
		rawMeta, err := json.Marshal(map[string]any{
			"id":    "rec-public",
			"items": []string{"events/ev-secret", "meetings/meet-secret", "docs/doc-public"},
			"meeting": map[string]any{
				"kind": KindEvent,
				"id":   "ev-secret",
				"name": "Private Medical Consult",
			},
			"imported_meeting": map[string]any{
				"kind": KindMeeting,
				"id":   "meet-secret",
				"name": "Confidential Therapy Session",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		d := &Detail{
			Kind: KindRecording,
			ID:   "rec-public",
			Meta: rawMeta,
			Links: []Entry{
				{
					Kind:       KindRecording,
					ID:         "rec-linked",
					MeetingID:  "meet-secret",
					MeetingRef: &kbwire.EntryRef{Kind: kbwire.EntryRefKindEvents, ID: "ev-secret", Name: "Private Medical Consult"},
				},
			},
			Removed: []Entry{
				{
					Kind:       KindRecording,
					ID:         "rec-removed",
					MeetingID:  "meet-secret",
					MeetingRef: &kbwire.EntryRef{Kind: kbwire.EntryRefKindMeetings, ID: "meet-secret", Name: "Confidential Therapy Session"},
				},
			},
		}
		FilterDetail(d, hidden)
		metaStr := string(d.Meta)
		for _, secret := range []string{"ev-secret", "meet-secret", "Private Medical Consult", "Confidential Therapy Session"} {
			if strings.Contains(metaStr, secret) {
				t.Fatalf("FilterDetail recording Meta leaked %q: %s", secret, metaStr)
			}
		}
		if !strings.Contains(metaStr, "docs/doc-public") {
			t.Fatalf("FilterDetail recording Meta dropped visible item: %s", metaStr)
		}
		if len(d.Links) != 1 || d.Links[0].MeetingID != "" || d.Links[0].MeetingRef != nil {
			t.Fatalf("FilterDetail Links leaked hidden meeting ref: %+v", d.Links)
		}
		if len(d.Removed) != 1 || d.Removed[0].MeetingID != "" || d.Removed[0].MeetingRef != nil {
			t.Fatalf("FilterDetail Removed leaked hidden meeting ref: %+v", d.Removed)
		}
	})

	t.Run("recording_detail_preserves_visible_meeting", func(t *testing.T) {
		rawMeta, err := json.Marshal(map[string]any{
			"id": "rec-public-2",
			"meeting": map[string]any{
				"kind": KindEvent,
				"id":   "ev-public",
				"name": "Weekly Architecture Sync",
			},
			"imported_meeting": map[string]any{
				"kind": KindMeeting,
				"id":   "meet-public",
				"name": "Weekly Architecture Sync",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		d := &Detail{Kind: KindRecording, ID: "rec-public-2", Meta: rawMeta}
		FilterDetail(d, hidden)
		metaStr := string(d.Meta)
		for _, visible := range []string{"ev-public", "meet-public", "Weekly Architecture Sync"} {
			if !strings.Contains(metaStr, visible) {
				t.Fatalf("FilterDetail dropped visible %q: %s", visible, metaStr)
			}
		}
	})

	t.Run("entries_and_scrub_entry_evidence", func(t *testing.T) {
		entries := []Entry{
			{
				Kind:       KindRecording,
				ID:         "rec-with-hidden-refs",
				MeetingID:  "meet-secret",
				MeetingRef: &kbwire.EntryRef{Kind: kbwire.EntryRefKindEvents, ID: "ev-secret", Name: "Private Medical Consult"},
			},
			{
				Kind:       KindRecording,
				ID:         "rec-with-visible-refs",
				MeetingID:  "meet-public",
				MeetingRef: &kbwire.EntryRef{Kind: kbwire.EntryRefKindEvents, ID: "ev-public", Name: "Public Sync"},
			},
		}

		filtered := FilterEntries(entries, hidden)
		if len(filtered) != 2 {
			t.Fatalf("FilterEntries len = %d, want 2", len(filtered))
		}
		if filtered[0].MeetingID != "" || filtered[0].MeetingRef != nil {
			t.Fatalf("FilterEntries leaked hidden meeting ref: %+v", filtered[0])
		}
		if filtered[1].MeetingID != "meet-public" || filtered[1].MeetingRef == nil || filtered[1].MeetingRef.ID != "ev-public" {
			t.Fatalf("FilterEntries dropped visible meeting ref: %+v", filtered[1])
		}

		scrubbed := ScrubEntryEvidence(entries, hidden)
		if len(scrubbed) != 2 {
			t.Fatalf("ScrubEntryEvidence len = %d, want 2", len(scrubbed))
		}
		if scrubbed[0].MeetingID != "" || scrubbed[0].MeetingRef != nil {
			t.Fatalf("ScrubEntryEvidence leaked hidden meeting ref: %+v", scrubbed[0])
		}
		if scrubbed[1].MeetingID != "meet-public" || scrubbed[1].MeetingRef == nil || scrubbed[1].MeetingRef.ID != "ev-public" {
			t.Fatalf("ScrubEntryEvidence dropped visible meeting ref: %+v", scrubbed[1])
		}
		// Original entries slice must stay intact.
		if entries[0].MeetingID != "meet-secret" || entries[0].MeetingRef == nil {
			t.Fatalf("scrubbing mutated caller entries slice: %+v", entries[0])
		}
	})
}
