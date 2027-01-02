package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

const eventMessageReceive = "im.message.receive_v1"

// messageEnvelope is the subset of the Feishu schema 2.0 event envelope the bot reads.
type messageEvent struct {
	Header struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		AppID     string `json:"app_id"`
	} `json:"header"`
	Event struct {
		Sender struct {
			SenderID struct {
				OpenID string `json:"open_id"`
			} `json:"sender_id"`
			SenderType string `json:"sender_type"`
		} `json:"sender"`
		Message struct {
			MessageID   string    `json:"message_id"`
			RootID      string    `json:"root_id"`
			ParentID    string    `json:"parent_id"`
			ThreadID    string    `json:"thread_id"`
			ChatID      string    `json:"chat_id"`
			ChatType    string    `json:"chat_type"`
			MessageType string    `json:"message_type"`
			Content     string    `json:"content"`
			Mentions    []mention `json:"mentions"`
		} `json:"message"`
	} `json:"event"`
}

type mention struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	ID   struct {
		OpenID  string `json:"open_id"`
		UserID  string `json:"user_id"`
		UnionID string `json:"union_id"`
	} `json:"id"`
}

// handlePayload decodes and verifies one assembled event frame, hands accepted messages to the host and
// returns nil for every event the bot deliberately ignores. A non-nil error means the host did not confirm
// receipt, so the connection answers the platform with a failure code and Feishu redelivers.
func (s *Service) handlePayload(ctx context.Context, payload []byte) ([]byte, error) {
	var env messageEvent
	if err := json.Unmarshal(payload, &env); err != nil {
		// A frame we cannot decode cannot become a message; redelivery would repeat the same bytes.
		s.cfg.logf("lark bot: unreadable event: %v", err)
		return nil, nil
	}
	if env.Header.EventType == cardActionTrigger {
		return s.handleCardAction(ctx, payload)
	}
	if env.Header.EventType != eventMessageReceive {
		return nil, nil
	}
	if env.Header.AppID != s.cfg.appID {
		s.cfg.logf("lark bot: ignore event from another app")
		return nil, nil
	}

	m := env.Event.Message
	sender := env.Event.Sender.SenderID.OpenID
	if env.Event.Sender.SenderType != "user" || sender == "" {
		return nil, nil // only real people; apps and bots never enter the owner or guest path
	}
	if m.MessageID == "" || m.ChatID == "" {
		return nil, nil
	}

	who, err := s.cfg.identity(ctx, "")
	if err != nil {
		return nil, err
	}
	ownerID := who.Owner
	if ownerID == "" {
		return nil, nil
	}
	botID, err := s.botOpenID(ctx)
	if err != nil {
		return nil, err
	}
	chatKind, topicID, topicRoot := routeChat(m.ChatType, m.ThreadID, m.RootID, m.MessageID)

	switch m.ChatType {
	case "p2p":
		if sender != ownerID || m.ChatID != who.Chat {
			return nil, nil // another person's private chat: no owner authority, no guest path for the bot DM
		}
	case "group":
		mustMention, enabled := who.Groups[m.ChatID]
		if sender != ownerID {
			mustMention, enabled = true, who.Visitors[m.ChatID]
		}
		if !enabled || mustMention && !mentionsBot(m.Mentions, botID) {
			return nil, nil
		}
	default:
		return nil, nil
	}

	isOwner := m.ChatType == "p2p" || sender == ownerID
	owner := isOwner
	msg := wire.ChannelMessage{
		ID:        m.MessageID,
		ChatID:    m.ChatID,
		ChatKind:  chatKind,
		TopicID:   topicID,
		TopicRoot: topicRoot,
		ReplyTo:   m.ParentID,
		Owner:     &owner,
	}

	if !isOwner {
		// Visitors in enabled groups are restricted to text/post mentions without resource fetches.
		if m.MessageType != "text" && m.MessageType != "post" {
			return nil, nil
		}
		text, err := extractText(m.MessageType, m.Content, m.Mentions)
		if err != nil {
			return nil, nil
		}
		text = stripGroupLeadingMentions(text, m.Mentions)
		if strings.TrimSpace(text) == "" {
			return nil, nil
		}
		msg.Text = text
		// Explicit false plus the guest descriptor is what old hosts still reject safely (blueprint 5.4, T7).
		msg.Guest = &wire.ChannelGuestIdentity{
			Version:   2,
			SenderID:  wire.ChannelGuestSenderID(sender),
			ChatID:    wire.ChannelGuestChatID(m.ChatID),
			Trigger:   "mention",
			RequestID: wire.ChannelGuestRequestID(m.MessageID),
		}
		if err := s.keepVisitor(ctx, who, msg); err != nil {
			return nil, err
		}
		if err := s.receive(ctx, msg); err != nil {
			return nil, err
		}
		return nil, nil
	}

	inTopic := topicID != "" || strings.TrimSpace(m.ThreadID) != ""
	var media []inboundMedia
	isMergeForward := false
	switch m.MessageType {
	case "text":
		text, err := extractText("text", m.Content, m.Mentions)
		if err != nil {
			return nil, nil
		}
		if m.ChatType == "group" {
			text = stripGroupLeadingMentions(text, m.Mentions)
		}
		msg.Text = text
	case "post":
		text, postMedia, hasVideo, err := extractPost(m.MessageID, m.Content, m.Mentions)
		if err != nil {
			return nil, nil
		}
		if m.ChatType == "group" {
			text = stripGroupLeadingMentions(text, m.Mentions)
		}
		msg.Text = text
		media = append(media, postMedia...)
		if hasVideo {
			msg.Unsupported = append(msg.Unsupported, s.message("unsupported_video"))
		}
	case "image":
		var body struct {
			ImageKey string `json:"image_key"`
		}
		if json.Unmarshal([]byte(m.Content), &body) == nil && strings.TrimSpace(body.ImageKey) != "" {
			media = append(media, inboundMedia{messageID: m.MessageID, kind: "image", key: strings.TrimSpace(body.ImageKey)})
		} else {
			msg.Unsupported = append(msg.Unsupported, s.message("unsupported_image_failed"))
		}
	case "file":
		var body struct {
			FileKey  string `json:"file_key"`
			FileName string `json:"file_name"`
		}
		if json.Unmarshal([]byte(m.Content), &body) == nil && strings.TrimSpace(body.FileKey) != "" {
			media = append(media, inboundMedia{
				messageID: m.MessageID,
				kind:      "file",
				key:       strings.TrimSpace(body.FileKey),
				name:      strings.TrimSpace(body.FileName),
			})
		} else {
			msg.Unsupported = append(msg.Unsupported, fmt.Sprintf(s.message("unsupported_file_failed"), safeUploadFileName(body.FileName)))
		}
	case "merge_forward":
		// Topic group safety rule: never expand merged forwards inside a topic thread.
		if !inTopic {
			isMergeForward = true
		}
	case "audio":
		msg.Unsupported = append(msg.Unsupported, s.message("unsupported_audio"))
	case "media":
		msg.Unsupported = append(msg.Unsupported, s.message("unsupported_video"))
	case "sticker":
		msg.Unsupported = append(msg.Unsupported, s.message("unsupported_sticker"))
	default:
		msg.Unsupported = append(msg.Unsupported, fmt.Sprintf(s.message("unsupported_type"), sanitizeMsgType(m.MessageType)))
	}

	// Topic group safety rule: never expand quoted parent messages or quoted media inside a topic thread.
	needsQuote := m.ParentID != "" && !inTopic
	needsAsync := len(media) > 0 || isMergeForward || needsQuote

	if !needsAsync {
		if m.ChatType == "p2p" {
			s.trackPrivateForwardState(m.MessageID, m.ParentID, m.MessageType, msg.Text)
		}
		msg.Unsupported = dedupeStrings(msg.Unsupported)
		if isEmptyMessage(msg) {
			return nil, nil
		}
		if err := s.receive(ctx, msg); err != nil {
			return nil, err
		}
		return nil, nil
	}

	return nil, s.dispatchAsyncInbound(ctx, asyncInboundJob{
		msg:            msg,
		chatType:       m.ChatType,
		msgType:        m.MessageType,
		parentID:       m.ParentID,
		media:          media,
		isMergeForward: isMergeForward,
		needsQuote:     needsQuote,
	})
}

