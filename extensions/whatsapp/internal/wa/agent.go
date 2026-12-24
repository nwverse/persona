package wa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/prompts"
)

// /agent anywhere in WhatsApp (porting the existing Feishu extension's /agent behavior):
// A fresh message from the owner starting with a configured trigger prefix (default "/agent")
// or structurally @-mentioning self starts or continues an assistant conversation through the
// Hub API, and replies by quoting the request with an AI reply footer.

const (
	agentMaxMessageAge     = 10 * time.Minute
	agentReceiptWindow     = 4 * time.Hour
	agentBusyFeedbackAfter = 2 * time.Minute
	agentWorkingAfter      = 30 * time.Minute
	agentKeep              = 72 * time.Hour
	agentContextMsgs       = 40

	agentPostTries      = 8
	agentPostBackoff    = 30 * time.Second
	agentPostBackoffMax = 30 * time.Minute

	agentSweepInterval    = 5 * time.Second
	agentStateFile        = "agent-state.json"
	agentStartUnconfirmed = "扩展刚重启，无法确认这条请求是否已送达助手；请在 Persona 应用查看，避免重复执行。"
	agentFailedTurnNotice = "这次处理遇到错误，未能完成回复。请在 Persona 应用中查看会话详情。"
	agentIncompleteAnswer = "暂时没能取回完整答复。请在原会话查看任务进展，避免重复执行。"
	agentEmptyAnswer      = "这次没有得出结论。"
	agentNotDeliveredText = "这条请求未能送达助手会话，请稍后重试。"
)

var (
	agentEmptyGrace        = 90 * time.Second
	agentNotDeliveredGrace = 10 * time.Minute

	errReadsAsRequest = errors.New("refused: reply text matches a configured trigger prefix")

	leadingMentionsRe = regexp.MustCompile(`^(?:@\S+\s+)+`)
)

// AgentRun tracks one WhatsApp /agent request and its lifecycle (persisted for 72h).
type AgentRun struct {
	MessageID            string     `json:"message_id"`
	ChatJID              string     `json:"chat_jid"`
	Chat                 string     `json:"chat,omitempty"`
	ChatKind             string     `json:"chat_kind,omitempty"` // dm | group
	SenderJID            string     `json:"sender_jid,omitempty"`
	SenderName           string     `json:"sender_name,omitempty"`
	RequestMine          bool       `json:"request_mine,omitempty"`
	RequestText          string     `json:"request_text,omitempty"`
	EphemeralExpiration  uint32     `json:"ephemeral_expiration,omitempty"`
	ReplyID              string     `json:"reply_id,omitempty"`
	ReplyIDs             []string   `json:"reply_ids,omitempty"`
	Task                 string     `json:"task"`
	State                string     `json:"state"` // running, waiting, replied, failed, stopped
	Replies              int        `json:"replies,omitempty"`
	Working              bool       `json:"working,omitempty"`
	LiveMessageID        string     `json:"live_message_id,omitempty"`
	LiveCreatedAt        *time.Time `json:"live_created_at,omitempty"`
	LiveDigest           string     `json:"live_digest,omitempty"`
	LiveUpdatedAt        *time.Time `json:"live_updated_at,omitempty"`
	LiveEdits            int        `json:"live_edits,omitempty"`
	MachineID            string     `json:"machine_id,omitempty"`
	SessionID            string     `json:"session_id,omitempty"`
	JoinedAt             *time.Time `json:"joined_at,omitempty"`
	ClientMsgID          string     `json:"client_msg_id,omitempty"`
	DeliveryPending      bool       `json:"delivery_pending,omitempty"`
	AnchorSeen           bool       `json:"anchor_seen,omitempty"`
	EmptySince           *time.Time `json:"empty_since,omitempty"`
	NotDeliveredSince    *time.Time `json:"not_delivered_since,omitempty"`
	PostTries            int        `json:"post_tries,omitempty"`
	PostRetryAt          *time.Time `json:"post_retry_at,omitempty"`
	PendingFallbackBody  string     `json:"pending_fallback_body,omitempty"`
	PendingFallbackError string     `json:"pending_fallback_error,omitempty"`
	Error                string     `json:"error,omitempty"`
	StartedAt            time.Time  `json:"started_at"`
	EndedAt              *time.Time `json:"ended_at,omitempty"`
	Replaces             string     `json:"replaces,omitempty"`
	NamedLauncher        string     `json:"named_launcher,omitempty"`
	NamedMachine         string     `json:"named_machine,omitempty"`
	MatchedPrefix        string     `json:"matched_prefix,omitempty"`
	RoutePrefix          string     `json:"route_prefix,omitempty"`
	RouteTarget          string     `json:"route_target,omitempty"`
	RouteSource          string     `json:"route_source,omitempty"`
	RouteKey             string     `json:"route_key,omitempty"`
	RouteLauncher        string     `json:"route_launcher,omitempty"`
	RouteModel           string     `json:"route_model,omitempty"`
	RouteEffort          string     `json:"route_effort,omitempty"`
	RouteCandidateKey    string     `json:"route_candidate_key,omitempty"`
	MainSession          bool       `json:"main_session,omitempty"`
}

func (r AgentRun) isOpen() bool { return r.State == "running" || r.State == "waiting" }

func (r AgentRun) takesReplies() bool { return r.isOpen() || r.State == "replied" }

func (r *AgentRun) isSettledForFollowUp() bool {
	if r == nil || r.SessionID == "" {
		return false
	}
	return r.State == "replied" || r.State == "stopped" || r.State == "failed"
}

func (r AgentRun) quoteMessage() Message {
	return Message{
		ChatJID:             r.ChatJID,
		ID:                  r.MessageID,
		SenderJID:           r.SenderJID,
		SenderName:          r.SenderName,
		Mine:                r.RequestMine,
		Text:                r.RequestText,
		EphemeralExpiration: r.EphemeralExpiration,
	}
}

type persistedAgentState struct {
	Runs       []*AgentRun          `json:"runs,omitempty"`
	SentIDs    map[string]time.Time `json:"sent_ids,omitempty"`
	HandledIDs map[string]time.Time `json:"handled_ids,omitempty"`
}

type agentRunner struct {
	conn *Conn
	hub  *hubAPI
	rpc  HubRPCCaller
	file string

	baseCtx context.Context

	since time.Time

	persist sync.Mutex
	sendMu  sync.Mutex

	mu             sync.Mutex
	runs           []*AgentRun
	sentIDs        map[string]time.Time
	handledIDs     map[string]time.Time
	routeCooldowns map[string]routeCooldownEntry
	routeQueries   map[string]time.Time
	sleepFn        func(context.Context, time.Duration) error

	wg sync.WaitGroup
}

func newAgentRunner(conn *Conn, dataDir string, hub *hubAPI, rpc HubRPCCaller) *agentRunner {
	now := conn.now()
	file := ""
	if strings.TrimSpace(dataDir) != "" {
		file = filepath.Join(dataDir, agentStateFile)
	}
	a := &agentRunner{
		conn:       conn,
		hub:        hub,
		rpc:        rpc,
		file:       file,
		baseCtx:    context.Background(),
		since:      now.Add(-time.Minute),
		sentIDs:    map[string]time.Time{},
		handledIDs: map[string]time.Time{},
	}
	a.load()
	return a
}

func (a *agentRunner) now() time.Time {
	if a != nil && a.conn != nil && a.conn.now != nil {
		return a.conn.now()
	}
	return time.Now()
}

