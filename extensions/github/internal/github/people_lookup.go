package github

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	peoplePositiveTTL   = 10 * time.Minute
	peopleNegativeTTL   = 2 * time.Minute
	peopleCacheMax      = 512
	peopleBatchMax      = 30
	peopleMaxConcurrent = 5
	peopleBatchBudget   = 2500 * time.Millisecond
)

// githubLoginRE matches GitHub's login syntax: 1–39 ASCII alphanumerics or single internal hyphens.
var githubLoginRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)

type githubUserProfile struct {
	Login     string `json:"login"`
	Type      string `json:"type"`
	Name      string `json:"name"`
	Company   string `json:"company"`
	Location  string `json:"location"`
	Bio       string `json:"bio"`
	Blog      string `json:"blog"`
	Email     string `json:"email"`
	AvatarURL string `json:"avatar_url"`
	HTMLURL   string `json:"html_url"`
	Followers int    `json:"followers"`
	Repos     int    `json:"public_repos"`
}

type peopleCacheEntry struct {
	profile *githubUserProfile
	expires time.Time
}

type peopleCache struct {
	mu      sync.Mutex
	gen     uint64
	entries map[string]peopleCacheEntry
}

func (c *Connector) syncPeopleCacheGenLocked() {
	cur := c.authGeneration()
	if c.people.gen != cur {
		c.people.entries = nil
		c.people.gen = cur
	}
}

// ParseGitHubPersonQuery extracts an exact GitHub login candidate from a raw query
// ("@octocat", "octocat", "github:octocat", "gh:octocat", "persona://person/octocat",
// or "persona://person/github/octocat").
// Returns (login, explicit, ok): explicit is true when the query carries explicit person intent
// (a persona://person/... URI, a GitHub source prefix, or a leading "@" mention) and false for
// bare tokens such as "octocat".
// Returns ("", false, false) for anything that is not a strict GitHub login.
func ParseGitHubPersonQuery(raw string) (string, bool, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false, false
	}
	explicit := false
	if _, ok := strings.CutPrefix(strings.ToLower(s), "persona://person/"); ok {
		origRest := s[len("persona://person/"):]
		prefix, id, hasSlash := strings.Cut(origRest, "/")
		if hasSlash {
			if strings.ToLower(prefix) != "github" && strings.ToLower(prefix) != "gh" {
				return "", false, false
			}
			s = strings.TrimSpace(id)
		} else {
			// Source-less explicit persona://person/<login> links still carry explicit person intent.
			s = strings.TrimSpace(origRest)
		}
		explicit = true
	} else if idx := strings.IndexByte(s, ':'); idx > 0 {
		prefix := strings.ToLower(s[:idx])
		if prefix != "github" && prefix != "gh" {
			return "", false, false
		}
		explicit = true
		s = strings.TrimSpace(s[idx+1:])
	}
	if strings.HasPrefix(s, "@") {
		explicit = true
		s = strings.TrimPrefix(s, "@")
	}
	if !githubLoginRE.MatchString(s) {
		return "", false, false
	}
	return s, explicit, true
}

