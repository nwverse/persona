// Package gitlabhost is built-in GitLab, the code host the assistant reads a task's GitLab merge request with.
//
// Built-in GitLab (#11584) reads merge requests on gitlab.com and on the self-hosted instances manager.json names:
//
//	"gitlab": {"instances": [{"instance_url": "https://gitlab.example.com", "token_file": "~/.persona/gitlab.token"}]}
//
// token_file (0600, read at each call, never logged or shown to a model) holds a read_api token; without one only
// public projects answer. gitlab.com may have an entry too, for its token. An instance on a private network also
// needs its repository_trusted_targets entry, as a repository check does.
//
//persona:layer application
package gitlabhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// Config is what manager.json says about repositories.
type Config struct {
	Targets []repository.TrustedTarget `json:"repository_trusted_targets"`
	GitHub  struct {
		Proxy string `json:"proxy"`
	} `json:"github"`
	GitLab struct {
		Instances []Instance `json:"instances"`
	} `json:"gitlab"`
}

// Instance is a self-hosted GitLab manager.json names, and the file its token is in.
type Instance struct {
	InstanceURL string `json:"instance_url"`
	TokenFile   string `json:"token_file"`
}

var (
	// ErrRepositoryConfig is ReadConfig's error for a manager.json that cannot be read or parsed.
	ErrRepositoryConfig = errors.New("manager.json cannot be read")
	// ErrTokenUnreadable is a review read's error when its instance's token_file cannot be read.
	ErrTokenUnreadable = errors.New("its token_file cannot be read")
)

// ReadConfig reads the repository sections of the manager.json at path; none without one (path "").
func ReadConfig(path string) (Config, error) {
	var cfg Config
	if path == "" {
		return cfg, nil
	}
	raw, err := managerconf.ReadFile(path)
	if err != nil || raw != nil && (len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &cfg) != nil) {
		return cfg, ErrRepositoryConfig
	}
	return cfg, nil
}

// Checker is the repository checker of manager.json's trusted targets and GitHub proxy.
func (c Config) Checker() repository.Checker {
	return repository.Checker{TrustedTargets: c.Targets, GitHubProxy: c.GitHub.Proxy}
}

// ReviewFunc reads a GitLab merge request with token in place of the GitLab API (tests only).
type ReviewFunc func(ctx context.Context, id repository.Identity, link repository.TaskLink,
	token string) (repository.ReviewStatus, error)

// For is built-in GitLab for host when it is gitlab.com or an instance the manager.json at configPath names. Each
// read asks review for a ReviewFunc to read with; a nil review, or a nil answer, reads the GitLab API.
func For(host, configPath string, review func() ReviewFunc) (deliveryverify.PRHost, bool) {
	cfg, err := ReadConfig(configPath)
	if err != nil {
		cfg = Config{}
	}
	h := gitlabHost{cfg: cfg, review: review}
	for _, inst := range cfg.GitLab.Instances {
		if u, err := url.Parse(inst.InstanceURL); err == nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), host) {
			h.instance, h.tokenFile = strings.TrimRight(inst.InstanceURL, "/"), inst.TokenFile
			return h, true
		}
	}
	return h, host == "gitlab.com"
}

// gitlabHost reads merge requests with the GitLab API (repository.Checker.GitLabReview).
type gitlabHost struct {
	cfg       Config
	review    func() ReviewFunc
	instance  string // the named instance whose token this is; "" for gitlab.com without an entry
	tokenFile string
}

func (gitlabHost) Name() string { return "GitLab" }

func (g gitlabHost) ReviewStatus(ctx context.Context, link string) (repository.ReviewStatus, error) {
	id, l, err := repository.ParseTaskLink(link)
	if err != nil || id.Provider != repository.GitLab || l.Kind != "pull_request" {
		return repository.ReviewStatus{}, repository.ErrNotReviewRequest
	}
	token := ""
	if g.tokenFile != "" && !strings.EqualFold(id.InstanceURL, g.instance) {
		return repository.ReviewStatus{}, errors.New("the address is not on the instance manager.json names")
	}
	if g.tokenFile != "" {
		raw, err := os.ReadFile(knowledge.ExpandHome(g.tokenFile))
		if err != nil {
			return repository.ReviewStatus{}, ErrTokenUnreadable
		}
		token = strings.TrimSpace(string(raw))
	}
	if g.review != nil {
		if read := g.review(); read != nil {
			return read(ctx, id, l, token)
		}
	}
	return g.cfg.Checker().GitLabReview(ctx, id, l, token)
}
