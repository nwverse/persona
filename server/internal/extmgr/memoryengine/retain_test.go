package memoryengine

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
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

func TestLocalMemoryProviderRequiresLoopback(t *testing.T) {
	p := &extension.Extension{}
	p.Record.Granted.Network = []string{"config:endpoint:http", "localhost"}
	for _, tc := range []struct {
		url   string
		local bool
	}{{"http://127.0.0.1:8080", true}, {"https://example.com", false}, {"", false}} {
		p.Record.Config, _ = json.Marshal(map[string]string{"endpoint": tc.url})
		if localMemoryProvider(p) != tc.local {
			t.Fatal(tc.url)
		}
	}
}

func TestProjectSummaryUpgradeUsesSeparateSharedSegment(t *testing.T) {
	grant := RetainGrant{consumer: "writer", binding: &Binding{Contribution: "memory", OwnerID: "test-owner", Dataset: "default"}}
	event, m := retainEvent(1, "first", "Initial private summary")
	m.Ref.Kind, m.Ref.SourceID, m.Ref.Day = kbwire.SourceSummary, "project:atlas", ""
	m.Project = "atlas"
	private := RetainParams(grant, event, m)
	old := RetainSourceCoordinate(event.StreamID, m.Ref.SourceID, m.Ref.SourceEpoch, "", 1)
	if private.SourceRef != old || private.Scope.Kind != "global" || private.Visibility != "private" {
		t.Fatal(private)
	}
	event.Position, event.EventID = 2, "second"
	m.SharedWithWorkers, m.Content = true, "Shared decision"
	shared := RetainParams(grant, event, m)
	if shared.SourceRef.ID != old.ID || shared.SourceRef.Segment == old.Segment || shared.Project != "atlas" || shared.Visibility != "shared" || shared.Scope.Kind != "project" {
		t.Fatal(shared)
	}
	event.Position, event.EventID = 3, "third"
	next := RetainParams(grant, event, m)
	if next.SourceRef.Segment != shared.SourceRef.Segment || next.SourceRef.Revision != 3 || next.OperationID == shared.OperationID {
		t.Fatal(next)
	}
}
