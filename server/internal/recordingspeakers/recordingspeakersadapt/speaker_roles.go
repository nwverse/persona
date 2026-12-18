package recordingspeakersadapt

import (
	"strings"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// OwnerSpeakerID resolves the roster's "me" person through a merge to the unmerged id alignment returns. It returns
// "" when no person was marked as the owner or the merge chain is malformed.
func OwnerSpeakerID(speakers *recordingwire.MeetingSpeakers) recordingwire.SpeakerID {
	if speakers == nil {
		return ""
	}
	byID := make(map[recordingwire.SpeakerID]recordingwire.SpeakerPerson, len(speakers.People))
	for _, p := range speakers.People {
		byID[p.ID] = p
	}
	for _, p := range speakers.People {
		if !p.Me {
			continue
		}
		id := p.ID
		seen := map[recordingwire.SpeakerID]bool{}
		for !seen[id] {
			seen[id] = true
			next, ok := byID[id]
			if !ok || next.MergedInto == "" {
				return id
			}
			id = next.MergedInto
		}
		return ""
	}
	return ""
}

// ApplyAutomaticOwnerRole updates only the hub's existing Me marks. The caller has established that the user has
// never named or marked this roster; a roster with any such edit is skipped by the caller. A merged cluster's owner
// mark lands on the unmerged person the merge chain points to, as OwnerSpeakerID expects.
func ApplyAutomaticOwnerRole(people []recordingwire.SpeakerPerson, hints map[recordingwire.SpeakerClusterID]recordingwire.SpeakerRoleHint, clusterToSpeaker map[recordingwire.SpeakerClusterID]recordingwire.SpeakerID) {
	for i := range people {
		people[i].Me = false
	}
	for cluster, hint := range hints {
		if hint.Role != recordingwire.SpeakerRoleOwner {
			continue
		}
		id := clusterToSpeaker[recordingwire.SpeakerClusterID(strings.TrimSpace(string(cluster)))]
		byID := make(map[recordingwire.SpeakerID]int, len(people))
		for i := range people {
			byID[people[i].ID] = i
		}
		seen := map[recordingwire.SpeakerID]bool{}
		for id != "" && !seen[id] {
			seen[id] = true
			i, ok := byID[id]
			if !ok {
				return
			}
			if people[i].MergedInto == "" {
				people[i].Me = true
				return
			}
			id = people[i].MergedInto
		}
		return
	}
}

// MeetingSpeakersOf returns a meeting's speaker block, nil for no meeting.
func MeetingSpeakersOf(meeting *recordingwire.Meeting) *recordingwire.MeetingSpeakers {
	if meeting == nil {
		return nil
	}
	return meeting.Speakers
}
