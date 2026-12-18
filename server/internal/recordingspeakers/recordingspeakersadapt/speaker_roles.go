package recordingspeakersadapt

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/kbwire"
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

// SpeakerContextHash fingerprints only what can change the labels or the owner mapping the recap prompt sees:
// state, quality, merges, minor marks, the "me" person, and the timeline turns and covered spans. Speaker stats and
// plain name edits deliberately do not change it. It is "" without a speaker block, keeping old notes valid.
func SpeakerContextHash(meeting *recordingwire.Meeting, turns *recordingwire.SpeakerTurnsFile) string {
	if meeting == nil || meeting.Speakers == nil {
		return ""
	}
	s := meeting.Speakers
	h := sha256.New()
	fmt.Fprintf(h, "state=%s\nquality=%s\n", s.State, s.Quality)
	for _, p := range s.People {
		fmt.Fprintf(h, "person=%s>%s minor=%t me=%t\n", p.ID, p.MergedInto, p.Minor, p.Me)
	}
	if turns != nil {
		for _, t := range turns.Turns {
			fmt.Fprintf(h, "turn=%g,%g,%s\n", t.Start, t.End, t.Speaker)
		}
		for _, c := range turns.Covered {
			fmt.Fprintf(h, "covered=%g,%g\n", c[0], c[1])
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// SpeakerRecordingDuration is the recording duration a speaker import validates coverage against: the stored
// duration, else the span from start to end, else the latest transcript segment end.
func SpeakerRecordingDuration(r *recordingwire.Recording, segs []kbwire.RecordingSegment) float64 {
	if r != nil {
		if r.Duration > 0 {
			return r.Duration
		}
		if r.EndedAt != nil && !r.StartedAt.IsZero() && r.EndedAt.Sub(r.StartedAt) > 0 {
			return r.EndedAt.Sub(r.StartedAt).Seconds()
		}
	}
	maxEnd := 0.0
	for _, sg := range segs {
		if sg.End > maxEnd {
			maxEnd = sg.End
		}
	}
	return maxEnd
}