// ResolvePeople implements the people_lookup.resolve RPC contract for GitHub logins.
// Only exact, unambiguous GitHub users (not organizations or bots) are returned, and only
// queries with explicit person intent (a GitHub source prefix or leading "@") are resolved
// so bare technical words in inline code never trigger global /users/{login} lookups.
// Uncached logins are fetched with bounded concurrency inside a soft deadline so a cold multi-person
// batch returns completed matches instead of exceeding the manager timeout and losing everything.
func (c *Connector) ResolvePeople(ctx context.Context, params wire.PeopleLookupResolveParams) (wire.PeopleLookupResolveResult, error) {
	if len(params.Queries) == 0 {
		return wire.PeopleLookupResolveResult{Matches: []wire.PeopleLookupMatch{}}, nil
	}
	type queryItem struct {
		raw   string
		login string
		key   string
	}
	limit := min(len(params.Queries), peopleBatchMax)
	items := make([]queryItem, 0, limit)
	seen := make(map[string]bool, limit)
	uniqueLogins := make(map[string]string, limit) // lower(login) -> login
	for _, raw := range params.Queries[:limit] {
		if seen[raw] {
			continue
		}
		seen[raw] = true
		login, explicit, ok := ParseGitHubPersonQuery(raw)
		if !ok || !explicit {
			continue
		}
		key := strings.ToLower(login)
		items = append(items, queryItem{raw: raw, login: login, key: key})
		if _, exists := uniqueLogins[key]; !exists {
			uniqueLogins[key] = login
		}
	}
	if len(items) == 0 {
		return wire.PeopleLookupResolveResult{Matches: []wire.PeopleLookupMatch{}}, nil
	}

	profiles := make(map[string]*githubUserProfile, len(uniqueLogins))
	var uncached []string
	now := c.clockNow()
	c.people.mu.Lock()
	c.syncPeopleCacheGenLocked()
	for key, login := range uniqueLogins {
		if entry, ok := c.people.entries[key]; ok && now.Before(entry.expires) {
			if entry.profile != nil {
				profiles[key] = entry.profile
			}
			continue
		}
		uncached = append(uncached, login)
	}
	c.people.mu.Unlock()

	if len(uncached) > 0 {
		budget := peopleBatchBudget
		if dl, ok := ctx.Deadline(); ok {
			if remain := time.Until(dl) - 250*time.Millisecond; remain > 0 && remain < budget {
				budget = remain
			}
		}
		batchCtx, cancel := context.WithTimeout(ctx, budget)
		defer cancel()

		var (
			mu  sync.Mutex
			wg  sync.WaitGroup
			sem = make(chan struct{}, peopleMaxConcurrent)
		)
	loop:
		for _, login := range uncached {
			if batchCtx.Err() != nil {
				break
			}
			select {
			case sem <- struct{}{}:
			case <-batchCtx.Done():
				break loop
			}
			if batchCtx.Err() != nil {
				<-sem
				break
			}
			wg.Add(1)
			go func(login string) {
				defer wg.Done()
				defer func() { <-sem }()
				if profile, found := c.lookupGitHubUser(batchCtx, login); found && profile != nil {
					mu.Lock()
					profiles[strings.ToLower(login)] = profile
					mu.Unlock()
				}
			}(login)
		}
		wg.Wait()
	}

	matches := make([]wire.PeopleLookupMatch, 0, len(items))
	for _, it := range items {
		if profile := profiles[it.key]; profile != nil {
			matches = append(matches, c.githubUserToMatch(it.raw, profile, params.UILang))
		}
	}
	return wire.PeopleLookupResolveResult{Matches: matches}, nil
}

// PeopleCard implements the people_lookup.card RPC contract for one GitHub login.
// Bare login IDs (e.g. "octocat") are accepted because card lookups always target an
// already-resolved GitHub person ID.
func (c *Connector) PeopleCard(ctx context.Context, params wire.PeopleLookupCardParams) (wire.PeopleLookupCardResult, error) {
	login, _, ok := ParseGitHubPersonQuery(params.ID.String())
	if !ok {
		return wire.PeopleLookupCardResult{Found: false}, nil
	}
	profile, found := c.lookupGitHubUser(ctx, login)
	if !found || profile == nil {
		return wire.PeopleLookupCardResult{Found: false}, nil
	}
	return c.githubUserToCard(profile, params.UILang), nil
}

func (c *Connector) lookupGitHubUser(ctx context.Context, login string) (*githubUserProfile, bool) {
	key := strings.ToLower(login)
	now := c.clockNow()

	c.people.mu.Lock()
	c.syncPeopleCacheGenLocked()
	if entry, ok := c.people.entries[key]; ok && now.Before(entry.expires) {
		c.people.mu.Unlock()
		return entry.profile, entry.profile != nil
	}
	c.people.mu.Unlock()

	if !c.limitedUntil(now).IsZero() {
		return nil, false
	}

	var u githubUserProfile
	code, _, gen, err := c.requestWithGen(ctx, http.MethodGet, "/users/"+url.PathEscape(login), nil, nil, &u, nil)
	if err != nil {
		if code == http.StatusNotFound {
			c.storePeopleCache(gen, key, nil, peopleNegativeTTL)
		}
		return nil, false
	}
	if u.Login == "" || !strings.EqualFold(u.Login, login) {
		c.storePeopleCache(gen, key, nil, peopleNegativeTTL)
		return nil, false
	}
	if u.Type != "" && !strings.EqualFold(u.Type, "User") {
		c.storePeopleCache(gen, key, nil, peopleNegativeTTL)
		return nil, false
	}
	c.storePeopleCache(gen, key, &u, peoplePositiveTTL)
	return &u, true
}

func (c *Connector) storePeopleCache(gen uint64, key string, profile *githubUserProfile, ttl time.Duration) {
	now := c.clockNow()
	c.people.mu.Lock()
	defer c.people.mu.Unlock()
	c.syncPeopleCacheGenLocked()
	if gen != 0 && c.people.gen != gen {
		return
	}
	if c.people.entries == nil || len(c.people.entries) >= peopleCacheMax {
		c.people.entries = map[string]peopleCacheEntry{}
	}
	c.people.entries[key] = peopleCacheEntry{profile: profile, expires: now.Add(ttl)}
}

func (c *Connector) clockNow() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

type githubPeopleLabels struct {
	bio        string
	company    string
	location   string
	email      string
	stats      func(repos, followers int) string
	copyHandle string
}

