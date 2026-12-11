package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Delivery evidence is read-only and opt-in. The manager never sends a command: a repository matches one fixed
// executable registered in the node-local file named by PERSONA_DELIVERY_VERIFIER_CONFIG.
const deliveryVerifierConfigEnv = "PERSONA_DELIVERY_VERIFIER_CONFIG"

const (
	deliveryVerifierTimeout = 15 * time.Second
	deliveryVerifierOutput  = 4 << 10
)

type deliveryVerifierRegistry struct {
	dir       string
	verifiers []deliveryVerifier
}

type deliveryVerifier struct {
	repository string
	command    []string
	timeout    time.Duration
}

type deliveryVerifierConfig struct {
	Version   int                     `json:"version"`
	Verifiers []deliveryVerifierEntry `json:"verifiers"`
}

type deliveryVerifierEntry struct {
	Repository     string   `json:"repository"`
	Command        []string `json:"command"`
	TimeoutSeconds int      `json:"timeout_seconds"`
}

func loadDeliveryVerifierRegistryFromEnv() (*deliveryVerifierRegistry, error) {
	path := strings.TrimSpace(os.Getenv(deliveryVerifierConfigEnv))
	if path == "" {
		return nil, nil
	}
	return loadDeliveryVerifierRegistry(path)
}

func loadDeliveryVerifierRegistry(path string) (*deliveryVerifierRegistry, error) {
	if !externalAdapterPlatformSupported() {
		return nil, errors.New("trusted delivery verifier configuration is unavailable on this platform")
	}
	data, canonical, err := readExternalAdapterConfig(path)
	if err != nil {
		return nil, err
	}
	var config deliveryVerifierConfig
	if err := externalAdapterDecode(data, &config); err != nil || config.Version != 1 {
		return nil, errors.New("delivery verifier configuration must be version 1")
	}
	if len(config.Verifiers) == 0 {
		return nil, nil
	}
	reg := &deliveryVerifierRegistry{dir: filepath.Dir(canonical)}
	for i, entry := range config.Verifiers {
		repository := normalizeDeliveryRepository(entry.Repository)
		if repository == "" {
			return nil, fmt.Errorf("verifier %d has an invalid repository", i+1)
		}
		if len(entry.Command) == 0 || len(entry.Command) > 32 {
			return nil, fmt.Errorf("verifier %d has an invalid command", i+1)
		}
		program, err := repoAdapterProgram(entry.Command[0])
		if err != nil {
			return nil, fmt.Errorf("verifier %d executable is not trusted", i+1)
		}
		timeout := deliveryVerifierTimeout
		if entry.TimeoutSeconds != 0 {
			if entry.TimeoutSeconds < 1 || entry.TimeoutSeconds > 30 {
				return nil, fmt.Errorf("verifier %d timeout must be 1..30 seconds", i+1)
			}
			timeout = time.Duration(entry.TimeoutSeconds) * time.Second
		}
		reg.verifiers = append(reg.verifiers, deliveryVerifier{
			repository: repository, command: append([]string{program}, entry.Command[1:]...), timeout: timeout,
		})
	}
	return reg, nil
}

func normalizeDeliveryRepository(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" || strings.ContainsAny(raw, "?#\r\n\t ") {
		return ""
	}
	if strings.Contains(raw, "://") {
		raw = strings.TrimPrefix(raw, "https://")
		raw = strings.TrimPrefix(raw, "http://")
	}
	raw = strings.Trim(raw, "/")
	parts := strings.Split(raw, "/")
	if len(parts) < 2 {
		return ""
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return ""
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r)) {
				return ""
			}
		}
	}
	return raw
}

func (r *deliveryVerifierRegistry) match(repository string) *deliveryVerifier {
	if r == nil {
		return nil
	}
	requested := normalizeDeliveryRepository(repository)
	if requested == "" {
		return nil
	}
	for i := range r.verifiers {
		configured := r.verifiers[i].repository
		if configured == requested || strings.HasSuffix(requested, "/"+configured) || strings.HasSuffix(configured, "/"+requested) {
			return &r.verifiers[i]
		}
	}
	return nil
}

func init() {
	nodeRPC(repositorywire.MethodDeliveryGateStatus, (*Node).deliveryGateStatus)
	nodeRPC(repositorywire.MethodDeliveryCommitExists, (*Node).deliveryCommitExists)
}

func (n *Node) deliveryGateStatus(ctx context.Context, p repositorywire.DeliveryEvidenceParams) (repositorywire.DeliveryGateStatusResult, error) {
	sha := strings.ToLower(strings.TrimSpace(string(p.Commit)))
	if !fullDeliverySHA(sha) {
		return repositorywire.DeliveryGateStatusResult{}, &rpc.Error{Code: "invalid_params", Message: "commit must be a full 40-character SHA-1"}
	}
	verifier := n.deliveryVerifiers.match(p.Repository)
	if verifier == nil {
		return repositorywire.DeliveryGateStatusResult{}, &rpc.Error{Code: "not_configured", Message: "no delivery gate verifier is configured for this repository"}
	}
	return verifier.run(ctx, n.deliveryVerifiers.dir, p.Repository, sha)
}