func (a *agentRunner) cfg() Config {
	if a != nil && a.conn != nil {
		return a.conn.cfg
	}
	return DefaultConfig()
}

func (a *agentRunner) bgCtx() context.Context {
	a.mu.Lock()
	ctx := a.baseCtx
	a.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func (a *agentRunner) logf(format string, args ...any) {
	log.Printf(format, args...)
}

func (a *agentRunner) load() {
	if a.file == "" {
		return
	}
	raw, err := os.ReadFile(a.file)
	if err != nil {
		if !os.IsNotExist(err) {
			a.logf("whatsapp agent: read state %s: %v", a.file, err)
		}
		return
	}
	var st persistedAgentState
	if err := json.Unmarshal(raw, &st); err != nil {
		a.logf("whatsapp agent: decode state %s: %v", a.file, err)
		return
	}
	a.runs = st.Runs
	if st.SentIDs != nil {
		a.sentIDs = st.SentIDs
	}
	if st.HandledIDs != nil {
		a.handledIDs = st.HandledIDs
	}
	// Recover any run whose start was interrupted by a process restart without duplicating start.
	for _, r := range a.runs {
		if r == nil {
			continue
		}
		if r.isOpen() && r.SessionID == "" && r.PendingFallbackBody == "" {
			if r.Replies != 0 || r.ChatJID == "" || r.MessageID == "" {
				r.State = "failed"
				r.Error = "unconfirmed start"
			} else {
				r.PendingFallbackBody = agentStartUnconfirmed
				r.PendingFallbackError = "unconfirmed start"
			}
		}
	}
}

func (a *agentRunner) save() {
	_ = a.saveChecked()
}

func (a *agentRunner) saveChecked() error {
	a.persist.Lock()
	defer a.persist.Unlock()

	a.mu.Lock()
	cut := a.now().Add(-agentKeep)
	kept := make([]*AgentRun, 0, len(a.runs))
	for _, r := range a.runs {
		if r == nil {
			continue
		}
		if r.isOpen() || r.PendingFallbackBody != "" || r.StartedAt.After(cut) {
			kept = append(kept, r)
		}
	}
	a.runs = kept
	for k, ts := range a.sentIDs {
		if ts.Before(cut) {
			delete(a.sentIDs, k)
		}
	}
	for k, ts := range a.handledIDs {
		if ts.Before(cut) {
			delete(a.handledIDs, k)
		}
	}
	st := persistedAgentState{
		Runs:       a.runs,
		SentIDs:    a.sentIDs,
		HandledIDs: a.handledIDs,
	}
	raw, err := json.Marshal(st)
	a.mu.Unlock()
	if err != nil {
		return err
	}
	if a.file == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(a.file), 0o700); err != nil {
		a.logf("whatsapp agent: mkdir state dir: %v", err)
		return err
	}
	tmp := a.file + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		a.logf("whatsapp agent: write state temp: %v", err)
		return err
	}
	if err := os.Rename(tmp, a.file); err != nil {
		a.logf("whatsapp agent: rename state: %v", err)
		return err
	}
	return nil
}

func (a *agentRunner) resetForAccountChange() {
	a.mu.Lock()
	a.runs = nil
	a.sentIDs = map[string]time.Time{}
	a.handledIDs = map[string]time.Time{}
	a.mu.Unlock()
	if a.file != "" {
		_ = os.Remove(a.file)
	}
}

// Wait blocks until all in-flight goroutines spawned by the runner finish (used in tests).
func (a *agentRunner) Wait() {
	a.wg.Wait()
}

func (a *agentRunner) msgKey(chatJID, msgID string) string {
	canon := chatJID
	if a.conn != nil && a.conn.store != nil {
		if c := CanonicalizeChatJID(chatJID, a.conn.store); c != "" {
			canon = c
		}
	}
	return canon + "\x00" + strings.TrimSpace(msgID)
}

func (a *agentRunner) sameChatID(x, y string) bool {
	if x == "" || y == "" {
		return false
	}
	if x == y {
		return true
	}
	if a.conn != nil && a.conn.store != nil {
		return a.conn.store.SameIdentity(x, y)
	}
	return NormalizeJID(x) == NormalizeJID(y)
}

func (a *agentRunner) recordSentID(chatJID, msgID string) {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return
	}
	now := a.now().UTC()
	a.mu.Lock()
	a.sentIDs[a.msgKey(chatJID, msgID)] = now
	// Also index by raw msgID alone in case an echo arrives before LID -> PN merge.
	a.sentIDs[msgID] = now
	a.mu.Unlock()
	a.save()
}

func (a *agentRunner) isSentID(chatJID, msgID string) bool {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.sentIDs[a.msgKey(chatJID, msgID)]; ok {
		return true
	}
	if _, ok := a.sentIDs[msgID]; ok {
		return true
	}
	for _, r := range a.runs {
		if r == nil {
			continue
		}
		if r.ReplyID == msgID || r.LiveMessageID == msgID || slices.Contains(r.ReplyIDs, msgID) {
			return true
		}
	}
	return false
}

func (a *agentRunner) isHandledLocked(chatJID, msgID string) bool {
	if _, ok := a.handledIDs[a.msgKey(chatJID, msgID)]; ok {
		return true
	}
	if _, ok := a.handledIDs[msgID]; ok {
		return true
	}
	return false
}

func (a *agentRunner) markHandledLocked(chatJID, msgID string, now time.Time) {
	ts := now.UTC()
	a.handledIDs[a.msgKey(chatJID, msgID)] = ts
	a.handledIDs[msgID] = ts
}

func (a *agentRunner) findLocked(match func(*AgentRun) bool) *AgentRun {
	for i := len(a.runs) - 1; i >= 0; i-- {
		if a.runs[i] != nil && match(a.runs[i]) {
			return a.runs[i]
		}
	}
	return nil
}

func (a *agentRunner) hasOpenRunForSessionLocked(exclude *AgentRun, machineID, sessionID string) bool {
	if sessionID == "" {
		return false
	}
	for _, r := range a.runs {
		if r == nil || r == exclude {
			continue
		}
		if r.isOpen() && r.MachineID == machineID && r.SessionID == sessionID {
			return true
		}
	}
	return false
}

func (a *agentRunner) soleRunInSession(run *AgentRun) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	count := 0
	for _, r := range a.runs {
		if r != nil && r.MachineID == run.MachineID && r.SessionID == run.SessionID {
			count++
		}
	}
	return count <= 1
}

func (a *agentRunner) supersededByNewerRun(run *AgentRun) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, r := range a.runs {
		if r == nil || r == run {
			continue
		}
		if r.MachineID == run.MachineID && r.SessionID == run.SessionID && r.StartedAt.After(run.StartedAt) {
			return true
		}
	}
	return false
}

func stripLeadingMentions(s string) string {
	return strings.TrimSpace(leadingMentionsRe.ReplaceAllString(strings.TrimSpace(s), ""))
}

// stripStructuredSelfMentions removes the exact @<user> mention tokens recorded from WhatsApp's
// structured ContextInfo.MentionedJID when self was mentioned.
func stripStructuredSelfMentions(text string, tokens []string) string {
	out := text
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		out = removeMentionToken(out, tok)
	}
	return strings.TrimSpace(out)
}

