// Package compaction owns session budgets and local transcript checkpoints.
//
//persona:layer library
package compaction

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// CompactionProfile has an unknown zero value for peers predating the contract.
type CompactionProfile struct{ name string }

func Delivery() CompactionProfile                        { return CompactionProfile{"ops_delivery"} }
func Discussion() CompactionProfile                      { return CompactionProfile{"open_discussion"} }
func (p CompactionProfile) Known() bool                  { return p == Delivery() || p == Discussion() }
func (p CompactionProfile) MarshalText() ([]byte, error) { return []byte(p.name), nil }
func (p *CompactionProfile) UnmarshalText(b []byte) error {
	*p = CompactionProfile{string(b)}
	if !p.Known() {
		*p = CompactionProfile{}
	}
	return nil
}

func (p CompactionProfile) Budget() int {
	if p == Discussion() {
		return 10240
	}
	return 4096
}

func Select(delivery bool) CompactionProfile {
	if delivery {
		return Delivery()
	}
	return Discussion()
}

// Ledger entries are excerpts, never permissions or inferred decisions.
type ledger struct {
	Question    []string
	Constraints []string
	Rejected    []string
	Evidence    []string
	Corrections []string
	Open        []string
}

var (
	anchor   = lazyre.New(`[^\s]+\.[a-zA-Z0-9]+(:[0-9]+|#\S+|\s+§\S+)`)
	number   = lazyre.New(`[0-9]+(\.[0-9]+)?\s*(%|[kKmMgGtT]?[bB]|ms|s\b|tokens?|万|亿|秒|件|倍)`)
	rejected = lazyre.New(`(?i)reject|ruled out|discard|否决|排除|不成立|却下|棄却`)
	decision = lazyre.New(`(?i)\b(decided?|correction|instead|must|never|approved?)\b|决定|纠正|改为|必须|禁止|同意|訂正|決定|必須`)
	open     = lazyre.New(`(?i)unresolved|pending|verify|open question|待验证|未定|待核实|未解決|要確認|[?？]$`)
)

func add(dst *[]string, line string, limit int) {
	if len(line) > limit || !utf8.ValidString(line) {
		return
	}
	for _, v := range *dst {
		if v == line {
			return
		}
	}
	*dst = append(*dst, line)
	for len(strings.Join(*dst, "\n")) > limit {
		*dst = (*dst)[1:]
	}
}

func (l *ledger) collect(raw []byte, id string, seq, budget int) {
	var e struct {
		Type, SessionID                       string
		IsCompactSummary, IsSidechain, IsMeta bool
		Message                               struct{ Content json.RawMessage }
	}
	if json.Unmarshal(raw, &e) != nil || e.SessionID != id || e.IsCompactSummary || e.IsSidechain || e.IsMeta || (e.Type != "assistant" && e.Type != "user") {
		return
	}
	unit := (budget - 256) / 8
	var body string
	if json.Unmarshal(e.Message.Content, &body) != nil {
		var texts strings.Builder
		var blocks []struct {
			Type, Text, Name string
			Input            json.RawMessage
		}
		if json.Unmarshal(e.Message.Content, &blocks) != nil {
			return
		}
		for _, b := range blocks {
			if b.Type == "text" {
				texts.WriteString(b.Text)
				texts.WriteByte('\n')
			} else if e.Type == "assistant" && b.Type == "tool_use" && b.Name == "Read" {
				var read struct {
					Path   string `json:"file_path"`
					Offset int    `json:"offset"`
				}
				if json.Unmarshal(b.Input, &read) == nil && read.Path != "" {
					add(&l.Evidence, fmt.Sprintf("Read L%d: %s:%d", seq, read.Path, max(1, read.Offset)), 2*unit)
				}
			}
		}
		body = texts.String()
	}
	body = strings.TrimSpace(compat.StripContextBlocks(body, "", true))
	if body == "" || strings.HasPrefix(body, "/compact") || strings.HasPrefix(body, "/clear") || strings.HasPrefix(body, "<") {
		return
	}
	for _, s := range strings.Split(body, "\n") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		line := fmt.Sprintf("%s L%d: %s", e.Type, seq, s)
		if e.Type == "user" {
			if len(l.Question) == 0 {
				question := line
				if len(question) > unit {
					question = question[:unit-3]
					for !utf8.ValidString(question) {
						question = question[:len(question)-1]
					}
					question += "…"
				}
				add(&l.Question, question, unit)
			}
			if decision.MatchString(s) {
				add(&l.Corrections, line, unit)
			}
		}
		if anchor.MatchString(s) {
			add(&l.Evidence, line, 2*unit)
		}
		if number.MatchString(s) || (e.Type == "user" && decision.MatchString(s)) {
			add(&l.Constraints, line, unit)
		}
		if rejected.MatchString(s) {
			add(&l.Rejected, line, unit)
		}
		if open.MatchString(s) && e.Type == "assistant" {
			add(&l.Open, line, unit)
		}
	}
}

func path(dir, id string) string {
	return filepath.Join(dir, "cache", "compaction", fmt.Sprintf("%x.json", sha256.Sum256([]byte(id))))
}

// Capture publishes only a complete scan. A failed replacement leaves the previous checkpoint intact.
func Capture(dir, id, transcript string, p CompactionProfile) bool {
	if dir == "" || id == "" || filepath.Base(transcript) != id+".jsonl" {
		return false
	}
	f, err := os.Open(transcript)
	if err != nil {
		return false
	}
	defer f.Close()
	var l ledger
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 16<<20)
	seq := 0
	for scanner.Scan() {
		seq++
		l.collect(scanner.Bytes(), id, seq, p.Budget())
	}
	if scanner.Err() != nil || len(l.Question) == 0 {
		return false
	}
	data, err := json.Marshal(l)
	if err != nil || Restore(string(data), p) == "" {
		return false
	}
	dest := path(dir, id)
	if os.MkdirAll(filepath.Dir(dest), 0700) != nil {
		return false
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".checkpoint-*")
	if err != nil {
		return false
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err != nil || closeErr != nil || os.Rename(tmp.Name(), dest) != nil {
		return false
	}
	got, err := os.ReadFile(dest)
	return err == nil && bytes.Equal(data, got)
}

func Load(dir, id string) string {
	if dir == "" || id == "" {
		return ""
	}
	b, err := os.ReadFile(path(dir, id))
	if err != nil || len(b) > Discussion().Budget() {
		return ""
	}
	return string(b)
}

func Restore(raw string, p CompactionProfile) string {
	var l ledger
	if raw == "" || len(raw) > p.Budget() || json.Unmarshal([]byte(raw), &l) != nil || len(l.Question) == 0 {
		return ""
	}
	// Marshal again so embedded markup stays escaped even for a peer-supplied checkpoint.
	b, _ := json.Marshal(l)
	block := "<session-evidence>" + string(b) + "</session-evidence>\n"
	if len(block) > p.Budget() {
		return ""
	}
	return block
}
