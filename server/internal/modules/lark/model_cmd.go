package lark

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type modelCommand struct {
	patch                 proto.ExecutionSpec
	body, alias           string
	reset, query, literal bool
	problem               string
}

func modelVerb(word string) bool {
	switch word {
	case "/rt", "/model", "/模型": // i18n-ignore: command spelling
		return true
	}
	return false
}

func reservedModelWord(word string) bool {
	if modelVerb(word) {
		return false
	}
	return slices.Contains(botCommandNames, word) || agentCommandNames[word] ||
		slices.Contains([]string{"/agent", "/compact", "/home", "/today", "/inbox", "/decision", "/todo", "/ai", "/topics", "/roundtable", "/review"}, word)
}

// A stable selector lets the user choose a connection without publishing its internal key.
func channelSelector(id string) string {
	if id == "" {
		return "–"
	}
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("@%x", sum[:4])
}

func modelWord(word string) string {
	if strings.HasPrefix(word, "//") {
		return word[1:]
	}
	return word
}

const (
	invalidModel     = "assistant-feishu_cards.model_invalid"
	conflictingModel = "assistant-feishu_cards.model_conflict"
)

// Parse only the first line. An explicit separator makes every preceding
// token mandatory. Otherwise the first non-option starts the message.
func modelCommandFor(words string, cat assistantwire.ChatModelCatalog) (modelCommand, bool) {
	words = strings.TrimSpace(words)
	head, tail, _ := strings.Cut(words, "\n")
	raw, args, ok := parseBotCommand(head)
	word := modelWord(raw)
	if !ok || reservedModelWord(word) {
		return modelCommand{}, false
	}
	var c modelCommand
	if !modelVerb(word) {
		c.alias = strings.TrimPrefix(word, "/")
		if !slices.ContainsFunc(cat.Aliases, func(a assistantwire.ChatModelAlias) bool { return strings.EqualFold(a.Name, c.alias) }) {
			return c, false
		}
	}
	if raw != word {
		_, size := utf8.DecodeRuneInString(words)
		return modelCommand{literal: true, body: words[size:]}, true
	}
	if c.alias == "" && args == "" && tail == "" {
		return modelCommand{query: true}, true
	}
	if word == "/rt" {
		return modelCommand{problem: invalidModel}, true
	}
	tokens := strings.Fields(args)
	strict := slices.Contains(tokens, "--")
	for _, token := range tokens {
		if token == "--" {
			args = args[2:]
			break
		}
		if !c.consume(token, cat) {
			if strict || strings.HasPrefix(token, "--") {
				c.problem = invalidModel
			}
			break
		}
		if c.problem != "" {
			return c, true
		}
		args = strings.TrimLeftFunc(args[len(token):], unicode.IsSpace)
	}
	if c.alias != "" && c.problem == "" {
		c.resolveAlias(cat.Aliases)
	}
	if !c.reset && c.patch.IsZero() && c.problem == "" {
		c.problem = invalidModel
	}
	c.body = strings.TrimSpace(args + "\n" + tail)
	return c, true
}

func (c *modelCommand) set(dst *string, value string) bool {
	if *dst != "" || c.reset || (dst == &c.patch.Model && c.alias != "") || (dst == &c.alias && c.patch.Model != "") {
		c.problem = conflictingModel
	}
	*dst = value
	return true
}

func (c *modelCommand) consume(token string, cat assistantwire.ChatModelCatalog) bool {
	key := strings.ToLower(token)
	switch {
	case slices.Contains([]string{"default", "reset", "默认", "重置"}, key): // i18n-ignore: command spellings
		if c.reset || !c.patch.IsZero() || c.alias != "" {
			c.problem = conflictingModel
		}
		c.reset = true
		return true
	case slices.Contains(cat.Efforts, key):
		return c.set(&c.patch.Effort, key)
	case strings.HasPrefix(key, "@") || strings.HasPrefix(key, "ch:") || strings.HasPrefix(key, "via:") || strings.HasPrefix(key, "channel:"):
		id := strings.TrimPrefix(key, "@")
		if !strings.HasPrefix(key, "@") {
			_, id, _ = strings.Cut(key, ":")
		}
		var match string
		for _, v := range cat.Choices {
			ch := v.Spec.Channel
			if ch != "" && (strings.EqualFold(ch, id) || channelSelector(ch) == "@"+id) {
				if match != "" && match != ch {
					c.problem = conflictingModel
					return true
				}
				match = ch
			}
		}
		if match == "" {
			c.problem = invalidModel
			return true
		}
		return c.set(&c.patch.Channel, match)
	}
	// A bare runtime wins over a family of the same name. Slash aliases are explicit.
	var model string
	for _, v := range cat.Choices {
		if strings.EqualFold(v.Spec.Runtime, key) {
			return c.set(&c.patch.Runtime, v.Spec.Runtime)
		}
		if strings.EqualFold(v.Spec.Model, key) {
			model = v.Spec.Model
		}
	}
	if model != "" {
		return c.set(&c.patch.Model, model)
	}
	for _, a := range cat.Aliases {
		if strings.EqualFold(a.Name, key) {
			return c.set(&c.alias, key)
		}
	}
	return false
}

// Resolve after all dimensions are known so a channel can break an alias tie.
func (c *modelCommand) resolveAlias(aliases []assistantwire.ChatModelAlias) {
	var chosen proto.ExecutionSpec
	for _, alias := range aliases {
		if !strings.EqualFold(alias.Name, c.alias) {
			continue
		}
		a := alias.Spec
		if c.patch.Runtime != "" && c.patch.Runtime != a.Runtime || c.patch.Channel != "" && c.patch.Channel != a.Channel {
			continue
		}
		if !chosen.IsZero() && chosen != a {
			c.problem = conflictingModel
			return
		}
		chosen = a
	}
	if chosen.Model == "" {
		c.problem = conflictingModel
		return
	}
	c.patch = c.patch.Inherit(chosen)
}