func removeMentionToken(text, tok string) string {
	lowerText := strings.ToLower(text)
	lowerTok := strings.ToLower(tok)
	var b strings.Builder
	i := 0
	for i < len(text) {
		idx := strings.Index(lowerText[i:], lowerTok)
		if idx < 0 {
			b.WriteString(text[i:])
			break
		}
		start := i + idx
		end := start + len(tok)
		// Require token boundary after @<digits> so @123 doesn't partially strip @12345.
		validEnd := end >= len(text)
		if !validEnd {
			r, _ := utf8.DecodeRuneInString(text[end:])
			validEnd = unicode.IsSpace(r) || r == ',' || r == '，' || r == ':' || r == '：' || r == '.' || r == '。' || r == '!' || r == '！' || r == '?' || r == '？'
		}
		if !validEnd {
			b.WriteString(text[i:end])
			i = end
			continue
		}
		b.WriteString(text[i:start])
		// Collapse one trailing space after stripped token.
		if end < len(text) && (text[end] == ' ' || text[end] == '\t') {
			end++
		}
		i = end
	}
	return strings.TrimSpace(b.String())
}

// matchDefaultPrefix checks primary prefix and aliases, longest rune length first.
func matchDefaultPrefix(text string, cfg Config) (task, matchedPrefix string, ok bool) {
	prefixes := cfg.agentDefaultPrefixes()
	sort.Slice(prefixes, func(i, j int) bool {
		ri, rj := utf8.RuneCountInString(prefixes[i]), utf8.RuneCountInString(prefixes[j])
		if ri != rj {
			return ri > rj
		}
		return prefixes[i] < prefixes[j]
	})
	trimmed := strings.TrimSpace(text)
	for _, p := range prefixes {
		if t, matched := matchRawAgentPrefix(trimmed, p); matched {
			return t, p, true
		}
	}
	return "", "", false
}

// matchAgentMessage checks whether m should trigger /agent under cfg.
func (a *agentRunner) matchAgentMessage(m Message, chatKind string) (task, matchedPrefix string, route *agentPrefixRoute, ok bool) {
	cfg := a.cfg()
	if !cfg.Agent {
		return "", "", nil, false
	}
	if m.Edited || m.ViewOnce || m.Type == "SYSTEM" {
		return "", "", nil, false
	}
	if a.isSentID(m.ChatJID, m.ID) {
		return "", "", nil, false
	}
	suffix := cfg.agentReplySuffix()
	if agentReplyText(m.Text, suffix) {
		return "", "", nil, false
	}
	if !m.Mine {
		chatJID := m.ChatJID
		if a.conn != nil && a.conn.store != nil {
			chatJID = CanonicalizeChatJID(chatJID, a.conn.store)
		}
		return a.matchTrustedAgent(m, cfg, chatJID, chatKind)
	}
	text := m.Text
	if m.MentionsSelf {
		text = stripStructuredSelfMentions(text, m.SelfMentionTokens)
	}
	if agentReplyText(text, suffix) {
		return "", "", nil, false
	}
	if cfg.agentPrefixOn() {
		candidate := stripLeadingMentions(text)
		if t, p, rt, matched := matchAgentPrefixDetail(candidate, cfg, true); matched {
			return t, p, rt, true
		}
	}
	if m.MentionsSelf && cfg.agentSelfMentionOn() {
		return strings.TrimSpace(text), "", nil, true
	}
	return "", "", nil, false
}

// shouldSkipInbox reports whether an incoming message belongs to /agent traffic and must not
// create an inbox unread/mention item when /agent is enabled.
func (a *agentRunner) shouldSkipInbox(m Message, chatKind string) bool {
	if a == nil || !a.cfg().Agent {
		return false
	}
	cfg := a.cfg()
	suffix := cfg.agentReplySuffix()
	if a.isSentID(m.ChatJID, m.ID) || agentReplyText(m.Text, suffix) {
		return true
	}
	if whatsappAgentStop(m, suffix) || whatsappAgentRoutesList(m, cfg) {
		return true
	}
	if _, _, _, ok := a.matchAgentMessage(m, chatKind); ok {
		return true
	}
	return false
}