type asyncInboundJob struct {
	msg            wire.ChannelMessage
	chatType       string
	msgType        string
	parentID       string
	media          []inboundMedia
	isMergeForward bool
	needsQuote     bool
	pendingFwd     *pendingForward
}

// trackPrivateForwardState releases any waiting private merge_forward when a fast-path DM message arrives.
func (s *Service) trackPrivateForwardState(msgID, parentID, msgType, text string) {
	s.inboundMu.Lock()
	defer s.inboundMu.Unlock()
	now := s.cfg.now()
	pruneTimestampMap(s.carriedForwards, now, carriedForwardTTL, maxCarriedEntries)
	pruneTimestampMap(s.recentNoteParents, now, carriedForwardTTL, maxCarriedEntries)
	isNote := canBeForwardNote(msgType, text, parentID)
	for fid, f := range s.pendingForwards {
		if isNote && fid == parentID && now.Before(f.until) {
			f.settle(msgID)
			s.carriedForwards[fid] = now
		} else {
			f.settle("")
		}
	}
	if isNote {
		s.recentNoteParents[parentID] = now
	}
}

// dispatchAsyncInbound deduplicates by message_id, updates private forward-with-note state, and hands
// slow resource/message fetches off the long-connection ACK path to a bounded worker pool.
func (s *Service) dispatchAsyncInbound(ctx context.Context, job asyncInboundJob) error {
	s.inboundMu.Lock()
	now := s.cfg.now()
	pruneSeenInbound(s.seenInbound, now)
	pruneTimestampMap(s.carriedForwards, now, carriedForwardTTL, maxCarriedEntries)
	pruneTimestampMap(s.recentNoteParents, now, carriedForwardTTL, maxCarriedEntries)

	id := job.msg.ID
	if _, exists := s.seenInbound[id]; exists {
		s.inboundMu.Unlock()
		return nil
	}

	if job.chatType == "p2p" && job.isMergeForward {
		_, carried := s.carriedForwards[id]
		_, notedFirst := s.recentNoteParents[id]
		if carried || notedFirst {
			s.carriedForwards[id] = now
			s.seenInbound[id] = seenEntry{at: now, inFlight: false}
			s.inboundMu.Unlock()
			return nil
		}
	}

	if s.inboundPending >= maxInboundPending {
		s.inboundMu.Unlock()
		return errInboundOverloaded
	}

	if job.chatType == "p2p" {
		isNote := canBeForwardNote(job.msgType, job.msg.Text, job.parentID)
		for fid, f := range s.pendingForwards {
			if isNote && fid == job.parentID && now.Before(f.until) {
				f.settle(id)
				s.carriedForwards[fid] = now
			} else {
				f.settle("")
			}
		}
		if isNote {
			s.recentNoteParents[job.parentID] = now
		}
	}

	s.seenInbound[id] = seenEntry{at: now, inFlight: true}
	s.inboundPending++
	if job.chatType == "p2p" && job.isMergeForward {
		pf := &pendingForward{until: now.Add(s.cfg.forwardNoteWait), settled: make(chan struct{})}
		s.pendingForwards[id] = pf
		job.pendingFwd = pf
	}
	workerCtx := s.runCtx
	if workerCtx == nil {
		workerCtx = ctx
	}
	s.inboundWG.Add(1)
	s.inboundMu.Unlock()

	go s.runAsyncInbound(workerCtx, job)
	return nil
}