func (v *deliveryVerifier) run(parent context.Context, dir, repository, sha string) (repositorywire.DeliveryGateStatusResult, error) {
	var out repositorywire.DeliveryGateStatusResult
	input, err := marshalDeliveryVerifierInput(repository, sha)
	if err != nil {
		return out, err
	}
	program, err := repoAdapterProgram(v.command[0])
	if err != nil {
		return out, errors.New("delivery gate verifier executable is unavailable")
	}
	ctx, cancel := context.WithTimeout(parent, v.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, v.command[1:]...)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(append(input, '\n'))
	cmd.SysProcAttr = osproc.GroupAttr()
	cmd.Cancel = func() error { return osproc.StopGroup(cmd.Process.Pid, true) }
	cmd.WaitDelay = externalAdapterPipeGrace
	stdout := &externalAdapterBuffer{limit: 64 << 10, cancel: cancel}
	stderr := &externalAdapterBuffer{limit: externalAdapterStderrLimit}
	defer func() { clear(stderr.data) }()
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		return out, errors.New("delivery gate verifier could not start")
	}
	waitErr := cmd.Wait()
	_ = osproc.SweepGroup(cmd.Process.Pid, externalAdapterGroupSweep)
	switch {
	case stdout.overflow:
		return out, errors.New("delivery gate verifier returned too much output")
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return out, errors.New("delivery gate verifier timed out")
	case ctx.Err() != nil:
		return out, errors.New("delivery gate verifier was canceled")
	case waitErr != nil:
		return out, errors.New("delivery gate verifier exited unsuccessfully")
	}
	var answer struct {
		State   repositorywire.DeliveryGateState `json:"state"`
		Summary string                           `json:"summary"`
		Output  string                           `json:"output"`
		URL     string                           `json:"url"`
	}
	if externalAdapterDecode(stdout.data, &answer) != nil || !answer.State.Valid() {
		return out, errors.New("delivery gate verifier returned an invalid response")
	}
	out.State = answer.State
	out.Summary = clipDeliveryText(answer.Summary, 300)
	out.Output = clipDeliveryText(answer.Output, deliveryVerifierOutput)
	out.URL = answer.URL
	out.Verifier = filepath.Base(program)
	return out, nil
}

func marshalDeliveryVerifierInput(repository, sha string) ([]byte, error) {
	return json.Marshal(struct {
		Version    int    `json:"version"`
		Repository string `json:"repository"`
		Commit     string `json:"commit"`
	}{Version: 1, Repository: repository, Commit: sha})
}

func (n *Node) deliveryCommitExists(ctx context.Context, p repositorywire.DeliveryEvidenceParams) (repositorywire.DeliveryCommitExistsResult, error) {
	var out repositorywire.DeliveryCommitExistsResult
	sha := strings.ToLower(strings.TrimSpace(string(p.Commit)))
	if !deliverySHAPrefix(sha) {
		return out, &rpc.Error{Code: "invalid_params", Message: "commit must be 7 to 40 hexadecimal characters"}
	}
	dir, err := n.gitDir(p.Cwd)
	if err != nil || strings.TrimSpace(p.Cwd) == "" {
		return out, &rpc.Error{Code: "invalid_params", Message: "a task checkout is required"}
	}
	rootText, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return out, errors.New("the task checkout is not a readable Git repository")
	}
	root := strings.TrimSpace(rootText)
	if origin, err := git(ctx, root, "config", "--get", "remote.origin.url"); err == nil {
		out.Origin = canonicalGitOrigin(strings.TrimSpace(origin), root)
		if out.Origin != "" && normalizeDeliveryRepository(p.Repository) != "" &&
			!deliveryOriginMatches(out.Origin, p.Repository) {
			return out, &rpc.Error{Code: "repository_mismatch", Message: "the task checkout belongs to a different repository"}
		}
	}
	if _, err := git(ctx, root, "cat-file", "-e", sha+"^{commit}"); err != nil {
		if gitMissingObject(err) {
			return out, nil
		}
		return out, errors.New("the commit could not be read from the task checkout")
	}
	out.Exists = true
	if full, err := git(ctx, root, "rev-parse", sha+"^{commit}"); err == nil {
		out.FullSHA = repositorywire.CommitOID(strings.TrimSpace(full))
	}
	if head, err := git(ctx, root, "rev-parse", "HEAD"); err == nil {
		out.HeadSHA = repositorywire.CommitOID(strings.TrimSpace(head))
	}
	return out, nil
}

func deliveryOriginMatches(origin, repository string) bool {
	origin = strings.ToLower(strings.TrimSuffix(origin, ".git"))
	requested := normalizeDeliveryRepository(repository)
	return requested != "" && (origin == requested || strings.HasSuffix(origin, "/"+requested) || strings.HasSuffix(origin, ":"+requested))
}

func gitMissingObject(err error) bool {
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "not a valid object name") || strings.Contains(text, "could not get object info") ||
		strings.Contains(text, "bad object") || strings.Contains(text, "missing object")
}

func fullDeliverySHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, r := range s {
		if !unicode.Is(unicode.Hex_Digit, r) {
			return false
		}
	}
	return true
}

func deliverySHAPrefix(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for _, r := range s {
		if !unicode.Is(unicode.Hex_Digit, r) {
			return false
		}
	}
	return true
}

func clipDeliveryText(s string, limit int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return s
}
