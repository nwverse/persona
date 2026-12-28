package memoryhost

import (
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func retainEvent(position kbwire.EventPosition, revision, content string) (kbwire.DurableEvent, kbwire.RetainMaterial) {
	ref := kbwire.DurableSourceRef{
		SourceID: "opaque-source", SourceEpoch: "source-generation", SourceRevision: kbwire.SourceRevision(revision),
		ChatID: "example-chat", Day: "2026-01-01", Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(content))),
		ObservedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	event := kbwire.DurableEvent{StreamID: "archive-stream", Position: position, EventID: kbwire.SourceEventID(revision), Kind: kbwire.SourceUpdated,
		SourceRefs: []kbwire.DurableSourceRef{ref}, ObservedAt: ref.ObservedAt}
	return event, kbwire.RetainMaterial{Ref: ref, ArchiveSource: "example", Categories: []string{}, Content: content}
}

func TestProjectSummaryUpgradeUsesSeparateSharedSegment(t *testing.T) {
	grant := retainGrant{consumer: "writer", binding: &Binding{Contribution: "memory", OwnerID: "test-owner", Dataset: "default"}}
	event, m := retainEvent(1, "first", "Initial private summary")
	m.Ref.Kind, m.Ref.SourceID, m.Ref.Day = kbwire.SourceSummary, "project:atlas", ""
	m.Project = "atlas"
	private := retainParams(grant, event, m)
	old := retainSourceCoordinate(event.StreamID, m.Ref.SourceID, m.Ref.SourceEpoch, "", 1)
	if private.SourceRef != old || private.Scope.Kind != "global" || private.Visibility != "private" {
		t.Fatal(private)
	}
	event.Position, event.EventID = 2, "second"
	m.SharedWithWorkers, m.Content = true, "Shared decision"
	shared := retainParams(grant, event, m)
	if shared.SourceRef.ID != old.ID || shared.SourceRef.Segment == old.Segment || shared.Project != "atlas" || shared.Visibility != "shared" || shared.Scope.Kind != "project" {
		t.Fatal(shared)
	}
	event.Position, event.EventID = 3, "third"
	next := retainParams(grant, event, m)
	if next.SourceRef.Segment != shared.SourceRef.Segment || next.SourceRef.Revision != 3 || next.OperationID == shared.OperationID {
		t.Fatal(next)
	}
}

func TestPrivateSummaryRoutes(t *testing.T) {
	grant := retainGrant{consumer: "writer", binding: &Binding{Contribution: "memory", Dataset: "default"}}
	event, m := retainEvent(3, "third", "Text")
	m.Ref.Kind, m.Ref.Day = kbwire.SourceSummary, ""
	for source, topic := range map[kbwire.SourceID]string{"topic:atlas": "atlas", "doc:atlas": "", "event:atlas": "", "meeting:atlas": "", "recording:atlas": "", "other:atlas": ""} {
		m.Ref.SourceID = source
		p := retainParams(grant, event, m)
		if p.Topic != topic || p.Project != "" || p.Visibility != "private" || p.Scope.Kind != "global" || p.SourceRef.ID != string(source) || p.SourceRef.Revision != 3 || p.OperationID != retainParams(grant, event, m).OperationID {
			t.Fatal(p)
		}
	}
	m.Ref.SourceID, m.Ref.Kind = "topic:atlas", ""
	if p := retainParams(grant, event, m); p.Topic != "" {
		t.Fatal(p)
	}
}

func TestRetainSourceLabels(t *testing.T) {
	grant := retainGrant{consumer: "example", binding: &Binding{Contribution: "memory", OwnerID: "test-owner", Dataset: "default"}}
	event, m := retainEvent(1, "revision", "rule")
	for _, tc := range []struct{ source, project, topic, visibility string }{
		{"project:atlas", "atlas", "", "shared"}, {"entity:projects:atlas", "atlas", "", "private"}, {"entity:topics:delivery", "", "delivery", "private"}, {"chat:example", "", "", "private"},
	} {
		m.Ref.SourceID = kbwire.SourceID(tc.source)
		m.SharedWithWorkers = tc.visibility == "shared"
		p := retainParams(grant, event, m)
		if p.Project != tc.project || p.Topic != tc.topic || p.Space != "main" || p.Visibility != tc.visibility {
			t.Fatal(p)
		}
	}
}

func TestSharedProjectSegmentsKeepDecisionsSeparate(t *testing.T) {
	grant := retainGrant{consumer: "writer", binding: &Binding{Contribution: "memory", OwnerID: "test-owner", Dataset: "default"}}
	seen := map[string]bool{}
	for _, rev := range []string{"summary", "log-first", "decision-one", "decision-two"} {
		event, m := retainEvent(1, rev, "sample")
		m.Ref.Kind, m.Ref.SourceID, m.Ref.Day = kbwire.SourceSummary, "project:orchard", ""
		m.SharedWithWorkers = true
		params := retainParams(grant, event, m)
		segment := string(params.SourceRef.Segment)
		if params.Visibility != "shared" || params.Project != "orchard" || params.Scope.Kind != "project" || seen[segment] {
			t.Fatal("invalid project scope or segment collision", rev)
		}
		seen[segment] = true
	}
}

func TestPersonSummaryReplacesPrivateDocument(t *testing.T) {
	grant := retainGrant{consumer: "writer", binding: &Binding{Contribution: "memory", OwnerID: "test-owner", Dataset: "default"}}
	for _, pos := range []kbwire.EventPosition{4, 5} {
		event, m := retainEvent(pos, fmt.Sprint(pos), "Profile")
		m.Ref.Kind, m.Ref.SourceID, m.Ref.Day = kbwire.SourceSummary, "person:example", ""
		params := retainParams(grant, event, m)
		if params.SourceRef.ID != "person:example" || params.SourceRef.Segment != "" || params.SourceRef.Revision != uint64(pos) ||
			params.Visibility != "private" || params.Scope.Kind != "global" || params.Scope.ID != "main" || params.Project != "" {
			t.Fatal(params)
		}
	}
}

func TestPrivateSummaryCoordinatesKeepTopicIsolated(t *testing.T) {
	grant := retainGrant{consumer: "writer", binding: &Binding{Contribution: "memory", OwnerID: "test-owner", Dataset: "default"}}
	for _, kind := range []string{"topic", "doc", "meeting", "event", "recording"} {
		event, m := retainEvent(7, "current", "content")
		m.Ref.Kind, m.Ref.SourceID, m.Ref.Day = kbwire.SourceSummary, kbwire.SourceID(kind+":atlas"), ""
		p := retainParams(grant, event, m)
		want := ""
		if kind == "topic" {
			want = "atlas"
		}
		if p.Topic != want || p.Project != "" || p.Visibility != "private" || p.Scope.Kind != "global" || p.Scope.ID != "main" || p.SourceRef.Segment == "" {
			t.Fatal(p)
		}
	}
}