func (s *Service) runAsyncInbound(ctx context.Context, job asyncInboundJob) {
	defer s.inboundWG.Done()
	delivered := false
	defer func() {
		s.finishAsyncInbound(job.msg.ID, job.pendingFwd, delivered)
	}()

	if job.pendingFwd != nil {
		proceed, suppressed := s.waitForwardAlone(ctx, job.msg.ID, job.pendingFwd)
		if suppressed {
			delivered = true
			return
		}
		if !proceed {
			return
		}
	}

	select {
	case s.inboundSem <- struct{}{}:
		defer func() { <-s.inboundSem }()
	case <-ctx.Done():
		return
	}

	if job.isMergeForward {
		fwd, ferr := s.expandMergeForward(ctx, job.msg.ID, nil)
		if ferr != nil {
			if ctx.Err() != nil {
				return
			}
			s.cfg.logf("lark bot: expand merge_forward: %v", ferr)
			job.msg.Unsupported = append(job.msg.Unsupported, s.message("unsupported_forward"))
		} else {
			job.msg.Forward = fwd
		}
	}

	if job.needsQuote {
		quotedMedia, qerr := s.resolveQuote(ctx, job.parentID, job.msgType, &job.msg)
		if qerr != nil {
			return
		}
		job.media = append(job.media, quotedMedia...)
	}

	if len(job.media) > 0 {
		if err := s.attachMedia(ctx, &job.msg, job.media); err != nil {
			return
		}
	}

	job.msg.Unsupported = dedupeStrings(job.msg.Unsupported)
	if isEmptyMessage(job.msg) {
		delivered = true
		return
	}

	if err := s.receive(ctx, job.msg); err != nil {
		s.cfg.logf("lark bot: async receive: %v", scrubError(err, ""))
		return
	}
	delivered = true
}