// isAgentMessageID reports whether msgID in chatJID is a known /agent request, /stop, or assistant reply.
func (a *agentRunner) isAgentMessageID(chatJID, msgID string) bool {
	if a == nil || !a.cfg().Agent || strings.TrimSpace(msgID) == "" {
		return false
	}
	if a.isSentID(chatJID, msgID) {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.isHandledLocked(chatJID, msgID) {
		return true
	}
	for _, r := range a.runs {
		if r != nil && a.sameChatID(r.ChatJID, chatJID) && r.MessageID == msgID {
			return true
		}
	}
	return false
}

// onMessage handles every incoming message observed by Conn.
// History sync (isLive == false), edits, view-once messages, old/replayed messages,
// assistant-authored replies, and already-handled IDs are strictly ignored.
// Live disappearing (ephemeral) messages are handled normally and replies carry the chat's expiration timer.
func (a *agentRunner) onMessage(m Message, chatHint Chat, isLive bool) {
	if a == nil || !a.cfg().Agent || !isLive {
		return
	}
	if m.Edited || m.ViewOnce || m.Type == "SYSTEM" {
		return
	}
	if strings.TrimSpace(m.ID) == "" || !IsSupportedChatJID(m.ChatJID) {
		return
	}
	chatJID := m.ChatJID
	if a.conn != nil && a.conn.store != nil {
		chatJID = CanonicalizeChatJID(chatJID, a.conn.store)
	}
	m.ChatJID = chatJID
	chatKind := chatHint.Kind
	if chatKind == "" {
		chatKind = ChatKind(chatJID)
	}
	if a.isSentID(chatJID, m.ID) {
		return
	}
	if a.stopEvent(chatJID, m) {
		return
	}
	if a.routesListEvent(chatJID, m) {
		return
	}
	task, matchedPrefix, route, ok := a.matchAgentMessage(m, chatKind)
	if !ok {
		return
	}
	now := a.now()
	if m.At.Before(a.since) || now.Sub(m.At) > agentMaxMessageAge {
		return
	}
	if !a.claim(chatJID, m, chatKind, now) {
		return
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		a.runChat(a.bgCtx(), chatJID, chatKind, m, task, matchedPrefix, route)
	}()
}

func (a *agentRunner) claim(chatJID string, m Message, chatKind string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.isHandledLocked(chatJID, m.ID) {
		return false
	}
	for _, r := range a.runs {
		if r != nil && a.sameChatID(r.ChatJID, chatJID) && r.MessageID == m.ID {
			return false
		}
	}
	a.markHandledLocked(chatJID, m.ID, now)
	a.runs = append(a.runs, &AgentRun{
		MessageID:           m.ID,
		ChatJID:             chatJID,
		ChatKind:            chatKind,
		SenderJID:           m.SenderJID,
		SenderName:          m.SenderName,
		RequestMine:         m.Mine,
		RequestText:         clipRunes(oneLine(m.Text), 200),
		EphemeralExpiration: m.EphemeralExpiration,
		State:               "running",
		StartedAt:           now.UTC(),
	})
	return true
}

func (a *agentRunner) runChat(ctx context.Context, chatJID, chatKind string, m Message, task, matchedPrefix string, route *agentPrefixRoute) {
	cfg := a.cfg()
	a.mu.Lock()
	run := a.findLocked(func(r *AgentRun) bool {
		return a.sameChatID(r.ChatJID, chatJID) && r.MessageID == m.ID
	})
	if run == nil {
		a.mu.Unlock()
		return
	}
	var pick agentPick
	if m.Mine && route == nil {
		pick, task = cfg.agentPick(task)
	}
	run.MatchedPrefix = matchedPrefix
	if route != nil {
		run.RoutePrefix, run.RouteTarget, run.RouteSource, run.RouteKey = route.Prefix, route.Target, route.Source, route.key()
		run.RouteLauncher, run.RouteModel, run.RouteEffort = route.Launcher, route.Model, route.Effort
	}
	run.Task = clipRunes(task, 500)
	run.NamedLauncher, run.NamedMachine = pick.Launcher, pick.Machine

	var resume, resumeMachine, resumedRouteTarget, resumedCandidateKey string
	var prevSettledFollowUp bool
	var restarted string
	gateContext := false
	now := a.now()
	if prev, explicitFollowUp := a.resumeFromDetailLocked(run, m, cfg.agentContinue(), cfg.agentContinueWindow(), now); prev != nil {
		gated := cfg.AgentContinueGate && resumeGated(prev)
		verdict, idleFor := resumeKeep, time.Duration(0)
		if gated {
			verdict, idleFor = a.resumeIdleVerdictLocked(run, prev, cfg.agentContinueIdle(), now)
		}
		if verdict != resumeKeep {
			run.Replaces = prev.SessionID
			restarted = resumeRestartNote(verdict, idleFor, 0)
			a.logf("whatsapp agent: %s opens a new conversation instead of %s, idle %s", run.MessageID, prev.SessionID, idleFor.Round(time.Minute))
		} else {
			resume, resumeMachine, resumedRouteTarget, resumedCandidateKey = prev.SessionID, prev.MachineID, prev.RouteTarget, prev.RouteCandidateKey
			prevSettledFollowUp = explicitFollowUp &&
				!prev.MainSession && prev.RouteTarget != agentRouteTargetMain &&
				prev.isSettledForFollowUp() &&
				!a.hasOpenRunForSessionLocked(run, prev.MachineID, prev.SessionID)
			gateContext = gated && !a.hasOpenRunForSessionLocked(run, prev.MachineID, prev.SessionID)
		}
	}
	routePromote := route != nil && route.Promote
	autoFollowUpPromote := m.Mine && prevSettledFollowUp
	a.mu.Unlock()
	a.save()

	if gateContext {
		if sess, ok := a.fetchSession(ctx, &AgentRun{MachineID: resumeMachine, SessionID: resume}); ok {
			if verdict := resumeContextVerdict(sess, cfg.agentContinueMaxTokens()); verdict != resumeKeep {
				a.mu.Lock()
				run.Replaces = resume
				a.mu.Unlock()
				restarted = resumeRestartNote(verdict, 0, sess.ContextTokens)
				a.logf("whatsapp agent: %s opens a new conversation instead of %s, context %d of %d", run.MessageID, resume, sess.ContextTokens, sess.ContextWindow)
				resume, resumeMachine, resumedRouteTarget, resumedCandidateKey = "", "", "", ""
				autoFollowUpPromote = false
			}
		}
	}

	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	chatTitle, contextText := a.chatContext(cctx, chatJID, m)

	a.mu.Lock()
	stopped := run.State == "stopped"
	if chatTitle != "" {
		run.Chat = chatTitle
	}
	a.mu.Unlock()
	if stopped {
		a.save()
		return
	}

	prefix := cfg.agentPrimaryPrefix()
	if matchedPrefix != "" {
		prefix = matchedPrefix
	}
	if route != nil {
		prefix = route.Prefix
	}
	in := prompts.AgentChatInput{
		Title:     chatTitle,
		Prefix:    prefix,
		Suffix:    cfg.agentReplySuffix(),
		Task:      task,
		Context:   contextText,
		RequestID: m.ID,
		Launcher:  pick.Launcher,
		Machine:   pick.Machine,
		Restarted: restarted,
	}
	if !m.Mine {
		in.Sender = strings.TrimSpace(m.SenderName)
		if in.Sender == "" {
			in.Sender = m.SenderJID
		}
	}
	promptWithMode := func(resumed, direct bool) string {
		in.Resumed = resumed
		in.DirectSession = direct
		return prompts.RenderAgentChat(in)
	}

	var s agentStarted
	var err error
	if route != nil {
		s, err = a.startRouteWithResilience(cctx, resumeMachine, resume, resumedRouteTarget, resumedCandidateKey, promptWithMode, cfg.AgentLauncher, route)
	} else {
		direct := resumedRouteTarget == agentRouteTargetSession
		s, err = a.startDefault(cctx, resumeMachine, resume, func(resumed bool) string { return promptWithMode(resumed, direct) }, cfg.AgentLauncher, pick)
	}
	if (s.replaced && resume != "") || (err == nil && (s.actualTarget != "" || s.actualCandidateKey != "")) {
		a.mu.Lock()
		if s.replaced && resume != "" {
			run.Replaces = resume
		}
		if err == nil {
			if s.actualTarget != "" {
				run.RouteTarget = s.actualTarget
			}
			if s.actualCandidateKey != "" {
				run.RouteCandidateKey = s.actualCandidateKey
			}
			if s.fallbackFrom != "" {
				if s.launcher != "" {
					run.RouteLauncher = s.launcher
				}
				if s.model != "" {
					run.RouteModel = s.model
				}
				if s.effort != "" {
					run.RouteEffort = s.effort
				}
			}
		}
		a.mu.Unlock()
	}

	namedLauncher := pick.Launcher
	if route != nil && route.Launcher != "" {
		namedLauncher = route.Launcher
	}
	shouldPromote := err == nil && !s.keepTitle && (routePromote || autoFollowUpPromote)
	a.finishStart(ctx, run, chatTitle, s, err, func() {
		if s.fallbackFrom != "" {
			a.tellRouteFallback(ctx, run, s.fallbackFrom, s.fallbackTo)
		} else {
			a.tellLauncher(ctx, run, namedLauncher, s.launcher)
		}
		if shouldPromote {
			a.promoteSessionUnread(ctx, s.machineID, s.sessionID)
		}
	})
}

func (a *agentRunner) resumeFromDetailLocked(run *AgentRun, m Message, how string, window time.Duration, now time.Time) (*AgentRun, bool) {
	if how == agentContinueNever {
		return nil, false
	}
	ok := func(r *AgentRun) bool {
		return r != nil && r != run && r.SessionID != "" &&
			a.sameChatID(r.ChatJID, run.ChatJID) &&
			(run.NamedMachine == "" || r.MachineID == run.NamedMachine)
	}
	okQuote := func(r *AgentRun) bool {
		if !ok(r) {
			return false
		}
		if run.RouteKey != "" {
			return r.RouteKey == run.RouteKey
		}
		return !r.MainSession && r.RouteTarget != "main"
	}
	okChat := func(r *AgentRun) bool {
		if !ok(r) {
			return false
		}
		return r.RouteKey == run.RouteKey
	}
	if m.ReplyToID != "" {
		q := m.ReplyToID
		if prev := a.findLocked(func(r *AgentRun) bool {
			return okQuote(r) && (r.MessageID == q ||
				(r.ReplyID != "" && r.ReplyID == q) ||
				(r.LiveMessageID != "" && r.LiveMessageID == q) ||
				slices.Contains(r.ReplyIDs, q))
		}); prev != nil {
			return a.replacementLocked(prev, okQuote), true
		}
	}
	if how == agentContinueChat && run.ChatJID != "" {
		if prev := a.findLocked(func(r *AgentRun) bool {
			return okChat(r) && now.Sub(r.StartedAt) <= window
		}); prev != nil {
			return a.replacementLocked(prev, okChat), false
		}
	}
	return nil, false
}

func (a *agentRunner) replacementLocked(prev *AgentRun, ok func(*AgentRun) bool) *AgentRun {
	for range len(a.runs) {
		next := a.findLocked(func(r *AgentRun) bool { return ok(r) && r.Replaces == prev.SessionID })
		if next == nil {
			break
		}
		prev = next
	}
	return prev
}

func (a *agentRunner) finishStart(ctx context.Context, run *AgentRun, chat string, s agentStarted, err error, beforeRename func()) {
	a.mu.Lock()
	if chat != "" {
		run.Chat = chat
	}
	retryNotice := false
	stopped := run.State == "stopped"
	if err != nil {
		if !stopped {
			run.State = "failed"
		}
		run.Error = safeHubMessage(err)
		if !stopped && run.ChatJID != "" && run.SessionID == "" && run.Replies == 0 {
			run.State = "running"
			run.PendingFallbackBody = formatStartError(run, err)
			run.PendingFallbackError = run.Error
			retryNotice = true
		}
	} else {
		joined := a.now().UTC()
		run.MachineID, run.SessionID, run.JoinedAt = s.machineID, s.sessionID, &joined
		run.MainSession = s.keepTitle
		run.ClientMsgID = s.clientMsgID
		run.DeliveryPending = s.deliveryPending
		run.AnchorSeen = false
		run.EmptySince = nil
		run.NotDeliveredSince = nil
		run.PendingFallbackBody = ""
		run.PendingFallbackError = ""
	}
	var others []*AgentRun
	if stopped && err == nil && run.EndedAt != nil {
		others = a.stopOthersLocked(run, *run.EndedAt)
	}
	a.mu.Unlock()
	a.save()

	if stopped {
		if err == nil {
			if _, serr := a.stopAtHub(ctx, s.machineID, s.sessionID); serr != nil {
				a.logf("whatsapp agent: stop %s once started: %s", run.MessageID, safeHubMessage(serr))
			}
		}
		a.retireLiveProgress(ctx, run)
		for _, r := range others {
			a.retireLiveProgress(ctx, r)
		}
		return
	}
	if err != nil {
		a.logf("whatsapp agent: start for %s: %s", run.MessageID, safeHubMessage(err))
		if retryNotice {
			a.postPendingFallback(ctx, run, a.now())
		} else {
			_ = a.postReplyOpts(ctx, run, formatStartError(run, err), true, false, "failed", run.Error, nil)
		}
		return
	}
	if beforeRename != nil {
		beforeRename()
	}
	if s.keepTitle || a.hub == nil {
		return
	}
	titlePrefix := a.cfg().agentPrimaryPrefix()
	if run.MatchedPrefix != "" {
		titlePrefix = run.MatchedPrefix
	} else if run.RoutePrefix != "" {
		titlePrefix = run.RoutePrefix
	}
	title := titlePrefix + " · " + run.Chat
	if run.Task != "" {
		title += " · " + run.Task
	}
	rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	path := "/api/v1/sessions/" + url.PathEscape(s.machineID) + "/" + url.PathEscape(s.sessionID) + "/rename"
	if err := a.hub.call(rctx, http.MethodPost, path, map[string]any{"title": clipRunes(oneLine(title), 80)}, nil); err != nil {
		a.logf("whatsapp agent: rename conversation: %v", err)
	}
}

func (a *agentRunner) chatContext(ctx context.Context, chatJID string, m Message) (string, string) {
	chatTitle := chatJID
	var chat Chat
	hasChat := false
	if a.conn != nil && a.conn.store != nil {
		if ch, ok, err := a.conn.store.GetChat(chatJID); err == nil && ok {
			chat, hasChat = ch, true
			if strings.TrimSpace(ch.Name) != "" {
				chatTitle = ch.Name
			}
		}
	}
	if a.conn != nil && a.conn.isSelfChat(chatJID) && (chatTitle == chatJID || strings.HasPrefix(chatTitle, "+")) {
		chatTitle = "我自己（Message yourself）"
	}

	var b strings.Builder
	// Optional KB context for this chat (best effort).
	if kbText := a.fetchKBChatContext(ctx, chatJID); kbText != "" {
		fmt.Fprintf(&b, "<persona-context kind=\"kb\" title=\"聊天知识库背景\">\n%s\n</persona-context>\n", kbText)
	}

	if m.ReplyToID != "" {
		quotedText := m.ReplyToText
		quotedFrom := m.ReplyToSender
		if a.conn != nil && a.conn.store != nil {
			if qm, ok, err := a.conn.store.GetMessage(chatJID, m.ReplyToID); err == nil && ok {
				if qm.Text != "" {
					quotedText = qm.Text
				}
				if qm.Mine {
					quotedFrom = "我"
				} else if qm.SenderName != "" {
					quotedFrom = qm.SenderName
				}
			}
		}
		if quotedText != "" {
			if quotedFrom == "" {
				quotedFrom = "对方"
			}
			fmt.Fprintf(&b, "<persona-context kind=\"quote\" title=\"引用的消息\">\n%s：%s\n</persona-context>\n",
				quotedFrom, clipRunes(quotedText, 1200))
		}
	}

	if a.conn != nil && a.conn.store != nil {
		msgs, err := a.conn.store.RecentMessagesForContext(chatJID, agentContextMsgs)
		if err == nil && len(msgs) > 0 {
			kindLabel := "WhatsApp 私聊"
			if hasChat && chat.Kind == "group" || IsGroupJID(chatJID) {
				kindLabel = "WhatsApp 群聊"
			}
			var lines strings.Builder
			fmt.Fprintf(&lines, "%s（%s，chat_id: %s）\n", chatTitle, kindLabel, chatJID)
			for _, msg := range msgs {
				if msg.ID == m.ID {
					continue
				}
				from := msg.SenderName
				if msg.Mine {
					from = "我"
				}
				if from == "" {
					from = msg.SenderJID
				}
				fmt.Fprintf(&lines, "%s %s：%s\n", a.conn.when(msg.At), from, clipRunes(oneLine(formatMessageText(msg)), lineCap))
			}
			if lines.Len() > 0 {
				fmt.Fprintf(&b, "<persona-context kind=\"chat\" title=\"最近的 WhatsApp 聊天记录\">\n%s</persona-context>\n", strings.TrimSpace(lines.String()))
			}
		}
	}
	return chatTitle, b.String()
}

func (a *agentRunner) fetchKBChatContext(ctx context.Context, chatJID string) string {
	if a.hub == nil || chatJID == "" {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var res struct {
		Summary string `json:"summary"`
	}
	path := "/api/v1/kb/chats/whatsapp-" + url.PathEscape(chatJID) + "/context"
	if err := a.hub.call(cctx, http.MethodGet, path, nil, &res); err != nil {
		return ""
	}
	return strings.TrimSpace(res.Summary)
}

// toolAgentReply executes the whatsapp_agent_reply MCP tool called by the model.
func (a *agentRunner) toolAgentReply(ctx context.Context, args json.RawMessage) (string, error) {
	if a == nil || !a.cfg().Agent {
		return "", errors.New("/agent is off")
	}
	var in struct {
		Text    string `json:"text"`
		Request string `json:"request"`
		Final   *bool  `json:"final"`
	}
	if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.Text) == "" {
		return "", errors.New("text is required")
	}
	reqID := strings.TrimSpace(in.Request)
	if reqID == "" {
		return "", errors.New("request is required")
	}
	now := a.now()
	a.mu.Lock()
	run := a.findLocked(func(r *AgentRun) bool {
		return r.MessageID == reqID && r.takesReplies() && now.Sub(r.StartedAt) <= agentKeep
	})
	a.mu.Unlock()
	if run == nil {
		return "", errors.New("no /agent request with that id takes replies (not found, stopped with /stop, or older than three days)")
	}
	final := in.Final == nil || *in.Final
	if err := a.postReplyOpts(ctx, run, strings.TrimSpace(in.Text), final, true, "replied", "", nil); err != nil {
		a.logf("whatsapp agent: reply to %s: %v", run.MessageID, err)
		return "", err
	}
	if !final {
		return "Posted quoted reply in WhatsApp. Kept the request open while work continues; call whatsapp_agent_reply again with final=true when the final result is ready.", nil
	}
	return "Posted quoted reply in WhatsApp. Call it again only with a meaningful update or final result, not for every step.", nil
}

func (a *agentRunner) readsAsRequest(body string) bool {
	cfg := a.cfg()
	if !cfg.Agent || !cfg.agentPrefixOn() {
		return false
	}
	if agentReplyText(body, cfg.agentReplySuffix()) {
		return false
	}
	_, _, _, ok := matchAgentPrefixDetail(stripLeadingMentions(body), cfg, true)
	return ok
}

type sweepReplySnapshot struct {
	state   string
	replies int
}

func (a *agentRunner) postReplyOpts(ctx context.Context, run *AgentRun, text string, final, byModel bool, finalState, finalErr string, observed *sweepReplySnapshot) error {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()

	a.mu.Lock()
	if observed != nil && (!run.isOpen() || run.State != observed.state || run.Replies != observed.replies) {
		a.mu.Unlock()
		return nil
	}
	liveID := run.LiveMessageID
	canEditLive := a.canEditLiveMessage(run, a.now())
	chatJID := run.ChatJID
	a.mu.Unlock()

	suffix := a.cfg().agentReplySuffix()
	chunks := splitWhatsAppReply(text, suffix, whatsappAgentChunkRunes)
	if len(chunks) == 0 {
		return nil
	}
	for _, chunk := range chunks {
		if a.readsAsRequest(chunk) {
			a.logf("whatsapp agent: reply for %s refused: reads as a request", run.MessageID)
			return errReadsAsRequest
		}
	}

	var sentIDs []string
	var err error
	reusedLive := false
	if len(chunks) == 1 && liveID != "" && canEditLive && a.conn != nil && a.conn.backend != nil && a.conn.backend.IsConnected() {
		editCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		editErr := a.conn.backend.EditText(editCtx, chatJID, liveID, chunks[0])
		cancel()
		if editErr == nil {
			reusedLive = true
			sentIDs = []string{liveID}
			if a.conn.store != nil {
				_ = a.conn.store.ApplyEdit(chatJID, liveID, chunks[0])
			}
		} else if !liveEditCanFallback(editErr) {
			return editErr
		} else {
			a.logf("whatsapp agent: live edit fallback for %s (%v); sending quoted reply instead", run.MessageID, editErr)
		}
	}
	if !reusedLive {
		sentIDs, err = a.sendRawQuotedChunks(ctx, run, chunks)
		if err != nil {
			return err
		}
	}

	nowUTC := a.now().UTC()
	a.mu.Lock()
	if reusedLive {
		run.LiveMessageID, run.LiveCreatedAt, run.LiveDigest, run.LiveUpdatedAt, run.LiveEdits = "", nil, "", nil, 0
	}
	run.Replies++
	for _, id := range sentIDs {
		if id == "" {
			continue
		}
		if run.ReplyID == "" {
			run.ReplyID = id
		}
		if !slices.Contains(run.ReplyIDs, id) {
			run.ReplyIDs = append(run.ReplyIDs, id)
		}
	}
	run.PostTries = 0
	run.PostRetryAt = nil
	run.PendingFallbackBody = ""
	run.PendingFallbackError = ""
	if final {
		run.State = finalState
		run.EndedAt = &nowUTC
		if finalErr != "" {
			run.Error = finalErr
		}
	} else if run.isOpen() {
		run.State = "waiting"
	}
	hadLiveLeft := run.LiveMessageID != ""
	a.mu.Unlock()
	a.save()

	if hadLiveLeft && final {
		a.retireLiveProgressSendLocked(ctx, run)
	}
	if byModel {
		firstID := ""
		if len(sentIDs) > 0 {
			firstID = sentIDs[0]
		}
		a.recordSent(ctx, run, text, firstID)
	}
	return nil
}

func (a *agentRunner) replyInChat(ctx context.Context, run *AgentRun, text, suffix string) ([]string, error) {
	chunks := splitWhatsAppReply(text, suffix, whatsappAgentChunkRunes)
	if len(chunks) == 0 {
		return nil, nil
	}
	return a.sendRawQuotedChunks(ctx, run, chunks)
}

func (a *agentRunner) sendRawQuotedChunks(ctx context.Context, run *AgentRun, chunks []string) ([]string, error) {
	if a.conn == nil || a.conn.backend == nil || !a.conn.backend.IsConnected() {
		return nil, errNotConnected
	}
	quote := run.quoteMessage()
	if a.conn.store != nil {
		if m, ok, err := a.conn.store.GetMessage(run.ChatJID, run.MessageID); err == nil && ok {
			if m.EphemeralExpiration == 0 {
				m.EphemeralExpiration = run.EphemeralExpiration
			}
			quote = m
		}
	}
	out := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		rec, err := a.conn.backend.SendText(ctx, run.ChatJID, chunk, &quote)
		if err != nil {
			return out, err
		}
		a.recordSentID(run.ChatJID, rec.ID)
		a.recordLocalSent(run.ChatJID, rec, chunk, &quote)
		out = append(out, rec.ID)
	}
	return out, nil
}