func githubLabelsForLang(uiLang string) githubPeopleLabels {
	low := strings.ToLower(strings.TrimSpace(uiLang))
	switch {
	case strings.HasPrefix(low, "zh"):
		return githubPeopleLabels{
			bio:      "简介",
			company:  "公司",
			location: "地点",
			email:    "邮箱",
			stats: func(repos, followers int) string {
				return fmt.Sprintf("%d 个仓库 · %d 位关注者", repos, followers)
			},
			copyHandle: "复制用户名",
		}
	case strings.HasPrefix(low, "ja"):
		return githubPeopleLabels{
			bio:      "自己紹介",
			company:  "所属",
			location: "所在地",
			email:    "メール",
			stats: func(repos, followers int) string {
				return fmt.Sprintf("%d リポジトリ · %d フォロワー", repos, followers)
			},
			copyHandle: "ハンドルをコピー",
		}
	default:
		return githubPeopleLabels{
			bio:      "Bio",
			company:  "Company",
			location: "Location",
			email:    "Email",
			stats: func(repos, followers int) string {
				return fmt.Sprintf("%d repos · %d followers", repos, followers)
			},
			copyHandle: "Copy handle",
		}
	}
}

func (c *Connector) githubUserToMatch(query string, u *githubUserProfile, uiLang string) wire.PeopleLookupMatch {
	displayName := cmp.Or(strings.TrimSpace(u.Name), u.Login)
	profileURL := githubProfileURL(c.cfg.host(), u)
	avatar := c.avatarRef(u.Login, u.AvatarURL)
	subtitle := githubUserSubtitle(u)
	labels := githubLabelsForLang(uiLang)
	return wire.PeopleLookupMatch{
		Query:       query,
		ID:          wire.PeopleLookupPersonID(u.Login),
		Name:        displayName,
		Handle:      "@" + u.Login,
		Subtitle:    subtitle,
		AvatarRef:   avatar,
		URL:         profileURL,
		SourceLabel: "GitHub",
		CardFields:  githubUserFields(u, 4, labels),
		Actions:     githubUserActions(u, profileURL, labels),
		HasCard:     true,
	}
}

func (c *Connector) githubUserToCard(u *githubUserProfile, uiLang string) wire.PeopleLookupCardResult {
	displayName := cmp.Or(strings.TrimSpace(u.Name), u.Login)
	profileURL := githubProfileURL(c.cfg.host(), u)
	avatar := c.avatarRef(u.Login, u.AvatarURL)
	labels := githubLabelsForLang(uiLang)
	return wire.PeopleLookupCardResult{
		Found:       true,
		ID:          wire.PeopleLookupPersonID(u.Login),
		Name:        displayName,
		Handle:      "@" + u.Login,
		Subtitle:    githubUserSubtitle(u),
		AvatarRef:   avatar,
		URL:         profileURL,
		SourceLabel: "GitHub",
		CardFields:  githubUserFields(u, 8, labels),
		Actions:     githubUserActions(u, profileURL, labels),
	}
}

func githubProfileURL(host string, u *githubUserProfile) string {
	if strings.HasPrefix(u.HTMLURL, "https://") {
		return u.HTMLURL
	}
	return fmt.Sprintf("https://%s/%s", cmp.Or(host, "github.com"), url.PathEscape(u.Login))
}

func githubUserSubtitle(u *githubUserProfile) string {
	var parts []string
	if company := strings.TrimSpace(u.Company); company != "" {
		parts = append(parts, company)
	}
	if location := strings.TrimSpace(u.Location); location != "" {
		parts = append(parts, location)
	}
	return strings.Join(parts, " · ")
}

func githubUserFields(u *githubUserProfile, limit int, labels githubPeopleLabels) []wire.PeopleLookupField {
	var fields []wire.PeopleLookupField
	add := func(label, value string) {
		value = strings.TrimSpace(value)
		if value == "" || len(fields) >= limit {
			return
		}
		fields = append(fields, wire.PeopleLookupField{Label: label, Value: value})
	}
	add(labels.bio, u.Bio)
	add(labels.company, u.Company)
	add(labels.location, u.Location)
	add(labels.email, u.Email)
	if u.Followers > 0 || u.Repos > 0 {
		add("GitHub", labels.stats(u.Repos, u.Followers))
	}
	return fields
}

func githubUserActions(u *githubUserProfile, profileURL string, labels githubPeopleLabels) []wire.PeopleLookupAction {
	var actions []wire.PeopleLookupAction
	if profileURL != "" {
		actions = append(actions, wire.PeopleLookupAction{
			Kind:  wire.PeopleLookupActionKindOpenURL,
			Label: "GitHub",
			URL:   profileURL,
		})
	}
	actions = append(actions, wire.PeopleLookupAction{
		Kind:  wire.PeopleLookupActionKindCopyID,
		Label: labels.copyHandle,
		Value: "@" + u.Login,
	})
	return actions
}
