package taskapp

import (
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// GitHubExternalRef recognizes the notification's structured source object.
func GitHubExternalRef(thing connector.InboxThing) assistantwire.ExternalRef {
	// The notification's own object, or the PR associated with its CI
	// branch, comes from source metadata. A URL in the message is just text.
	raw := ExternalInboxTag(thing.Tags, connector.TagExternalObject)
	if raw == "" {
		raw = thing.URL
	}
	if raw == "" {
		raw = thing.OpenURL
	}
	ref := assistantwire.ExternalRef{Provider: "github"}
	u, err := url.Parse(raw)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && u.Host != "" && u.RawPath == "" {
		ref.Channel = assistantwire.ExternalChannelID(u.Scheme + "://" + u.Host)
		path := strings.Trim(u.Path, "/")
		if strings.EqualFold(u.Hostname(), "api.github.com") {
			path = strings.TrimPrefix(path, "repos/")
		}
		parts := strings.Split(path, "/")
		if len(parts) >= 2 {
			ref.Container = referenceNode("repository", parts[0]+"/"+parts[1])
		}
		if len(parts) >= 4 {
			switch parts[2] {
			case "pull", "pulls":
				ref.Item = referenceNode("pull_request", parts[3])
			case "issues":
				ref.Item = referenceNode("issue", parts[3])
			}
		}
	}
	if ref.Container == (assistantwire.ExternalRefNode{}) {
		repo := ExternalInboxTag(thing.Tags, connector.TagRepo)
		if repo == "" {
			repo, _, _ = strings.Cut(thing.Thread, "#")
			if _, err := repositorywire.Parse("https://github.com/"+repo, "github"); err != nil {
				repo = ""
			}
		}
		ref.Container = referenceNode("repository", repo)
	}
	return ref
}

// GitLabExternalRef recognizes exact merge requests and issues on public and self-hosted instances.
func GitLabExternalRef(thing connector.InboxThing) assistantwire.ExternalRef {
	for _, raw := range []string{ExternalInboxTag(thing.Tags, connector.TagExternalObject), thing.URL, thing.OpenURL} {
		if repo, link, ok := ParseTaskRepositoryURL(raw); ok && repo.Provider == "gitlab" {
			base, _ := url.Parse(repo.CanonicalURL)
			return assistantwire.ExternalRef{Provider: "gitlab", Channel: assistantwire.ExternalChannelID(base.Scheme + "://" + base.Host),
				Container: referenceNode("repository", repo.Path), Item: referenceNode(link.Kind, link.Number)}
		}
	}
	return assistantwire.ExternalRef{}
}

func referenceNode(kind, id string) assistantwire.ExternalRefNode {
	if id == "" {
		return assistantwire.ExternalRefNode{}
	}
	return assistantwire.ExternalRefNode{Kind: assistantwire.ExternalRefKind(kind), ID: assistantwire.ExternalRefID(id)}
}

// ExternalInboxTag reads a connector's structured attribute.
func ExternalInboxTag(tags []connector.Tag, key string) string {
	for _, tag := range tags {
		if tag.Key == key {
			return tag.Value
		}
	}
	return ""
}