func (a *agentRunner) recordLocalSent(chatJID string, receipt SendReceipt, text string, quote *Message) {
	if a.conn == nil || a.conn.store == nil {
		return
	}
	a.conn.mu.Lock()
	selfJID := a.conn.selfJID
	a.conn.mu.Unlock()
	msg := Message{
		ChatJID:    chatJID,
		ID:         receipt.ID,
		SenderJID:  selfJID,
		SenderName: "我",
		Mine:       true,
		Type:       "TEXT",
		Text:       text,
		At:         receipt.At,
	}
	if quote != nil {
		msg.ReplyToID = quote.ID
		msg.ReplyToSender = quote.SenderJID
		msg.ReplyToText = clipRunes(oneLine(quote.Text), 200)
	}
	_, _ = a.conn.store.UpsertMessageWithOptions(msg, Chat{JID: chatJID, Kind: ChatKind(chatJID)}, true, true)
}

func (a *agentRunner) postPendingFallback(ctx context.Context, r *AgentRun, now time.Time) {
	a.mu.Lock()
	body := r.PendingFallbackBody
	finalErr := r.PendingFallbackError
	if body == "" || (r.PostRetryAt != nil && now.Before(*r.PostRetryAt)) {
		a.mu.Unlock()
		return
	}
	observed := sweepReplySnapshot{state: r.State, replies: r.Replies}
	a.mu.Unlock()

	if err := a.postReplyOpts(ctx, r, body, true, false, "failed", finalErr, &observed); err != nil {
		a.postFailed(ctx, r, err, now)
	}
}

