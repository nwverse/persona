package integrationcatalog

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

func TestIntegrationProjectionOwnershipPrecedence(t *testing.T) {
	book := NewBook("assistant", Input{
		Extensions: []assistantwire.IntegrationExtensionRead{
			{ID: "registered", Availability: integrationAvailable()},
			{ID: "declared", Availability: integrationAvailable(), Contributions: map[string][]string{"channels": {"same"}, "connectors": {"shared", "explicit", "live", "other"}}},
			{ID: "same", Availability: integrationAvailable(), Contributions: map[string][]string{"connectors": {"other"}}},
			{ID: "second", Availability: integrationAvailable(), Contributions: map[string][]string{"connector": {"shared", "live"}}},
			{ID: "legacy", Availability: integrationAvailable()},
			{ID: "kind-only", Availability: integrationAvailable(), Contributions: map[string][]string{"channel": {"other"}}},
			{ID: "missing", Availability: integrationAvailable()},
		},
		Channels: []channel.View{{ID: "same", Source: channel.SourcePlugin}, {ID: "kind-only", Source: channel.SourcePlugin}},
		Connectors: []assistantwire.IntegrationConnectorRead{
			{ID: "shared"}, {ID: "explicit"}, {ID: "live", OwnerExtension: "registered"}, {ID: "legacy"},
			{ID: "same"}, {ID: "kind-only"}, {ID: "missing", OwnerExtension: "absent"},
			{ID: "other", Builtin: true},
		},
		Subscriptions: []assistantwire.IntegrationSubscriptionRead{
			{ID: "saved", Connector: "explicit", Extension: "registered"},
			{ID: "unscoped", Connector: "shared"},
		},
	})
	for _, tt := range []struct {
		kind    assistantwire.IntegrationKind
		id      string
		owner   string
		problem assistantwire.IntegrationRelationshipIssue
	}{
		{"channel", "same", "declared", ""},
		{"channel", "kind-only", "", ""},
		{"connector", "shared", "", "ambiguous_owner"},
		{"connector", "explicit", "declared", ""},
		{"connector", "live", "registered", ""},
		{"connector", "legacy", "legacy", ""},
		{"connector", "other", "", ""},
		{"connector", "same", "", ""},
		{"connector", "kind-only", "kind-only", ""},
		{"connector", "missing", "", "owner_missing"},
		{"subscription", "saved", "", "owner_conflict"},
		{"subscription", "unscoped", "shared", ""},
	} {
		key := integrationResource(tt.kind, assistantwire.IntegrationResourceID(tt.id))
		if string(book.owners[key].ID) != tt.owner || book.nodes[key].item.RelationshipIssue != tt.problem {
			t.Errorf("%s/%s owner %+v, issue %s", tt.kind, tt.id, book.owners[key], book.nodes[key].item.RelationshipIssue)
		}
	}
}