func (s *Service) finishAsyncInbound(id string, pf *pendingForward, delivered bool) {
	s.inboundMu.Lock()
	defer s.inboundMu.Unlock()
	s.inboundPending--
	if pf != nil && s.pendingForwards[id] == pf {
		delete(s.pendingForwards, id)
	}
	if delivered {
		s.seenInbound[id] = seenEntry{at: s.cfg.now(), inFlight: false}
	} else {
		delete(s.seenInbound, id)
	}
}

// waitForwardAlone waits for a private merge_forward's paired note using s.cfg.wait (zero real sleep in tests).
// It returns proceed=true when the forward should be delivered on its own, or suppressed=true when its note carried it.
func (s *Service) waitForwardAlone(ctx context.Context, id string, f *pendingForward) (proceed, suppressed bool) {
	s.inboundMu.Lock()
	_, carried := s.carriedForwards[id]
	alreadyOver := f.over
	remaining := f.until.Sub(s.cfg.now())
	s.inboundMu.Unlock()

	if !carried && !alreadyOver && remaining > 0 {
		waitCtx, cancelWait := context.WithCancel(ctx)
		waitDone := make(chan error, 1)
		waitFn := s.cfg.wait
		if waitFn == nil {
			waitFn = waitTimer
		}
		go func() {
			waitDone <- waitFn(waitCtx, remaining)
		}()
		select {
		case <-f.settled:
			cancelWait()
			<-waitDone
		case <-waitDone:
			cancelWait()
		case <-ctx.Done():
			cancelWait()
			<-waitDone
		}
	}

	s.inboundMu.Lock()
	defer s.inboundMu.Unlock()
	if s.pendingForwards[id] == f {
		delete(s.pendingForwards, id)
	}
	noteID := f.noteID
	_, carried = s.carriedForwards[id]
	if carried || noteID != "" {
		return false, true
	}
	if ctx.Err() != nil {
		return false, false
	}
	return true, false
}

// waitInbound waits for all in-flight async inbound workers to finish (tests).
func (s *Service) waitInbound(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.inboundWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func stripGroupLeadingMentions(text string, mentions []mention) string {
	text = strings.TrimSpace(text)
	for _, m := range mentions {
		if name := strings.TrimSpace(m.Name); name != "" && strings.HasPrefix(text, "@"+name) {
			rest := strings.TrimPrefix(text, "@"+name)
			if rest == "" || strings.TrimSpace(rest) != rest {
				text = strings.TrimSpace(rest)
			}
		}
	}
	return text
}

func isEmptyMessage(m wire.ChannelMessage) bool {
	return strings.TrimSpace(m.Text) == "" &&
		len(m.Images) == 0 &&
		len(m.Files) == 0 &&
		strings.TrimSpace(m.Quote) == "" &&
		strings.TrimSpace(m.Forward) == "" &&
		len(m.Unsupported) == 0
}

func routeChat(chatType, threadID, rootID, messageID string) (kind, topicID, topicRoot string) {
	if chatType != "group" {
		return "direct", "", ""
	}
	if threadID != "" {
		topicRoot = messageID
		if rootID != "" && rootID != messageID {
			topicRoot = rootID
		}
		return "topic", threadID, topicRoot
	}
	if rootID != "" {
		return "group", "", rootID
	}
	return "group", "", messageID
}

func mentionsBot(mentions []mention, botID string) bool {
	for _, m := range mentions {
		if m.ID.OpenID == botID {
			return true
		}
	}
	return false
}

// extractText reads the text or rich-text content and replaces the platform's @_user_N placeholders with the
// mention names, so the host never sees internal keys.
func extractText(msgType, content string, mentions []mention) (string, error) {
	switch msgType {
	case "text":
		var body struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(content), &body); err != nil {
			return "", err
		}
		return resolvePlaceholders(body.Text, mentions), nil
	case "post":
		return extractPostText(content, mentions)
	default:
		return "", fmt.Errorf("unsupported message type %q", msgType)
	}
}