func (a *agentRunner) postFailed(ctx context.Context, run *AgentRun, err error, now time.Time) {
	a.mu.Lock()
	run.PostTries++
	tries := run.PostTries
	if tries >= agentPostTries {
		ended := now.UTC()
		run.State = "failed"
		run.EndedAt = &ended
		run.Error = fmt.Sprintf("reply delivery failed after %d attempts: %s", tries, scrubError(err))
		run.PendingFallbackBody = ""
		run.PendingFallbackError = ""
		run.PostRetryAt = nil
		a.mu.Unlock()
		a.logf("whatsapp agent: giving up reply to %s after %d attempts: %v", run.MessageID, tries, err)
		a.save()
		a.retireLiveProgress(ctx, run)
		return
	}
	wait := min(agentPostBackoff<<(tries-1), agentPostBackoffMax)
	next := now.Add(wait).UTC()
	run.PostRetryAt = &next
	a.mu.Unlock()
	a.logf("whatsapp agent: reply to %s failed (try %d/%d): %v; retry in %s", run.MessageID, tries, agentPostTries, err, wait)
	a.save()
}

func (a *agentRunner) working(ctx context.Context, run *AgentRun, now time.Time, waiting bool) {
	a.mu.Lock()
	if run.Working || !run.isOpen() || run.LiveMessageID != "" {
		a.mu.Unlock()
		return
	}
	run.Working = true
	a.mu.Unlock()
	text := "正在工作中，完成后会回复在这里。"
	if waiting {
		text = "请求已排队，正在等待处理，完成后会回复在这里。"
	}
	ids, err := a.replyInChat(ctx, run, text, a.cfg().agentReplySuffix())
	if err != nil {
		a.mu.Lock()
		run.Working = false
		a.mu.Unlock()
		a.logf("whatsapp agent: working note for %s: %v", run.MessageID, err)
		return
	}
	a.mu.Lock()
	for _, id := range ids {
		if id != "" && !slices.Contains(run.ReplyIDs, id) {
			run.ReplyIDs = append(run.ReplyIDs, id)
		}
	}
	a.mu.Unlock()
	a.save()
}

