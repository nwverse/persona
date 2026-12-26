package kbtools

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const mainFactTimeout = memoryapp.MainReadTimeout

// Match whole conversational turns only. A short name or a ticket number
// remains useful even when it has no surrounding words.
// i18n-ignore: matches conversational filler in the original user query.
var factFiller = lazyre.New(`^(嗯+|哦+|啊+|在吗|嗨|哈+|好的呢|可以|没问题|明白了?|知道了|对[的啊]?|进展呢?|有进展吗|有结果吗|说说|接着说|再说说|还有吗|好[的啊吧呀]?|行|是的|收到|谢谢|你好|继续[吧呢]?|然后呢?|[这那](个|事)?呢|[咋怎]么?样了?|如何了?|还有呢?|ok(ay)?|hi|hello|thanks|continue|goon|whatnext|howisitgoing)+$`)

// i18n-ignore: matches credential requests in the original user query.
var credentialTopic = lazyre.New(`密[码鑰钥碼]|秘钥|口令|私钥|助记词|验证码|pass(word|code|phrase)|(api|private|secret|access)key|(access|refresh|bearer|api|auth)token|clientsecret|recoverycode|one(timepassword|timecode)|seedphrase`)

func compactQuery(query string) string {
	compact := strings.Map(func(r rune) rune {
		if r >= '！' && r <= '～' {
			r -= '！' - '!'
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, query)
	return compact
}

func skipFactTurn(query string) bool {
	compact := compactQuery(query)
	return compact == "" || factFiller.MatchString(compact)
}

func memoryQueryAllowed(query string) bool {
	return strings.TrimSpace(query) != "" && utf8.ValidString(query) && !strings.ContainsAny(query, "<\x00") && !credentialTopic.MatchString(compactQuery(query)) && !privateFactText(query)
}

func privateFactText(text string) bool {
	return kb.PrivateProfileLine(text) || outboundtext.PrivacySignal(text)
}

// MainFacts is only for an authenticated owner turn in the main conversation.
// Keep this read separate from shared scene reads and the standing cache.
func (c *Component) MainFacts(ctx context.Context, query string, screen func(context.Context, string) bool, recent ...func(context.Context) []string) []memoryapp.Entry {
	return c.mainFacts(ctx, query, screen, localMainFacts, recent...)
}

func (c *Component) mainFacts(ctx context.Context, query string, screen func(context.Context, string) bool, search func(context.Context, *kb.Engine, string) []memoryapp.Entry, recent ...func(context.Context) []string) []memoryapp.Entry {
	reader, ok := c.memorySource.(memorySearchReader)
	query = strings.TrimSpace(query)
	if !ok || !reader.PrimaryMemoryConfigured() || c.host.OutwardReader(ctx) || ctx.Err() != nil {
		return nil
	}
	caller := kbrel.CallerFromContext(ctx)
	if !memoryPersonal(ctx) || requestrole.Outward(ctx) || meetingtools.IsRoomScope(ctx) || caller != nil && (!caller.Known || caller.Guest || caller.Space != "") {
		return nil
	}
	if len(query) > 2048 || !memoryQueryAllowed(query) || skipFactTurn(query) || kb.AutomatedStatus(query) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, mainFactTimeout)
	defer cancel()
	lookup := query
	if factReference.MatchString(query) && !explicitFactTopic.MatchString(query) {
		if len(recent) != 1 || recent[0] == nil {
			return nil
		}
		historyCtx, stop := context.WithTimeout(ctx, 200*time.Millisecond)
		turns := recent[0](historyCtx)
		valid := historyCtx.Err() == nil
		stop()
		if !valid {
			return nil
		}
		subject := recentFactSubject(turns, query)
		if subject == "" {
			return nil
		}
		lookup = subject + " " + query
	}
	local, ok := reader.(interface{ LocalPrimaryMemory() bool })
	if screen != nil && (!ok || !local.LocalPrimaryMemory()) && (!screen(ctx, query) || ctx.Err() != nil) {
		return nil
	}
	e, err := c.host.Knowledge(ctx)
	if err != nil || e == nil || e.Store == nil || ctx.Err() != nil {
		return nil
	}
	// Conversation context stays on the hub. Never forward earlier turns.
	version := e.Store.MutationVersion()
	deadline, _ := ctx.Deadline()
	// Leave room for final authorization and fusion even if a reader ignores cancellation.
	deadline = deadline.Add(-50 * time.Millisecond)
	semanticCtx, stop := context.WithDeadline(ctx, deadline)
	defer stop()
	archiveCtx, stopArchive := context.WithTimeout(semanticCtx, 525*time.Millisecond)
	defer stopArchive()
	var archive <-chan []memoryapp.Entry
	personal, _ := ctx.Value(memoryPersonalKey{}).(bool)
	if personal {
		archive = readMainBranch(archiveCtx, func() []memoryapp.Entry { return search(archiveCtx, e, lookup) })
	}
	semantic := readMainBranch(semanticCtx, func() []memoryapp.Entry { return semanticMainFacts(semanticCtx, e, reader, query, lookup) })
	var rows, out []memoryapp.Entry
	for archive != nil || semantic != nil {
		select {
		case rows = <-archive:
			archive = nil
		case out = <-semantic:
			semantic = nil
		case <-ctx.Done():
			return nil
		}
	}
	if personal {
		out = memoryapp.FuseMainFacts(lookup, rows, out)
	}
	if ctx.Err() != nil || version != e.Store.MutationVersion() {
		return nil
	}
	return out
}

// Publish either a fully checked batch or a timeout, exactly once. A completed
// batch stays available even after its own deadline while the other read runs.
func readMainBranch(ctx context.Context, read func() []memoryapp.Entry) <-chan []memoryapp.Entry {
	results := make(chan []memoryapp.Entry, 1)
	timeout := context.AfterFunc(ctx, func() { results <- nil })
	go func() {
		if ctx.Err() != nil {
			return
		}
		rows := read()
		if timeout() {
			if ctx.Err() != nil {
				rows = nil
			}
			results <- rows
		}
	}()
	return results
}

func semanticMainFacts(ctx context.Context, e *kb.Engine, reader memorySearchReader, query, lookup string) []memoryapp.Entry {
	params := wire.MemoryEntriesParams{Query: query, Layers: []string{"fact"}}
	merged, ok := recallPrimary(ctx, reader, params, true, true)
	if !ok {
		return nil
	}
	var chats map[kbwire.SourceID]string
	var out []memoryapp.Entry
	for _, entry := range merged.MainRecall(lookup) {
		if ctx.Err() != nil {
			return nil
		}
		if !entry.AutoFact() {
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
			if len(out) == memoryapp.FactCandidates {
				break
			}
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return memoryapp.MainFactCandidates(lookup, out)
}

// Match demonstrative follow-ups, never infer a topic from another session.
// i18n-ignore: recognizes references in the original user query.
var factReference = lazyre.New(`(?i)(?:[那这](?:个|件|块|条|串|组|段|两|些|套|边|次|事|份)|^(?:what|how|where|when|why|did|does|do|is|was|were|can|could|should)\b.*\b(?:that one|this one|it|those)\b)`)

// A named object before the question is sufficient without borrowing history.
// i18n-ignore: demonstrative noun phrases in the original input.
var explicitFactTopic = lazyre.New(`^[那这](?:个|套|件|块|条|份)[ ]*(?:[[:alpha:]][[:alnum:]_-]{2,}|[\p{Han}]{2,}[ ]+[[:alpha:]][[:alnum:]_-]{2,}|[\p{Han}]{4,}(?:上次|怎么|如何|为什么|能否|是否))`)

// RecentMainTurns binds the history read to this authenticated foreground turn.
func RecentMainTurns(read func(context.Context, string, string) ([]string, string), machine, session string) func(context.Context) []string {
	return func(ctx context.Context) []string {
		if machine == "" || session == "" {
			return nil
		}
		asks, _ := read(ctx, machine, session)
		return asks
	}
}

func recentFactSubject(asks []string, query string) string {
	if len(asks) > 0 && strings.TrimSpace(asks[len(asks)-1]) == query {
		asks = asks[:len(asks)-1]
	}
	for i := len(asks) - 1; i >= max(0, len(asks)-2); i-- {
		ask := strings.TrimSpace(asks[i])
		if len(ask) > 360 || !memoryQueryAllowed(ask) || kb.AutomatedStatus(ask) {
			return ""
		}
		if skipFactTurn(ask) {
			continue
		}
		if factReference.MatchString(ask) || !memoryapp.HasFactSubject(ask) {
			return ""
		}
		return ask
	}
	return ""
}

func localMainFacts(ctx context.Context, e *kb.Engine, query string) []memoryapp.Entry {
	if !memoryapp.HasFactSubject(query) {
		return nil
	}
	skip := func(path string) bool {
		parts := strings.Split(path, "/")
		return len(parts) != 3 || !(parts[0] == kb.KindProject && (parts[2] == "summary.md" || parts[2] == "log.md") || parts[0] == kb.KindChat && parts[2] == "summary.md")
	}
	// Keep current decisions in contention when process logs fill a mixed
	// search page. Unused summary slots go back to logs and chat summaries.
	const candidates, summaries = 36, 16
	projectSummary := func(path string) bool {
		return strings.HasPrefix(path, kb.KindProject+"/") && strings.HasSuffix(path, "/summary.md")
	}
	hits := e.SearchTieredHits(ctx, query, summaries, func(path string) bool {
		return skip(path) || !projectSummary(path)
	})
	if ctx.Err() != nil {
		return nil
	}
	hits = append(hits, e.SearchTieredHits(ctx, query, candidates-len(hits), func(path string) bool {
		return skip(path) || projectSummary(path)
	})...)
	var out []memoryapp.Entry
	for _, hit := range hits {
		if ctx.Err() != nil {
			return nil
		}
		if skip(hit.Path) {
			continue
		}
		kind, rest, _ := strings.Cut(hit.Path, "/")
		id, _, _ := strings.Cut(rest, "/")
		if e.ArchiveHidden(kind, id) {
			continue
		}
		if kind == kb.KindProject {
			if !searchEntityVisible(e, kind, id) {
				continue
			}
		} else if !searchChatSourceNotSensitive(e, id, "") {
			continue
		}
		text := strings.TrimSpace(hit.Line)
		if text == "" || len(text) > memoryapp.HandoffFactMax || !memoryQueryAllowed(text) || kb.AutomatedStatus(text) {
			continue
		}
		key := fmt.Sprintf("archive-%x", sha256.Sum256([]byte(hit.Path+"\x00"+text)))
		entry, ok, _ := memoryapp.FromWire(wire.MemoryEntry{ID: key, Text: text, SourceRef: hit.Path, Layer: "fact", Status: "active"})
		if ok {
			out = append(out, entry.AtSource("archive", true, true))
		}
	}
	return out
}