type mentionRule struct {
	key         string
	replacement string
}

func isMentionTokenByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func resolvePlaceholders(text string, mentions []mention) string {
	return strings.TrimSpace(replacePlaceholders(text, mentions))
}

// replacePlaceholders rewrites mention keys in one left-to-right pass, preferring the longest whole-token
// match at each offset so shorter prefixes (such as @_user_1 vs @_user_10) never collide and substituted
// display names containing mention keys are never re-scanned.
func replacePlaceholders(text string, mentions []mention) string {
	if text == "" || len(mentions) == 0 {
		return text
	}
	rules := make([]mentionRule, 0, len(mentions))
	indexByKey := make(map[string]int, len(mentions))
	var firstBytes [256]bool
	for _, m := range mentions {
		if m.Key == "" {
			continue
		}
		replacement := ""
		if name := strings.TrimSpace(m.Name); name != "" {
			replacement = "@" + name
		}
		if idx, exists := indexByKey[m.Key]; exists {
			if rules[idx].replacement == "" && replacement != "" {
				rules[idx].replacement = replacement
			}
			continue
		}
		indexByKey[m.Key] = len(rules)
		rules = append(rules, mentionRule{key: m.Key, replacement: replacement})
		firstBytes[m.Key[0]] = true
	}
	if len(rules) == 0 {
		return text
	}
	// Longest keys first so a shorter prefix cannot shadow a longer mention key.
	slices.SortStableFunc(rules, func(a, b mentionRule) int {
		return len(b.key) - len(a.key)
	})

	var b strings.Builder
	done := 0
	for i := 0; i < len(text); {
		if !firstBytes[text[i]] {
			i++
			continue
		}
		matched := false
		for _, r := range rules {
			if text[i] != r.key[0] || !strings.HasPrefix(text[i:], r.key) {
				continue
			}
			if isMentionTokenByte(r.key[0]) && i > 0 && isMentionTokenByte(text[i-1]) {
				continue
			}
			end := i + len(r.key)
			if isMentionTokenByte(r.key[len(r.key)-1]) && end < len(text) && isMentionTokenByte(text[end]) {
				continue
			}
			if done == 0 {
				b.Grow(len(text))
			}
			b.WriteString(text[done:i])
			b.WriteString(r.replacement)
			done = end
			i = end
			matched = true
			break
		}
		if !matched {
			i++
		}
	}
	if done == 0 {
		return text
	}
	b.WriteString(text[done:])
	return b.String()
}

// extractPostText walks a post body: title first, then every paragraph's text, at, link, markdown
// and code_block nodes in order. Placeholders are resolved per text-bearing node so already-resolved
// display names on at nodes are never re-scanned.
func extractPostText(content string, mentions []mention) (string, error) {
	text, _, _, err := extractPost("", content, mentions)
	return text, err
}