// --- Background sweep loop and Hub session transcript inspection ---

type hubUndelivered struct {
	ClientMsgID string `json:"client_msg_id"`
	State       string `json:"state"`
	Error       string `json:"error"`
}

type hubSession struct {
	MachineID     string           `json:"machine_id"`
	SessionID     string           `json:"session_id"`
	Status        string           `json:"status"`
	State         string           `json:"state"`
	Starting      bool             `json:"starting"`
	Rev           int64            `json:"rev"`
	UpdatedAt     time.Time        `json:"updated_at"`
	ContextTokens int              `json:"context_tokens"`
	ContextWindow int              `json:"context_window"`
	TurnError     string           `json:"turn_error"`
	WokeByTask    bool             `json:"woke_by_task"`
	Undelivered   []hubUndelivered `json:"undelivered"`
	Queued        []hubUndelivered `json:"queued"`
	QueuedRelayed int              `json:"queued_relayed"`
}

func (s hubSession) busy() bool {
	if s.Starting || s.Status == "working" || s.Status == "running" || s.Status == "starting" || s.State == "working" {
		return true
	}
	return false
}

func (s hubSession) hasPendingDelivery(clientMsgID string) (waiting bool, failedErr string) {
	if clientMsgID == "" {
		return false, ""
	}
	for _, u := range append(append([]hubUndelivered(nil), s.Undelivered...), s.Queued...) {
		if u.ClientMsgID == clientMsgID {
			if u.State == "failed" || u.Error != "" {
				return false, firstNonEmpty(u.Error, "delivery failed")
			}
			return true, ""
		}
	}
	return false, ""
}

type hubStoredItem struct {
	Complete bool `json:"complete"`
}

type hubTurnItem struct {
	ID                string         `json:"id"`
	Seq               int            `json:"seq"`
	Role              string         `json:"role"`
	Kind              string         `json:"kind"`
	Text              string         `json:"text"`
	ClientMsgID       string         `json:"client_msg_id"`
	TS                time.Time      `json:"ts"`
	Narration         bool           `json:"narration"`
	Quiet             bool           `json:"quiet"`
	Withdrawn         bool           `json:"withdrawn"`
	Wake              bool           `json:"wake"`
	IsError           bool           `json:"is_error"`
	FullSize          int            `json:"full_size"`
	SourceFingerprint string         `json:"source_fingerprint"`
	Stored            *hubStoredItem `json:"stored"`
}

func (it *hubTurnItem) finalText() bool {
	return it.Role == "assistant" && it.Kind == "text" && !it.Narration && !it.Quiet &&
		!it.Withdrawn && !it.IsError && strings.TrimSpace(it.Text) != ""
}

func isSweepUserPrompt(it hubTurnItem) bool {
	return it.Role == "user" && !it.Withdrawn && !it.Wake
}

func (a *agentRunner) loop(ctx context.Context) {
	a.mu.Lock()
	a.baseCtx = ctx
	a.mu.Unlock()
	ticker := time.NewTicker(agentSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if a.cfg().Agent {
				a.sweep(ctx, a.now())
			}
		}
	}
}

