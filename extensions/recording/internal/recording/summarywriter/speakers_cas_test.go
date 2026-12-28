package summarywriter_test

import (
	"bytes"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// TestMinutesRetryWhenHubSpeakersArriveFromUnsupportedOrAbsentMeeting verifies
// that saveMinutes retries and attributes speakers when a meeting switches from
// phone mode (or absent meeting.json) to hub transcription with imported
// speakers between SpeakersForMinutes and Commit.
func TestMinutesRetryWhenHubSpeakersArriveFromUnsupportedOrAbsentMeeting(t *testing.T) {
	want := []storedPosition{{"s1", false}, {"s2", false}}

	cases := []struct {
		name           string
		initialMeeting []byte // nil means meeting.json is absent
	}{
		{
			name:           "phone mode meeting upgrades to hub and imports speakers",
			initialMeeting: []byte(`{"transcription": {"mode": "phone", "state": "live"}, "revs": {"transcription": 1}}`),
		},
		{
			name:           "meeting without meeting.json upgrades to hub and imports speakers",
			initialMeeting: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newSpeakerMeeting(t, disputeAnswer("", ""))
			if tc.initialMeeting == nil {
				delete(m.st.domains[testRecID].parts, kbdoc.DocMeeting)
			} else {
				m.st.domains[testRecID].parts[kbdoc.DocMeeting] = tc.initialMeeting
			}

			m.st.before = func() {
				if err := m.docs.UpdateTranscription(m.Context(), testRecID, func(tr *docwriter.TranscriptionInfo) (bool, error) {
					tr.Mode = "hub"
					tr.State = "final"
					return true, nil
				}); err != nil {
					t.Fatalf("UpdateTranscription hub: %v", err)
				}
				m.hears("meanwhile", "a", "b", "b", "b", "b")
				m.edits(name("s1", "Ada"))
			}

			m.writes()
			m.holds(tc.name, [2]string{" (Ada)", " (Speaker 2)"}, want...)
			if raw := m.st.partBytes(testRecID, kbdoc.DocMinutes); !bytes.Contains(raw, []byte(`"span"`)) {
				t.Fatalf("saved minutes lost debate speaker span data:\n%s", raw)
			}
		})
	}
}