// extractPost extracts text and embedded media from the same selected post edition.
func extractPost(messageID, content string, mentions []mention) (string, []inboundMedia, bool, error) {
	var raw struct {
		Title   string       `json:"title"`
		Content [][]postNode `json:"content"`
		ZhCN    *postBody    `json:"zh_cn"`
		EnUS    *postBody    `json:"en_us"`
		JaJP    *postBody    `json:"ja_jp"`
		Default *postBody    `json:"default"`
	}
	if err := json.Unmarshal([]byte(content), &raw); err != nil {
		return "", nil, false, err
	}
	body := firstNonNil(raw.ZhCN, raw.EnUS, raw.JaJP, raw.Default)
	if body == nil && (raw.Title != "" || raw.Content != nil) {
		body = &postBody{Title: raw.Title, Content: raw.Content}
	}
	if body == nil {
		body = firstLocalePostBody(content)
	}
	if body == nil {
		// Unknown shape: keep every text-bearing node in deterministic order.
		return extractAnyText(content, mentions), nil, false, nil
	}
	var parts []string
	var media []inboundMedia
	hasVideo := false
	if title := resolvePlaceholders(body.Title, mentions); title != "" {
		parts = append(parts, title)
	}
	for _, para := range body.Content {
		var line strings.Builder
		prevSpaced := false
		flushLine := func() {
			if t := strings.TrimSpace(line.String()); t != "" {
				parts = append(parts, t)
			}
			line.Reset()
			prevSpaced = false
		}
		for _, node := range para {
			switch node.Tag {
			case "text":
				appendPostSegment(&line, &prevSpaced, replacePlaceholders(node.Text, mentions), false)
			case "md":
				appendPostSegment(&line, &prevSpaced, replacePlaceholders(node.Text, mentions), true)
			case "at":
				appendPostSegment(&line, &prevSpaced, formatPostAt(node, mentions), true)
			case "a":
				appendPostSegment(&line, &prevSpaced, formatPostLink(node, mentions), true)
			case "code_block":
				if block := formatPostCodeBlock(node); block != "" {
					flushLine()
					parts = append(parts, block)
				}
			case "img":
				if key := strings.TrimSpace(node.ImageKey); key != "" {
					media = append(media, inboundMedia{messageID: messageID, kind: "image", key: key})
				}
			case "media":
				if strings.TrimSpace(node.FileKey) != "" {
					hasVideo = true
				}
			}
		}
		flushLine()
	}
	return strings.TrimSpace(strings.Join(parts, "\n")), media, hasVideo, nil
}

type postBody struct {
	Title   string       `json:"title"`
	Content [][]postNode `json:"content"`
}

type postNode struct {
	Tag      string `json:"tag"`
	Text     string `json:"text"`
	Href     string `json:"href"`
	UserName string `json:"user_name"`
	UserID   string `json:"user_id"`
	Language string `json:"language"`
	ImageKey string `json:"image_key"`
	FileKey  string `json:"file_key"`
}

func firstNonNil(bodies ...*postBody) *postBody {
	for _, b := range bodies {
		if b != nil {
			return b
		}
	}
	return nil
}

func firstLocalePostBody(content string) *postBody {
	var byLocale map[string]json.RawMessage
	if err := json.Unmarshal([]byte(content), &byLocale); err != nil || len(byLocale) == 0 {
		return nil
	}
	keys := make([]string, 0, len(byLocale))
	for k := range byLocale {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		var candidate postBody
		if json.Unmarshal(byLocale[k], &candidate) == nil && (candidate.Title != "" || candidate.Content != nil) {
			return &candidate
		}
	}
	return nil
}

func lookupMentionName(uid string, mentions []mention) (string, bool) {
	for _, m := range mentions {
		if m.ID.OpenID == uid || m.ID.UserID == uid || m.ID.UnionID == uid || (m.Key != "" && m.Key == uid) {
			return strings.TrimSpace(m.Name), true
		}
	}
	return "", false
}

func formatPostAt(node postNode, mentions []mention) string {
	if name := strings.TrimSpace(node.UserName); name != "" {
		if clean := strings.TrimSpace(strings.TrimPrefix(name, "@")); clean != "" {
			return "@" + clean
		}
	}
	uid := strings.TrimSpace(node.UserID)
	if uid == "" {
		return ""
	}
	if strings.EqualFold(uid, "all") {
		return "@all"
	}
	if name, found := lookupMentionName(uid, mentions); found {
		if clean := strings.TrimSpace(strings.TrimPrefix(name, "@")); clean != "" {
			return "@" + clean
		}
		return ""
	}
	if clean := strings.TrimSpace(strings.TrimPrefix(uid, "@")); clean != "" {
		return "@" + clean
	}
	return ""
}

