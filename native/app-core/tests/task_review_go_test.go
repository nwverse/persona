// A go test -overlay probe for task_review_differential.mjs. Run the production
// validators without changing the manager, the node or the shared fixtures.
package runtimeextras_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

type repositoryProbe struct {
	Operation string `json:"operation"`
	Input     struct {
		repository.RequestedRef
		Provider string                 `json:"provider"`
		URL      string                 `json:"repository_url"`
		Links    json.RawMessage        `json:"links"`
		Saved    []repository.TaskLink  `json:"saved"`
		Alias    string                 `json:"alias"`
		Layout   repository.Layout      `json:"layout"`
		Count    int                    `json:"count"`
		Manager  string                 `json:"manager"`
		Todo     string                 `json:"todo_id"`
		Catalog  repository.Catalog     `json:"catalog"`
		Input    []repository.TaskInput `json:"input"`
		Selected []string               `json:"selected"`
		Revision int64                  `json:"snapshot_revision"`
	} `json:"input"`
}

func (p repositoryProbe) root() (repository.Identity, error) {
	in := p.Input
	if !repositorywire.IsCustomProvider(in.Provider) {
		return repository.Parse(in.URL, in.Provider)
	}
	u, err := url.Parse(in.URL)
	if err != nil {
		return repository.Identity{}, err
	}
	answer, err := repositorywire.CheckParseAnswer(repositorywire.ProviderInfo{ID: in.Provider, Hosts: []string{u.Hostname()}}, repositorywire.ParseAnswer{
		InstanceURL: u.Scheme + "://" + u.Host, Path: strings.TrimPrefix(u.Path, "/"), CanonicalURL: in.URL,
	})
	return answer.Identity, err
}

func (p repositoryProbe) result(t *testing.T) any {
	in := p.Input
	problem := func(err error) string { return strings.TrimPrefix(err.Error(), "task_repositories_") }
	switch p.Operation {
	case "identity":
		root, err := p.root()
		if err != nil {
			return nil
		}
		return root
	case "links":
		root, err := p.root()
		if err != nil {
			return map[string]any{"valid": false, "error": "invalid"}
		}
		var edits []repository.LinkInput
		if !repository.DecodeStrictBody(httptest.NewRecorder(), httptest.NewRequest("POST", "/", bytes.NewReader(in.Links)), &edits, 512<<10) {
			return map[string]any{"valid": false, "error": "invalid"}
		}
		// The manager supplies previously resolved links; the probe never asks a provider.
		for i, edit := range edits {
			byURL := edit.URL != "" && edit.Kind == "" && edit.Number == "" && repository.IsCustomProvider(root.Provider)
			byNumber := edit.URL == "" && (edit.Kind == "issue" || edit.Kind == "pull_request") && edit.Number != "" &&
				(root.Provider == repository.Generic || repository.IsCustomProvider(root.Provider))
			for _, kept := range in.Saved {
				if byURL && edit.URL == kept.CanonicalURL || byNumber && edit.Kind == kept.Kind && edit.Number == kept.Number {
					edits[i].Resolved = &repository.ResolvedLink{Source: repository.SourceSnapshot{Identity: root}, Link: kept}
					break
				}
			}
		}
		links, err := repository.NormalizeLinks(root, edits)
		if err != nil {
			if links != nil {
				t.Fatal("partial link result")
			}
			return map[string]any{"valid": false, "error": problem(err)}
		}
		return map[string]any{"valid": true, "links": links}
	case "alias":
		return repository.ValidateAlias(in.Alias) == nil
	case "layout":
		path, err := repository.RepositoryPath(in.Layout, in.Alias, in.Count)
		if err != nil {
			return nil
		}
		return path
	case "ref":
		ref, err := repository.NormalizeRef(in.RequestedRef)
		if err != nil {
			return nil
		}
		return ref
	case "snapshot":
		rows, err := repository.Bind(nil, in.Input, in.Catalog)
		if err != nil {
			return map[string]string{"error": problem(err)}
		}
		s, err := repository.Snapshot(in.Manager, in.Todo, in.Revision, rows, in.Selected)
		if err != nil {
			return map[string]string{"error": problem(err)}
		}
		payload, err := json.Marshal(struct {
			Schema  int                                `json:"schema_version"`
			Manager string                             `json:"manager"`
			Todo    string                             `json:"todo_id"`
			Repos   []repository.PreparationRepository `json:"repositories"`
		}{s.SchemaVersion, s.Manager, s.TodoID, s.Repositories})
		if err != nil {
			t.Fatal(err)
		}
		return map[string]any{"snapshot_revision": s.Revision, "canonical_snapshot_payload": string(payload), "snapshot_digest": s.Digest}
	default:
		t.Fatalf("unknown repository operation %q", p.Operation)
		return nil
	}
}

func TestNativeTaskReview(t *testing.T) {
	type layer struct{ Policy, Style string }
	var corpus struct {
		Repositories []repositoryProbe
		Reviews      []struct {
			Interaction proto.Interaction
			Resolution  *proto.Resolution
		}
		Rotations []struct {
			Running, Sending layer
			Carries          bool `json:"carries_policy"`
			Caps             struct {
				Rotates bool `json:"supervision_policy_rotates"`
			}
		}
	}
	dir := os.Getenv("PERSONA_TASK_REVIEW_DIR")
	raw, err := os.ReadFile(filepath.Join(dir, "input.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	var repos, rotations []any
	var resolutions []*proto.Resolution
	for _, probe := range corpus.Repositories {
		repos = append(repos, probe.result(t))
	}
	// The Go side checks the wire, not the UI: each actual Swift submission must
	// round-trip with a nonempty answer for each original question.
	for i, probe := range corpus.Reviews {
		ix, r := probe.Interaction, probe.Resolution
		if ix.ID == "" || ix.Kind != proto.IxQuestion {
			t.Fatalf("invalid interaction %d", i)
		}
		if r != nil {
			if len(r.Answers) != len(ix.Questions) {
				t.Fatalf("partial resolution %d", i)
			}
			for _, q := range ix.Questions {
				if r.Answers[q.Question] == "" {
					t.Fatalf("missing answer %d", i)
				}
			}
		}
		resolutions = append(resolutions, r)
	}
	for _, probe := range corpus.Rotations {
		running := nodeassistant.JoinInstructionRemainderAndPolicy(probe.Running.Policy, probe.Running.Style)
		sending := nodeassistant.JoinInstructionRemainderAndPolicy(probe.Sending.Policy, probe.Sending.Style)
		rotates := runtimeextras.PolicyRotates(probe.Caps.Rotates, probe.Carries, sending, running)
		rotations = append(rotations, map[string]any{"running_text": running, "sending_text": sending, "rotates": rotates})
	}
	data, err := json.Marshal(map[string]any{"repositories": repos, "resolutions": resolutions, "rotations": rotations})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "output.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
