package kbtools

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const mainFactTimeout = 1200 * time.Millisecond

// Match whole conversational turns only. A short name or a ticket number
// remains useful even when it has no surrounding words.
// i18n-ignore: Match Chinese conversational input regardless of the display language.
var factFiller = lazyre.New(`^(嗯+|哦+|啊+|在吗|嗨|哈+|好的呢|可以|没问题|明白了?|知道了|对[的啊]?|进展呢?|有进展吗|有结果吗|说说|接着说|再说说|还有吗|好[的啊吧呀]?|行|是的|收到|谢谢|你好|继续[吧呢]?|然后呢?|[这那](个|事)?呢|[咋怎]么?样了?|如何了?|还有呢?|ok(ay)?|hi|hello|thanks|continue|goon|whatnext|howisitgoing)+$`)

// i18n-ignore: Detect credential requests in the original query before any provider call.
var credentialTopic = lazyre.New(`密[码鑰钥碼]|秘钥|口令|私钥|助记词|验证码|pass(word|code|phrase)|(api|private|secret|access)key|accesstoken`)

func skipFactTurn(query string) bool {
	compact := strings.Map(func(r rune) rune {
		if r >= '！' && r <= '～' {
			r -= '！' - '!'
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, query)
	return compact == "" || factFiller.MatchString(compact) || credentialTopic.MatchString(compact)
}

func privateFactText(text string) bool {
	return kb.PrivateProfileLine(text) || outboundtext.PrivacySignal(text)
}

// MainFacts is only for an authenticated owner turn in the main conversation.
// Keep this read separate from shared scene reads and the standing cache.
func (c *Component) MainFacts(ctx context.Context, query string, screen func(context.Context, string) bool) []memoryapp.Entry {
	reader, ok := c.memorySource.(memorySearchReader)
	query = strings.TrimSpace(query)
	if !ok || !reader.PrimaryMemoryConfigured() || c.host.OutwardReader(ctx) || ctx.Err() != nil {
		return nil
	}
	if len(query) > 2048 || !utf8.ValidString(query) || strings.ContainsAny(query, "<\x00") || skipFactTurn(query) || privateFactText(query) {
		return nil
	}
	matches := memoryapp.MainFactMatcher(query)
	if matches == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, mainFactTimeout)
	defer cancel()
	local, ok := reader.(interface{ LocalPrimaryMemory() bool })
	if screen != nil && (!ok || !local.LocalPrimaryMemory()) && (!screen(ctx, query) || ctx.Err() != nil) {
		return nil
	}
	e, err := c.host.Knowledge(ctx)
	if err != nil || e == nil || e.Store == nil || ctx.Err() != nil {
		return nil
	}
	params := wire.MemoryEntriesParams{Query: query, Layers: []string{"fact"}}
	bounds := extmgr.DefaultMemoryReadBounds()
	bounds.TotalMost, bounds.AnswerMost, bounds.MaxPages = 256<<10, 128<<10, 2
	reads := reader.PrimaryMemorySceneReads(ctx, bounds, params, true)
	if ctx.Err() != nil {
		return nil
	}
	var sources []memoryapp.SourceRead
	for _, r := range reads {
		if r.Err == nil && r.SceneMatched && len(r.Drops) == 0 {
			sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, nil, true, false))
		}
	}
	merged := memoryapp.MergeSearchSources(sources)
	if !merged.Tagged() || len(merged.SemanticDrops()) != 0 {
		return nil
	}
	var chats map[kbwire.SourceID]string
	var out []memoryapp.Entry
	for _, entry := range merged.RankedRecall(query) {
		if ctx.Err() != nil {
			return nil
		}
		if !matches(entry) {
			continue
		}
		text := entry.Assistant("").Text
		if privateFactText(text) || kb.AutomatedStatus(text) {
			continue
		}
		if entry.AllSources(func(src string) bool {
			if kb.SearchPathMatches(src, "", true) {
				if _, _, exists := e.EntitySensitivityFromRel(src); !exists {
					return false
				}
			}
			return searchSourceMatches(src, "", "", true) && visibleRecallEntry(ctx, e, src, text, &chats)
		}) {
			out = append(out, entry)
			if len(out) == 3 {
				break
			}
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return out
}