func formatPostLink(node postNode, mentions []mention) string {
	label := resolvePlaceholders(node.Text, mentions)
	href := strings.TrimSpace(node.Href)
	switch {
	case label != "" && href != "":
		if label == href {
			return href
		}
		return "[" + label + "](" + href + ")"
	case label != "":
		return label
	case href != "":
		return href
	default:
		return ""
	}
}

func formatPostCodeBlock(node postNode) string {
	code := strings.TrimRight(node.Text, "\r\n")
	if strings.TrimSpace(code) == "" {
		return ""
	}
	fenceLen, run := 3, 0
	for i := 0; i < len(code); i++ {
		if code[i] == '`' {
			run++
			fenceLen = max(fenceLen, run+1)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", fenceLen)
	lang := strings.ToLower(strings.TrimSpace(node.Language))
	return fence + lang + "\n" + code + "\n" + fence
}

func appendPostSegment(line *strings.Builder, prevSpaced *bool, seg string, spaced bool) {
	if seg == "" {
		return
	}
	if line.Len() > 0 && (*prevSpaced || spaced) {
		lastRune, _ := utf8.DecodeLastRuneInString(line.String())
		firstRune, _ := utf8.DecodeRuneInString(seg)
		if !unicode.IsSpace(lastRune) && !unicode.IsSpace(firstRune) &&
			!isPostOpeningPunct(lastRune) && !isPostClosingPunct(firstRune) {
			line.WriteByte(' ')
		}
	}
	line.WriteString(seg)
	*prevSpaced = spaced
}

func isPostOpeningPunct(r rune) bool {
	return unicode.Is(unicode.Ps, r) || unicode.Is(unicode.Pi, r) || r == '"' || r == '\''
}

func isPostClosingPunct(r rune) bool {
	if unicode.Is(unicode.Pe, r) || unicode.Is(unicode.Pf, r) {
		return true
	}
	switch r {
	case ',', '.', ':', ';', '!', '?', '"', '\'',
		'\u3001', '\u3002', '\uff0c', '\uff1a', '\uff1b', '\uff01', '\uff1f':
		return true
	default:
		return false
	}
}

// extractAnyText is the fallback for a post shape the decoder does not recognize: collect text-bearing nodes
// in deterministic key order.
func extractAnyText(content string, mentions []mention) string {
	var doc any
	if err := json.Unmarshal([]byte(content), &doc); err != nil {
		return ""
	}
	var texts []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if tag, _ := x["tag"].(string); tag != "" {
				node := postNode{Tag: tag}
				node.Text, _ = x["text"].(string)
				node.Href, _ = x["href"].(string)
				node.UserName, _ = x["user_name"].(string)
				node.UserID, _ = x["user_id"].(string)
				node.Language, _ = x["language"].(string)
				switch tag {
				case "text", "md":
					if t := resolvePlaceholders(node.Text, mentions); t != "" {
						texts = append(texts, t)
					}
				case "at":
					if t := formatPostAt(node, mentions); t != "" {
						texts = append(texts, t)
					}
				case "a":
					if t := formatPostLink(node, mentions); t != "" {
						texts = append(texts, t)
					}
				case "code_block":
					if t := formatPostCodeBlock(node); t != "" {
						texts = append(texts, t)
					}
				}
			}
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				walk(x[k])
			}
		case []any:
			for _, vv := range x {
				walk(vv)
			}
		}
	}
	walk(doc)
	return strings.TrimSpace(strings.Join(texts, "\n"))
}

var errReceiveTimeout = errors.New("channel.receive timed out")

func (s *Service) receive(ctx context.Context, m wire.ChannelMessage) error {
	recvCtx, cancel := context.WithTimeout(ctx, s.cfg.receiveTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- s.cfg.host.ChannelReceive(recvCtx, s.cfg.contribution, m)
	}()
	select {
	case err := <-done:
		return err
	case <-recvCtx.Done():
		if errors.Is(recvCtx.Err(), context.DeadlineExceeded) {
			return errReceiveTimeout
		}
		return recvCtx.Err()
	}
}