func (a *agentRunner) fetchSession(ctx context.Context, r *AgentRun) (hubSession, bool) {
	if a.hub == nil || r == nil || r.MachineID == "" || r.SessionID == "" {
		return hubSession{}, false
	}
	var list struct {
		Sessions []hubSession `json:"sessions"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	q := url.Values{"machine_id": {r.MachineID}, "session_id": {r.SessionID}}
	if err := a.hub.call(cctx, http.MethodGet, "/api/v1/sessions", q, &list); err != nil {
		return hubSession{}, false
	}
	for _, s := range list.Sessions {
		if s.MachineID == r.MachineID && s.SessionID == r.SessionID {
			return s, true
		}
	}
	return hubSession{}, false
}

func (a *agentRunner) fetchItems(ctx context.Context, r *AgentRun, turns int) ([]hubTurnItem, error) {
	if a.hub == nil {
		return nil, errors.New("hub unavailable")
	}
	var out struct {
		Items []hubTurnItem `json:"items"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	path := fmt.Sprintf("/api/v1/sessions/%s/%s/items", url.PathEscape(r.MachineID), url.PathEscape(r.SessionID))
	q := url.Values{"turns": {fmt.Sprintf("%d", turns)}}
	if err := a.hub.call(cctx, http.MethodGet, path, q, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

func (a *agentRunner) fetchFullItemText(ctx context.Context, r *AgentRun, item hubTurnItem) (string, bool) {
	if a.hub == nil || strings.TrimSpace(item.ID) == "" {
		return "", false
	}
	var full hubTurnItem
	path := fmt.Sprintf("/api/v1/sessions/%s/%s/items/%s/full", url.PathEscape(r.MachineID), url.PathEscape(r.SessionID), url.PathEscape(item.ID))
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := a.hub.call(cctx, http.MethodGet, path, nil, &full); err != nil || !full.finalText() || full.ID != item.ID || full.FullSize != 0 {
		return "", false
	}
	return full.Text, true
}

func (a *agentRunner) openTodoSessions(ctx context.Context) map[string]bool {
	if a.hub == nil {
		return nil
	}
	var out struct {
		Todos []struct {
			SessionID string `json:"session_id"`
			Status    string `json:"status"`
			DoneAt    string `json:"done_at"`
		} `json:"todos"`
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.hub.call(cctx, http.MethodGet, "/api/v1/todos", nil, &out); err != nil {
		return nil
	}
	busy := map[string]bool{}
	for _, td := range out.Todos {
		if td.SessionID != "" && td.DoneAt == "" && td.Status != "done" && td.Status != "cancelled" {
			busy[td.SessionID] = true
		}
	}
	return busy
}

type sweepTurnResult struct {
	anchored        bool
	turnHasInput    bool
	hasNextUserTurn bool
	answer          string
	answerItem      *hubTurnItem
}

func extractSweepTurn(items []hubTurnItem, r *AgentRun, soleRun bool) sweepTurnResult {
	var res sweepTurnResult
	if len(items) == 0 {
		return res
	}
	turnStart := -1
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if !isSweepUserPrompt(it) {
			continue
		}
		if r.ClientMsgID != "" && it.ClientMsgID == r.ClientMsgID {
			turnStart = i + 1
			res.anchored = true
			res.turnHasInput = true
			break
		}
		if strings.Contains(it.Text, "request 填 "+r.MessageID) {
			turnStart = i + 1
			res.anchored = true
			res.turnHasInput = true
			break
		}
	}
	if turnStart < 0 && soleRun {
		for i := len(items) - 1; i >= 0; i-- {
			if isSweepUserPrompt(items[i]) {
				turnStart = i + 1
				res.turnHasInput = true
				break
			}
		}
	}
	if turnStart < 0 || turnStart > len(items) {
		return res
	}
	turnEnd := len(items)
	for i := turnStart; i < len(items); i++ {
		if isSweepUserPrompt(items[i]) {
			turnEnd = i
			res.hasNextUserTurn = true
			break
		}
	}
	for i := turnEnd - 1; i >= turnStart; i-- {
		it := &items[i]
		if it.finalText() {
			res.answer = it.Text
			res.answerItem = it
			break
		}
	}
	return res
}

// sweep checks all open /agent runs, refreshes live progress, delivers fallback answers when a
// session finishes without calling whatsapp_agent_reply, and retries failed deliveries.
func (a *agentRunner) sweep(ctx context.Context, now time.Time) {
	a.stoppedInApp(ctx)

	a.mu.Lock()
	open := make([]*AgentRun, 0, len(a.runs))
	for _, r := range a.runs {
		if r != nil && (r.isOpen() || r.PendingFallbackBody != "") {
			open = append(open, r)
		}
	}
	a.mu.Unlock()
	if len(open) == 0 {
		return
	}

	var openTodos map[string]bool
	todosLoaded := false

	for _, r := range open {
		a.mu.Lock()
		if r.PendingFallbackBody != "" {
			a.mu.Unlock()
			a.postPendingFallback(ctx, r, now)
			continue
		}
		if !r.isOpen() || r.SessionID == "" {
			a.mu.Unlock()
			continue
		}
		if r.PostRetryAt != nil && now.Before(*r.PostRetryAt) {
			a.mu.Unlock()
			continue
		}
		age := now.Sub(r.StartedAt)
		if age > agentKeep {
			ended := now.UTC()
			r.State = "failed"
			r.EndedAt = &ended
			r.Error = "timed out after 72h"
			a.mu.Unlock()
			a.save()
			a.retireLiveProgress(ctx, r)
			continue
		}
		observed := sweepReplySnapshot{state: r.State, replies: r.Replies}
		mainSession := r.MainSession
		a.mu.Unlock()

		superseded := a.supersededByNewerRun(r)
		sess, ok := a.fetchSession(ctx, r)
		if !ok {
			continue
		}
		waitingDelivery, deliveryErr := sess.hasPendingDelivery(r.ClientMsgID)
		if deliveryErr != "" {
			a.mu.Lock()
			r.PendingFallbackBody = agentFailedTurnNotice
			r.PendingFallbackError = deliveryErr
			a.mu.Unlock()
			a.save()
			a.postPendingFallback(ctx, r, now)
			continue
		}
		if sess.busy() || waitingDelivery {
			a.updateLiveProgress(ctx, r, now, mainSession, superseded)
			if !r.Working {
				if waitingDelivery && age >= agentBusyFeedbackAfter {
					a.working(ctx, r, now, true)
				} else if age >= agentWorkingAfter {
					a.working(ctx, r, now, false)
				}
			}
			continue
		}

		turns := 6
		if mainSession {
			turns = 10
		}
		items, err := a.fetchItems(ctx, r, turns)
		if err != nil {
			continue
		}
		soleRun := !mainSession && a.soleRunInSession(r)
		tr := extractSweepTurn(items, r, soleRun)

		if !tr.turnHasInput {
			if r.ClientMsgID != "" {
				a.mu.Lock()
				if r.NotDeliveredSince == nil {
					t := now.UTC()
					r.NotDeliveredSince = &t
					a.mu.Unlock()
					a.save()
					continue
				}
				waited := now.Sub(*r.NotDeliveredSince)
				if waited >= agentNotDeliveredGrace {
					r.PendingFallbackBody = agentNotDeliveredText
					r.PendingFallbackError = "message not delivered"
					a.mu.Unlock()
					a.save()
					a.postPendingFallback(ctx, r, now)
					continue
				}
				a.mu.Unlock()
			}
			continue
		}

		if tr.answer != "" {
			answer := tr.answer
			if tr.answerItem != nil && tr.answerItem.FullSize > 0 {
				full, ok := a.fetchFullItemText(ctx, r, *tr.answerItem)
				if !ok {
					continue
				}
				answer = full
			}
			if err := a.postReplyOpts(ctx, r, answer, true, true, "replied", "", &observed); err != nil {
				a.postFailed(ctx, r, err, now)
			}
			continue
		}

		// No answer text yet: check if delegated todos are still running on this session.
		if !todosLoaded {
			openTodos = a.openTodoSessions(ctx)
			todosLoaded = true
		}
		if openTodos[r.SessionID] {
			a.updateLiveProgress(ctx, r, now, mainSession, superseded)
			if !r.Working && age >= agentBusyFeedbackAfter {
				a.working(ctx, r, now, false)
			}
			continue
		}

		if sess.TurnError != "" {
			a.mu.Lock()
			r.PendingFallbackBody = agentFailedTurnNotice
			r.PendingFallbackError = sess.TurnError
			a.mu.Unlock()
			a.save()
			a.postPendingFallback(ctx, r, now)
			continue
		}

		a.mu.Lock()
		if r.State == "waiting" {
			// Run already posted an interim reply and is waiting on async work; don't overwrite with empty notice.
			a.mu.Unlock()
			continue
		}
		if r.EmptySince == nil {
			t := now.UTC()
			r.EmptySince = &t
			a.mu.Unlock()
			a.save()
			continue
		}
		waited := now.Sub(*r.EmptySince)
		if waited >= agentEmptyGrace {
			r.PendingFallbackBody = agentEmptyAnswer
			r.PendingFallbackError = "empty turn answer"
			a.mu.Unlock()
			a.save()
			a.postPendingFallback(ctx, r, now)
			continue
		}
		a.mu.Unlock()
	}
}
