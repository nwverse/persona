package assistant

import (
	"cmp"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const repositoryTaskLinkPrefix = "repo_link:"

func repositoryTaskLinkRecord(row repository.TaskRepository, link repository.TaskLink, todo Todo) assistantwire.TaskLinkRecord {
	identity := row.SourceSnapshot.Identity
	provider := identity.Provider
	if provider != repository.GitHub && provider != repository.GitLab {
		provider = "repository"
	}
	kind := "issue"
	if link.Kind == "pull_request" {
		kind = "pr"
		if provider == repository.GitLab {
			kind = "mr"
		}
	}
	role, _ := repository.NormalizeLinkRole(link.Role)
	ref := identity.Path + "#" + link.Number
	out := assistantwire.TaskLinkRecord{
		ID:          assistantwire.TaskLinkID(repositoryTaskLinkPrefix + link.Kind + ":" + link.Number + ":" + row.RepoID),
		Kind:        assistantwire.TaskLinkKind(provider + "_" + kind),
		ExternalRef: ref, SourceExtension: "repository", Role: assistantwire.TaskLinkRole(role),
		Label: cmp.Or(link.Title, ref), URL: link.CanonicalURL,
	}
	if link.Kind == "pull_request" && role == repository.LinkRoleDelivery {
		out.DeliveryState = observedRepositoryTaskLinkState(todo, link.CanonicalURL)
	}
	return out
}

func observedRepositoryTaskLinkState(todo Todo, raw string) assistantwire.TaskLinkDeliveryState {
	key := normalizeRepoGateURL(raw)
	state := ""
	if todo.PRStatus != nil && normalizeRepoGateURL(todo.PRStatus.URL) == key {
		state = todo.PRStatus.State
	} else {
		for _, pr := range todo.OtherPRs {
			if normalizeRepoGateURL(pr.URL) == key {
				state = pr.State
				break
			}
		}
	}
	switch state {
	case "open", "closed", "merged":
		return assistantwire.TaskLinkDeliveryState(state)
	default:
		return ""
	}
}

// parseTaskRepositoryURL accepts repository URLs copied from a browser. Validate the original
// address too if query, fragment, or trailing slash normalization changed it.
func parseTaskRepositoryURL(raw string) (repository.Identity, repository.TaskLink, bool) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.RawPath != "" {
		return repository.Identity{}, repository.TaskLink{}, false
	}
	u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = "", "", "", false
	u.Path = strings.TrimSuffix(u.Path, "/")
	canonicalInput := u.String()
	identity, link, err := repository.ParseTaskLink(canonicalInput)
	if err == nil && canonicalInput != raw {
		_, err = repository.Parse(raw, identity.Provider)
	}
	return identity, link, err == nil
}

func taskLinkURLKey(raw string) string {
	if _, link, ok := parseTaskRepositoryURL(raw); ok {
		return link.CanonicalURL
	}
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	u.Host = strings.ToLower(u.Host)
	if port := u.Port(); u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
		u.Host = strings.TrimSuffix(u.Host, ":"+port)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String()
}
