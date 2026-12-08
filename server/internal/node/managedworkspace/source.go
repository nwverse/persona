package managedworkspace

import (
	"net/url"
	"path/filepath"
	"strings"
	"unicode"

	repository "github.com/nwverse/persona/server/internal/repositorywire"
)

// SourceAllowed checks a frozen source without requiring its provider to still be installed.
func SourceAllowed(identity repository.Identity, cloneURL string, localAllowed func(string) bool) bool {
	if cloneURL == "" || len(cloneURL) > 4096 || strings.ContainsFunc(cloneURL, unicode.IsControl) {
		return false
	}
	if repository.IsCustomProvider(identity.Provider) {
		u, err := url.Parse(identity.InstanceURL)
		if err != nil || u.Hostname() == "" {
			return false
		}
		checked, err := repository.CheckParseAnswer(repository.ProviderInfo{ID: identity.Provider, Hosts: []string{u.Hostname()}},
			repository.ParseAnswer{InstanceURL: identity.InstanceURL, Path: identity.Path, CanonicalURL: identity.CanonicalURL})
		if err != nil || checked.Identity != identity {
			return false
		}
	} else {
		parsed, err := repository.Parse(identity.CanonicalURL, identity.Provider)
		if err != nil || parsed != identity {
			return false
		}
	}
	local := cloneURL
	if strings.HasPrefix(cloneURL, "file://") {
		u, err := url.Parse(cloneURL)
		if err != nil || u.Host != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return false
		}
		local = u.Path
	}
	if filepath.IsAbs(local) {
		return localAllowed(local)
	}
	_, err := repository.CloneTransport(cloneURL, identity)
	return err == nil
}

// RequestedRemoteRef turns a normalized request into the ref to query upstream.
func RequestedRemoteRef(ref repository.RequestedRef) string {
	switch ref.Kind {
	case "default", "commit":
		return "HEAD"
	case "branch":
		return "refs/heads/" + strings.TrimPrefix(ref.Value, "refs/heads/")
	case "tag":
		return "refs/tags/" + strings.TrimPrefix(ref.Value, "refs/tags/")
	default:
		return ref.Value
	}
}

// ParseAdvertisement reads the requested ref and its object from ls-remote.
func ParseAdvertisement(listing, requested string) (ref, oid string) {
	ref = requested
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == requested {
			oid = fields[0]
		}
		if requested == "HEAD" && len(fields) == 3 && fields[0] == "ref:" && fields[2] == "HEAD" && strings.HasPrefix(fields[1], "refs/heads/") {
			ref = fields[1]
		}
	}
	return ref, oid
}
