// Package codebasehost reads merge requests on Codebase-style forges a manager.json names.
//
// A Codebase-style forge exposes the GitLab v4 merge-request route and JSON shapes, but authenticates the read with
// the X-Code-User-JWT header instead of PRIVATE-TOKEN, and keeps the classic /merge_requests/:iid path without
// GitLab's /-/ separator. It is configured per instance, never assumed for a public default host:
//
//	"codebase": {"instances": [{"instance_url": "https://codebase.example.com", "token_file": "~/.persona/codebase.token"}]}
//
// token_file (read at each call, never logged or shown to a model) holds either a raw token or a Codebase CLI
// config.json whose userJwt field is the token. With no token_file, CODEBASE_CLI_USER_JWT is used; without either the
// read fails with ErrTokenMissing rather than sending an unauthenticated request. A private-network instance also needs
// its repository_trusted_targets entry, as a GitLab instance does.
//
//persona:layer application
package codebasehost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// repositoryManagerConfig is the repository sections of manager.json the reader needs.
type repositoryManagerConfig struct {
	Targets []repository.TrustedTarget `json:"repository_trusted_targets"`
	GitHub  struct {
		Proxy string `json:"proxy"`
	} `json:"github"`
	Codebase struct {
		Instances []codebaseInstance `json:"instances"`
	} `json:"codebase"`
}

// codebaseInstance is one Codebase-style instance manager.json names, and the file its token is in.
type codebaseInstance struct {
	InstanceURL string `json:"instance_url"`
	TokenFile   string `json:"token_file"`
}

var (
	errRepositoryConfig = errors.New("manager.json cannot be read")
	// ErrTokenUnreadable is a read's error when its instance's token_file cannot be read.
	ErrTokenUnreadable = fmt.Errorf("%w: its token_file cannot be read", repository.ErrCredentialsMissing)
	// ErrTokenMissing is a read's error when no token is configured for the instance.
	ErrTokenMissing = fmt.Errorf("%w: no Codebase token is configured", repository.ErrCredentialsMissing)
)

// readRepositoryConfig reads the repository sections of the manager.json at path; none without one (path "").
func readRepositoryConfig(path string) (repositoryManagerConfig, error) {
	var cfg repositoryManagerConfig
	if path == "" {
		return cfg, nil
	}
	raw, err := managerconf.ReadFile(path)
	if err != nil || raw != nil && (len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &cfg) != nil) {
		return cfg, errRepositoryConfig
	}
	return cfg, nil
}

func (c repositoryManagerConfig) checker() repository.Checker {
	return repository.Checker{TrustedTargets: c.Targets, GitHubProxy: c.GitHub.Proxy}
}

// ReviewFunc reads a Codebase merge request with token in place of the API (tests only).
type ReviewFunc func(ctx context.Context, id repository.Identity, link repository.TaskLink,
	token string) (repository.ReviewStatus, error)

// For is the built-in reader for host when it is an https instance the manager.json at configPath names. Unlike
// gitlabhost there is no public default host: every Codebase-style instance is operator-configured. Each read asks
// review for a ReviewFunc; a nil review, or a nil answer, reads the API.
func For(host, configPath string, review func() ReviewFunc) (deliveryverify.PRHost, bool) {
	cfg, err := readRepositoryConfig(configPath)
	if err != nil {
		cfg = repositoryManagerConfig{}
	}
	for _, inst := range cfg.Codebase.Instances {
		u, err := url.Parse(inst.InstanceURL)
		if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), host) {
			continue
		}
		return codebaseHost{cfg: cfg, review: review, instance: strings.TrimRight(inst.InstanceURL, "/"),
			tokenFile: inst.TokenFile}, true
	}
	return nil, false
}

// codebaseHost reads merge requests with the guarded CodebaseReview transport.
type codebaseHost struct {
	cfg       repositoryManagerConfig
	review    func() ReviewFunc
	instance  string // the named instance whose token this is
	tokenFile string
}

func (codebaseHost) Name() string { return "Codebase" }

func (c codebaseHost) ReviewStatus(ctx context.Context, link string) (repository.ReviewStatus, error) {
	id, l, err := repository.ParseTaskLink(link)
	if err != nil || id.Provider != repository.Generic || l.Kind != "pull_request" {
		return repository.ReviewStatus{}, repository.ErrNotReviewRequest
	}
	if !strings.EqualFold(id.InstanceURL, c.instance) {
		return repository.ReviewStatus{}, errors.New("the address is not on the instance manager.json names")
	}
	token, err := c.token()
	if err != nil {
		return repository.ReviewStatus{}, err
	}
	if c.review != nil {
		if read := c.review(); read != nil {
			return read(ctx, id, l, token)
		}
	}
	return c.cfg.checker().CodebaseReview(ctx, id, l, token)
}

// token resolves the credential: token_file (raw token or a CLI config.json userJwt), then CODEBASE_CLI_USER_JWT.
func (c codebaseHost) token() (string, error) {
	if c.tokenFile != "" {
		return readTokenFile(c.tokenFile)
	}
	if token := strings.TrimSpace(os.Getenv("CODEBASE_CLI_USER_JWT")); token != "" {
		return token, nil
	}
	return "", fmt.Errorf("%w: set codebase.instances[].token_file or CODEBASE_CLI_USER_JWT", ErrTokenMissing)
}

// readTokenFile reads a raw token file or a Codebase CLI config.json carrying userJwt. The token is returned only to
// the API call; callers never log it.
func readTokenFile(path string) (string, error) {
	raw, err := os.ReadFile(knowledge.ExpandHome(path))
	if err != nil {
		return "", ErrTokenUnreadable
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return "", fmt.Errorf("%w: the token file is empty", repository.ErrCredentialsMissing)
	}
	if !strings.HasPrefix(text, "{") {
		return text, nil
	}
	var cliConfig struct {
		UserJWT string `json:"userJwt"`
	}
	if json.Unmarshal(raw, &cliConfig) != nil || strings.TrimSpace(cliConfig.UserJWT) == "" {
		return "", fmt.Errorf("%w: the token file has no userJwt field", repository.ErrCredentialsMissing)
	}
	return strings.TrimSpace(cliConfig.UserJWT), nil
}
