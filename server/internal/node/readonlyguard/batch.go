package readonlyguard

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ToolMessage returns the Claude assistant message that contains the call.
// A hook can arrive before that message has been persisted.
func ToolMessage(path, session, agent, use string) string {
	if !filepath.IsAbs(path) || session == "" || use == "" {
		return ""
	}
	base := filepath.Base(path)
	if agent != "" {
		agent = strings.TrimPrefix(agent, "agent-")
		if agent == "" || strings.ContainsAny(agent, "/.\\:") {
			return ""
		}
		child := "agent-" + agent + ".jsonl"
		if base == child && filepath.Base(filepath.Dir(path)) == "subagents" {
			return toolMessageIn(path, use)
		}
		if base == session+".jsonl" {
			dir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
			if message := toolMessageIn(filepath.Join(dir, child), use); message != "" {
				return message
			}
		}
	}
	if base == session+".jsonl" {
		return toolMessageIn(path, use)
	}
	return ""
}

func toolMessageIn(path, use string) string {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	const tailBytes = 256 << 10
	start := max(0, st.Size()-tailBytes)
	data, err := io.ReadAll(io.NewSectionReader(f, start, st.Size()-start))
	if err != nil {
		return ""
	}
	lines := bytes.Split(data, []byte{'\n'})
	if start > 0 {
		lines = lines[1:] // the first record may start outside the window
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if !bytes.Contains(lines[i], []byte(use)) {
			continue
		}
		var row struct {
			Type    string `json:"type"`
			Message struct {
				ID      string `json:"id"`
				Content []struct {
					Type string `json:"type"`
					ID   string `json:"id"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(lines[i], &row) != nil || row.Type != "assistant" || row.Message.ID == "" {
			continue
		}
		for _, block := range row.Message.Content {
			if block.Type == "tool_use" && block.ID == use {
				return row.Message.ID
			}
		}
	}
	return ""
}
