package kb

import "testing"

func TestConversationProjectRestrictions(t *testing.T) {
	p := &Project{Slug: "work"}
	if !conversationProjectAllowed(p, "work") || conversationProjectAllowed(p, "other") {
		t.Fatal("binding")
	}
	for _, project := range []*Project{
		{Slug: "work", LocalOnly: true},
		{Slug: "work", Mode: referenceOnly},
		{Slug: "work", Status: "ignored"},
		{Slug: "work", Status: "merged"},
		{Slug: "work", SensitiveCategories: []string{"health"}},
	} {
		if conversationProjectAllowed(project, "work") {
			t.Fatal("restricted project")
		}
	}
}
