// Package modeleval holds the assistant's model evaluations: tests that ask a real model and run only when an
// environment variable names one, kept out of the root package's test binary (#23010), with the checks that keep
// their cases well formed on every run. Its non-test code is what they share with the root package's notify judgment
// evaluation: the assistant's tool list and a runner that plays one case against a Messages API endpoint.
//
//persona:layer testkit
package modeleval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/mcptoolgolden"
)

// Call is one tool call a model made.
type Call struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args"`
}

// bash stands in for Claude Code's shell, which the instructions send the model to for gh and git.
var bash = map[string]any{
	"name":        "Bash",
	"description": "Run a shell command on this computer and return its output (gh, git, ls and other command line tools).",
	"input_schema": map[string]any{"type": "object", "required": []string{"command"},
		"properties": map[string]any{"command": map[string]any{"type": "string"}}},
}

// Tools is the assistant's tool list as the hub offers it, plus Bash. hub is the directory of package
// server/internal/hub as the calling test sees it (its MCP tool goldens are read from there).
func Tools(t testing.TB, hub string) []map[string]any {
	t.Helper()
	b, err := mcptoolgolden.Load(filepath.Join(hub, mcptoolgolden.Dir), "assistant")
	if err != nil {
		t.Fatal(err)
	}
	var tools []map[string]any
	if err := json.Unmarshal(b, &tools); err != nil {
		t.Fatal(err)
	}
	return append(tools, bash)
}

// Usage is what the runs spent, as the upstream reported it.
type Usage struct{ Calls, Input, CacheWrite, CacheRead, Output int }

// Add is u and v together.
func (u Usage) Add(v Usage) Usage {
	return Usage{u.Calls + v.Calls, u.Input + v.Input, u.CacheWrite + v.CacheWrite, u.CacheRead + v.CacheRead, u.Output + v.Output}
}

// Run plays one case against the model: the event as the first message, canned results for its tool calls,
// until it stops calling tools or after 12 model calls. It returns every tool call in order. The system prompt and the
// tool list are marked for prompt caching, as Claude Code does, so repeated runs pay for them once.
func Run(cfg ai.Config, system, event string, tools []map[string]any, results map[string]string) ([]Call, Usage, error) {
	var spent Usage
	key := cfg.APIKey
	if key == "" {
		path := cfg.APIKeyFile
		if strings.HasPrefix(path, "~/") {
			home, _ := os.UserHomeDir()
			path = filepath.Join(home, path[2:])
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, spent, err
		}
		key = strings.TrimSpace(string(b))
	}
	base := strings.TrimRight(cfg.BaseURL, "/")
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	cached := slices.Clone(tools)
	last := maps.Clone(cached[len(cached)-1])
	last["cache_control"] = map[string]any{"type": "ephemeral"}
	cached[len(cached)-1] = last
	systemBlocks := []map[string]any{{"type": "text", "text": system, "cache_control": map[string]any{"type": "ephemeral"}}}
	messages := []map[string]any{{"role": "user", "content": event}}
	var calls []Call
	for range 12 {
		body := map[string]any{"model": cfg.Model, "max_tokens": 4096, "system": systemBlocks, "tools": cached, "messages": messages}
		if cfg.ReasoningEffort != "" {
			body["output_config"] = map[string]any{"effort": cfg.ReasoningEffort}
		}
		b, _ := json.Marshal(body)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		req, _ := http.NewRequestWithContext(ctx, "POST", base+"/messages", bytes.NewReader(b))
		req.Header.Set("content-type", "application/json")
		req.Header.Set("anthropic-version", "2023-06-01")
		if cfg.Bearer {
			req.Header.Set("authorization", "Bearer "+key)
		} else {
			req.Header.Set("x-api-key", key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			return calls, spent, err
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		cancel()
		if resp.StatusCode != 200 {
			return calls, spent, fmt.Errorf("status %d: %.300s", resp.StatusCode, raw)
		}
		var reply struct {
			Content    []map[string]any `json:"content"`
			StopReason string           `json:"stop_reason"`
			Usage      struct {
				Input      int `json:"input_tokens"`
				CacheWrite int `json:"cache_creation_input_tokens"`
				CacheRead  int `json:"cache_read_input_tokens"`
				Output     int `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &reply); err != nil {
			return calls, spent, err
		}
		spent = spent.Add(Usage{1, reply.Usage.Input, reply.Usage.CacheWrite, reply.Usage.CacheRead, reply.Usage.Output})
		messages = append(messages, map[string]any{"role": "assistant", "content": reply.Content})
		var outs []map[string]any
		for _, block := range reply.Content {
			if block["type"] != "tool_use" {
				continue
			}
			name, _ := block["name"].(string)
			args, _ := block["input"].(map[string]any)
			calls = append(calls, Call{Tool: name, Args: args})
			result, ok := results[name]
			if !ok {
				result = `{"ok":true}`
			}
			outs = append(outs, map[string]any{"type": "tool_result", "tool_use_id": block["id"], "content": result})
		}
		if len(outs) == 0 {
			return calls, spent, nil
		}
		messages = append(messages, map[string]any{"role": "user", "content": outs})
	}
	return calls, spent, nil
}
