package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type conversationHub interface {
	AssistantConversations(context.Context, wire.AssistantConversationsParams) (wire.AssistantConversationsResult, error)
	AssistantMessages(context.Context, wire.AssistantMessagesParams) (wire.AssistantMessagesResult, error)
}

type conversationRow struct {
	ID       string                  `json:"id"`
	Project  string                  `json:"project"`
	Messages []wire.AssistantMessage `json:"messages"`
}

type conversationInput struct {
	Endpoint string            `json:"endpoint"`
	Bank     string            `json:"bank"`
	Root     string            `json:"root"`
	IDs      []string          `json:"ids"`
	Projects []string          `json:"projects"`
	Forget   []string          `json:"forget"`
	Rows     []conversationRow `json:"rows"`
	Query    string            `json:"query"`
	Worker   []string          `json:"worker"`
}

type conversations struct {
	input  conversationInput
	run    func(context.Context, conversationInput) ([]labeledEntry, error)
	cancel context.CancelFunc
}

func startConversations(ctx context.Context, c config, dir string, h conversationHub) *conversations {
	u, err := url.Parse(c.Endpoint)
	if !c.Enabled || !c.ConversationEnabled || !spacePattern.MatchString(c.ConversationBank) || err != nil || !localEndpoint(u.Hostname()) {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	script := filepath.Join(filepath.Dir(exe), "..", "assets", "conversations", "run.mjs")
	ctx, cancel := context.WithCancel(ctx)
	bridge := &conversations{cancel: cancel, run: nodeRunner(script), input: conversationInput{
		Endpoint: c.Endpoint, Bank: c.ConversationBank, Root: filepath.Join(dir, "conversations", c.ConversationBank),
		IDs: c.ConversationIDs, Projects: c.Projects, Forget: c.Forget,
	}}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		var seen map[string]wire.AssistantConversation
		for ctx.Err() == nil {
			rows, err := bridge.sync(ctx, h, seen)
			if err == nil {
				seen = rows
			} else if ctx.Err() == nil {
				println("Conversation sync failed; retrying in one minute")
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return bridge
}

func nodeRunner(script string) func(context.Context, conversationInput) ([]labeledEntry, error) {
	return func(ctx context.Context, in conversationInput) ([]labeledEntry, error) {
		data, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		node := filepath.Join(filepath.Dir(script), "node")
		if _, err := os.Stat(node); os.IsNotExist(err) {
			node = "node"
		}
		cmd := exec.CommandContext(ctx, node, script)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		if os.Getenv("PERSONA_EXTENSION_SANDBOXED") == "1" {
			cmd.Env = append(cmd.Env, "HTTP_PROXY="+os.Getenv("HTTP_PROXY"), "HTTPS_PROXY="+os.Getenv("HTTPS_PROXY"), "NODE_USE_ENV_PROXY=1")
		}
		cmd.Stdin = bytes.NewReader(data)
		b, err := cmd.Output()
		if err != nil || in.Query == "" {
			return nil, err
		}
		var entries []labeledEntry
		err = json.Unmarshal(b, &entries)
		return entries, err
	}
}

func (c *conversations) inventory(ctx context.Context, h conversationHub) (map[string]wire.AssistantConversation, error) {
	rows := map[string]wire.AssistantConversation{}
	p := wire.AssistantConversationsParams{Since: "1970-01-01T00:00:00Z", IncludeArchived: true, Limit: 200}
	for {
		page, err := h.AssistantConversations(ctx, p)
		if err != nil {
			println("Conversation list failed at offset", p.Offset)
			return nil, err
		}
		for _, r := range page.Items {
			if len(c.input.IDs) > 0 && !slices.Contains(c.input.IDs, r.ID) {
				continue
			}
			permitted := r.Main && r.Project == "" || !r.Main && r.Project != "" && slices.Contains(c.input.Projects, r.Project)
			if permitted && r.Origin == "user" && r.Space == "" && !slices.Contains(c.input.Forget, r.ID) {
				rows[r.ID] = r
			}
		}
		if page.NextOffset == nil {
			return rows, nil
		}
		if *page.NextOffset <= p.Offset {
			return nil, errors.New("invalid conversation cursor")
		}
		p.Offset = *page.NextOffset
	}
}

func (c *conversations) sync(ctx context.Context, h conversationHub, seen map[string]wire.AssistantConversation) (map[string]wire.AssistantConversation, error) {
	current, err := c.inventory(ctx, h)
	if err != nil {
		return nil, err
	}
	in := c.input
	in.Rows = []conversationRow{}
	for id, r := range current {
		if old, ok := seen[id]; ok && old.Project == r.Project && old.Updated.Equal(r.Updated) {
			continue
		}
		row := conversationRow{ID: id, Project: r.Project}
		p := wire.AssistantMessagesParams{ID: id}
		for {
			page, err := h.AssistantMessages(ctx, p)
			if err != nil {
				println("Conversation page failed after", len(row.Messages), "messages")
				return nil, err
			}
			for _, m := range page.Messages {
				user := m.Role == "user" && (m.Origin == "" || m.Origin == "human_direct") && m.SenderKind == "human"
				if user || m.Role == "assistant" && m.Origin == "" && m.SenderKind == "agent" {
					row.Messages = append(row.Messages, m)
				}
			}
			if page.NextSeq == nil {
				break
			}
			if p.AfterSeq != nil && *page.NextSeq <= *p.AfterSeq {
				return nil, errors.New("invalid message cursor")
			}
			p.AfterSeq = page.NextSeq
		}
		in.Rows = append(in.Rows, row)
	}
	if len(in.Rows) > 0 {
		latest, err := c.inventory(ctx, h)
		if err != nil {
			return nil, err
		}
		in.Rows = slices.DeleteFunc(in.Rows, func(row conversationRow) bool {
			next, ok := latest[row.ID]
			if !ok || next.Project != row.Project || !next.Updated.Equal(current[row.ID].Updated) {
				delete(current, row.ID)
				return true
			}
			return false
		})
	}
	_, err = c.run(ctx, in)
	return current, err
}

// The original source owns its entire page and cursor. Only use spare room on page one.
func (c *conversations) lookup(ctx context.Context, p entriesEnvelope) <-chan []labeledEntry {
	if c == nil || p.ContractVersion != 2 || p.After != "" || p.Topic != "" || p.Query == "" {
		return nil
	}
	in := c.input
	in.Query = p.Query
	switch {
	case p.Scope == "worker" && p.Visibility == "shared" && (p.CallerScene == "dev_agent_handoff" || p.CallerScene == "work_space"):
		if p.AllSharedProjects && validSharedRequest(p) && len(in.Projects) > 0 {
			in.Worker = in.Projects
		} else if !p.AllSharedProjects && p.Project != "" && slices.Contains(in.Projects, p.Project) {
			in.Worker = []string{p.Project}
		} else {
			return nil
		}
	case p.Scope == "owner" && p.Visibility == "private" && (p.CallerScene == "owner_main" || p.CallerScene == "owner_leader" && p.Project != "" && slices.Contains(in.Projects, p.Project)):
	default:
		return nil
	}
	ch := make(chan []labeledEntry, 1)
	go func() {
		defer close(ch)
		entries, err := c.run(ctx, in)
		if err == nil {
			ch <- entries
		}
	}()
	return ch
}

func (out *entriesAnswer) addConversations(ctx context.Context, ch <-chan []labeledEntry, limit int) {
	if ch == nil || len(out.Entries) >= limit || out.HasMore {
		return
	}
	select {
	case <-ctx.Done():
		return
	case rows := <-ch:
		for _, r := range rows {
			out.Entries = append(out.Entries, r.MemoryEntry)
			out.labels = append(out.labels, r.entryLabels)
		}
		if end, err := entriesPageEnd(out.Entries, out.labels, 0, limit); err == nil {
			out.Entries, out.labels = out.Entries[:end], out.labels[:end]
		}
	}
}
