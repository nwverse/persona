package larkgate

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type larkMediaFlag struct {
	flag string
	kind string
}

var larkCLIMediaFlags = []larkMediaFlag{
	{flag: "--image", kind: "image"},
	{flag: "--file", kind: "file"},
	{flag: "--video", kind: "video"},
	{flag: "--audio", kind: "audio"},
}

var larkCLIMediaKeyFlags = []string{
	"--file-key", "--image-key", "--file-token", "--image-token", "--image-uri",
}

// LarkVerdictPureCalls reports whether v contains only classified gated calls with no denial,
// non-call shell segments, dynamic commands, unparsed fragments, unread gates, or executable env.
func LarkVerdictPureCalls(v LarkVerdict) bool {
	return v.Deny == "" && !v.Other && !v.Unsure && !v.Unparsed && !v.Unknown && !v.Dynamic &&
		len(v.Unread) == 0 && !v.NonCallMentionsGateOrCLI && !v.ExecutableEnv
}

type parsedOutboundCall struct {
	complete    bool
	outbound    bool
	targetID    string
	targetName  string
	targetKind  proto.ApprovalMessageTargetKind
	replyTo     string
	mentions    []string
	attachments []string
	body        string
}

type parsedCLISendFlags struct {
	hasDynamic           bool
	ambiguous            bool
	hasMediaFlag         bool
	mediaBad             bool
	hasMediaKeyFlag      bool
	nonTextMsgType       bool
	msgTypeCount         int
	hasUnsupportedTarget bool

	chatID         string
	chatIDCount    int
	userID         string
	userIDCount    int
	messageID      string
	messageIDCount int

	body      string
	bodyCount int
	bodyBad   bool

	mediaKinds []string
	mediaNames []string
	mediaSeen  map[string]int
}

func safeAttachmentName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.Contains(raw, "$") || HasUnsafeDisplay(raw, false) {
		return ""
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	norm := strings.TrimRight(strings.ReplaceAll(raw, "\\", "/"), "/")
	if norm == "" {
		return ""
	}
	name := path.Base(norm)
	if name == "" || name == "." || name == ".." {
		return ""
	}
	return LarkExcerpt(name, 160)
}

func appendUniqueString(dst []string, val string) []string {
	if val == "" || slices.Contains(dst, val) {
		return dst
	}
	return append(dst, val)
}

func previewTargetKind(id string, topic bool) proto.ApprovalMessageTargetKind {
	switch {
	case topic:
		return proto.ApprovalMessageTargetTopic
	case strings.HasPrefix(id, "oc_"):
		return proto.ApprovalMessageTargetGroup
	case strings.HasPrefix(id, "ou_"):
		return proto.ApprovalMessageTargetDM
	}
	return ""
}

func localizedMediaLine(lang i18n.Lang, kind, name string) string {
	return i18n.T(lang, "node-larkgate.preview_send_"+kind, i18n.Args{"name": name})
}

func cliMediaFlagKind(key string) (string, bool) {
	for _, mf := range larkCLIMediaFlags {
		if mf.flag == key {
			return mf.kind, true
		}
	}
	return "", false
}

func isTrackedSendValueFlag(key string) bool {
	if _, ok := cliMediaFlagKind(key); ok {
		return true
	}
	if slices.Contains(larkCLIMediaKeyFlags, key) {
		return true
	}
	switch key {
	case "--text", "--markdown", "--content", "--msg-type",
		"--chat-id", "--user-id", "--message-id", "--receive-id", "--receive-id-type":
		return true
	}
	return false
}

func recordTrackedCLIFlag(res *parsedCLISendFlags, key, val string, missingVal bool) {
	if missingVal {
		res.ambiguous = true
	}
	if kind, ok := cliMediaFlagKind(key); ok {
		res.hasMediaFlag = true
		if res.mediaSeen == nil {
			res.mediaSeen = map[string]int{}
		}
		res.mediaSeen[key]++
		if missingVal || strings.TrimSpace(val) == "" || res.mediaSeen[key] > 1 {
			res.mediaBad = true
		}
		if name := safeAttachmentName(val); name != "" {
			res.mediaKinds = append(res.mediaKinds, kind)
			res.mediaNames = append(res.mediaNames, name)
		} else {
			res.mediaBad = true
		}
		return
	}
	if slices.Contains(larkCLIMediaKeyFlags, key) {
		res.hasMediaKeyFlag = true
		return
	}
	switch key {
	case "--msg-type":
		res.msgTypeCount++
		mt := strings.ToLower(strings.TrimSpace(val))
		if res.msgTypeCount > 1 || missingVal || mt == "" || mt != "text" {
			res.nonTextMsgType = true
		}
	case "--text", "--markdown":
		res.bodyCount++
		if missingVal || strings.TrimSpace(val) == "" || HasUnsafeDisplay(val, true) {
			res.bodyBad = true
			return
		}
		res.body = val
	case "--content":
		res.bodyCount++
		if missingVal || strings.TrimSpace(val) == "" {
			res.bodyBad = true
			return
		}
		text, ok := LarkPreviewContentText(val)
		if !ok || HasUnsafeDisplay(text, true) {
			res.bodyBad = true
			return
		}
		res.body = text
	case "--chat-id":
		res.chatIDCount++
		if missingVal || strings.TrimSpace(val) == "" || strings.Contains(val, "$") || HasUnsafeDisplay(val, false) {
			res.ambiguous = true
			return
		}
		res.chatID = val
	case "--user-id":
		res.userIDCount++
		if missingVal || strings.TrimSpace(val) == "" || strings.Contains(val, "$") || HasUnsafeDisplay(val, false) {
			res.ambiguous = true
			return
		}
		res.userID = val
	case "--message-id":
		res.messageIDCount++
		if missingVal || strings.TrimSpace(val) == "" || strings.Contains(val, "$") || HasUnsafeDisplay(val, false) {
			res.ambiguous = true
			return
		}
		res.messageID = val
	case "--receive-id", "--receive-id-type":
		res.hasUnsupportedTarget = true
	}
}

// scanCLISendFlags parses a single `lark-cli im +messages-send|+messages-reply` argument slice in one pass,
// strictly distinguishing missing, empty, duplicate, ambiguous, dynamic, media, and media-key flags.
func scanCLISendFlags(args []string) parsedCLISendFlags {
	var res parsedCLISendFlags
	for i := 0; i < len(args); i++ {
		f := args[i]
		if strings.Contains(f, "$") {
			res.hasDynamic = true
		}
		if f == "--" {
			if i+1 < len(args) {
				res.ambiguous = true
				for _, rest := range args[i+1:] {
					if strings.Contains(rest, "$") {
						res.hasDynamic = true
						break
					}
				}
			}
			break
		}
		if !strings.HasPrefix(f, "-") {
			continue
		}
		key, val, inline := strings.Cut(f, "=")
		if !inline {
			if !isTrackedSendValueFlag(key) {
				if LarkCLIUnambiguousBoolFlag(key) {
					continue
				}
				if i+1 >= len(args) {
					res.ambiguous = true
					break
				}
				if !LarkCLIUnambiguousValueFlag(key) && strings.HasPrefix(args[i+1], "-") {
					res.ambiguous = true
					continue
				}
				i++
				if strings.Contains(args[i], "$") {
					res.hasDynamic = true
				}
				continue
			}
			if i+1 >= len(args) {
				recordTrackedCLIFlag(&res, key, "", true)
				break
			}
			i++
			val = args[i]
			if strings.Contains(val, "$") {
				res.hasDynamic = true
			}
		}
		recordTrackedCLIFlag(&res, key, val, false)
	}
	return res
}

func (f parsedCLISendFlags) singleTarget(send bool) (targetID, replyTo string, ok bool) {
	if f.hasUnsupportedTarget {
		return "", "", false
	}
	if send {
		if f.messageIDCount > 0 || f.chatIDCount > 1 || f.userIDCount > 1 || (f.chatIDCount > 0 && f.userIDCount > 0) {
			return "", "", false
		}
		switch {
		case f.chatIDCount == 1 && f.chatID != "":
			return f.chatID, "", true
		case f.userIDCount == 1 && f.userID != "":
			return f.userID, "", true
		default:
			return "", "", false
		}
	}
	if f.chatIDCount > 0 || f.userIDCount > 0 || f.messageIDCount != 1 || f.messageID == "" {
		return "", "", false
	}
	return "", f.messageID, true
}

// larkCLIPlainTextDetails reads the text, target, and reply message id of a static plain-text
// `lark-cli im +messages-send|+messages-reply` call with no media, key, ambiguous, or non-text flags.
// This preserves the exact legacy single-call auto-approval eligibility boundary.
func larkCLIPlainTextDetails(c LarkCall) (body, target, replyTo string, ok bool) {
	var send bool
	switch c.Path {
	case "/im/+messages-send":
		send = true
	case "/im/+messages-reply":
	default:
		return "", "", "", false
	}
	flags := scanCLISendFlags(c.Args)
	if flags.hasDynamic || flags.ambiguous || flags.hasMediaFlag || flags.hasMediaKeyFlag || flags.nonTextMsgType {
		return "", "", "", false
	}
	if flags.bodyCount != 1 || flags.bodyBad || strings.TrimSpace(flags.body) == "" {
		return "", "", "", false
	}
	target, replyTo, ok = flags.singleTarget(send)
	if !ok {
		return "", "", "", false
	}
	return flags.body, target, replyTo, true
}

// larkMediaUploadRoutes maps the conversation upload routes of a command gate to the media kind they send.
var larkMediaUploadRoutes = []struct{ suffix, kind string }{
	{suffix: "/files", kind: "file"},
	{suffix: "/images", kind: "image"},
	{suffix: "/image-uploads", kind: "image"},
	{suffix: "/videos", kind: "video"},
	{suffix: "/voice", kind: "audio"},
}

// larkMediaUploadTarget reads the media kind and chat id of a POST /conversations/{id}/<upload> route.
// Every other method or route returns empty values.
func larkMediaUploadTarget(method, route string) (mediaKind, chatID string) {
	if method != "POST" {
		return "", ""
	}
	rest, ok := strings.CutPrefix(strings.Trim(route, "/"), "conversations/")
	if !ok {
		return "", ""
	}
	for _, r := range larkMediaUploadRoutes {
		// SafeGatePathID rejects an empty id and any "/", so only the exact three-segment route matches.
		if id, found := strings.CutSuffix(rest, r.suffix); found && SafeGatePathID(id) {
			return r.kind, id
		}
	}
	return "", ""
}

func mediaUploadKeysForKind(kind string) []string {
	switch kind {
	case "file":
		return []string{"file", "path", "file_path", "filePath", "file_name", "fileName", "name"}
	case "image":
		return []string{"image", "path", "image_path", "imagePath", "file_name", "fileName", "name"}
	case "video":
		return []string{"video", "path", "file_path", "filePath", "file_name", "fileName", "name"}
	case "audio":
		return []string{"audio", "path", "file_path", "filePath", "file_name", "fileName", "name"}
	}
	return nil
}

func parseCleanHTTPMediaUpload(c LarkCall, lang i18n.Lang) (body, chatID string, attachments []string, ok bool) {
	if c.Method != "POST" || c.Query != "" || strings.Contains(c.Body, "$") {
		return "", "", nil, false
	}
	mediaKind, chatID := larkMediaUploadTarget(c.Method, c.Path)
	if mediaKind == "" {
		return "", "", nil, false
	}
	// i18n-ignore: matches the --upload body marker written by larkgate_parse.go
	if rawPath, isUpload := strings.CutPrefix(c.Body, "上传文件 "); isUpload {
		name := safeAttachmentName(rawPath)
		if name == "" {
			return "", "", nil, false
		}
		return localizedMediaLine(lang, mediaKind, name), chatID, []string{name}, true
	}
	fields, ok := DecodeStrictJSONObject(c.Body)
	if !ok {
		return "", "", nil, false
	}
	allowedMediaKeys := mediaUploadKeysForKind(mediaKind)
	for k := range fields {
		if slices.Contains(allowedMediaKeys, k) {
			continue
		}
		switch k {
		case "text", "caption", "clientId", "client_id", "uuid", "expectedSenderId", "expected_sender_id":
		default:
			return "", "", nil, false
		}
	}
	// Deterministic key scan; conflicting media or caption keys fail closed.
	var fileName string
	for _, k := range allowedMediaKeys {
		raw, exists := fields[k]
		if !exists {
			continue
		}
		s, valid := DecodeJSONNullOrString(raw)
		if !valid {
			return "", "", nil, false
		}
		if strings.TrimSpace(s) == "" {
			continue
		}
		name := safeAttachmentName(s)
		if name == "" {
			return "", "", nil, false
		}
		if fileName != "" {
			return "", "", nil, false // conflicting media keys
		}
		fileName = name
	}
	if fileName == "" {
		return "", "", nil, false
	}
	var caption string
	for _, k := range []string{"text", "caption"} {
		raw, exists := fields[k]
		if !exists {
			continue
		}
		s, valid := DecodeJSONNullOrString(raw)
		if !valid || HasUnsafeDisplay(s, true) {
			return "", "", nil, false
		}
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			if caption != "" {
				return "", "", nil, false // conflicting caption keys
			}
			caption = trimmed
		}
	}
	for _, k := range []string{"clientId", "client_id", "uuid", "expectedSenderId", "expected_sender_id"} {
		raw, exists := fields[k]
		if !exists {
			continue
		}
		if _, valid := DecodeJSONNullOrString(raw); !valid {
			return "", "", nil, false
		}
	}
	if caption != "" {
		return caption, chatID, []string{fileName}, true
	}
	return localizedMediaLine(lang, mediaKind, fileName), chatID, []string{fileName}, true
}

func parseCLIOutboundCall(c LarkCall, meta LarkCardContext, lang i18n.Lang) parsedOutboundCall {
	out := parsedOutboundCall{
		outbound:   LarkCallOutboundMessage(c),
		targetName: LarkExcerpt(meta.Chat, 120),
	}
	flags := scanCLISendFlags(c.Args)
	var mediaLines []string
	for i, name := range flags.mediaNames {
		out.attachments = appendUniqueString(out.attachments, name)
		mediaLines = append(mediaLines, localizedMediaLine(lang, flags.mediaKinds[i], name))
	}
	var send bool
	switch c.Path {
	case "/im/+messages-send":
		send = true
	case "/im/+messages-reply":
	default:
		return out
	}
	targetID, replyTo, targetOK := flags.singleTarget(send)
	if targetOK {
		out.targetID = targetID
		out.replyTo = replyTo
	}
	out.targetKind = previewTargetKind(out.targetID, meta.InTopic)
	if !LarkPreviewCallStatic(c) || flags.hasDynamic || flags.ambiguous || flags.mediaBad || flags.hasMediaKeyFlag || flags.nonTextMsgType || !targetOK {
		return out
	}
	if flags.bodyCount > 1 || flags.bodyBad {
		return out
	}
	body := flags.body
	if strings.TrimSpace(body) == "" && len(mediaLines) > 0 {
		body = strings.Join(mediaLines, "\n")
	}
	if strings.TrimSpace(body) == "" {
		return out
	}
	out.body = body
	out.mentions = LarkPreviewMentions(nil, body)
	out.complete = true
	return out
}

func parseHTTPOutboundCall(c LarkCall, meta LarkCardContext, lang i18n.Lang) parsedOutboundCall {
	out := parsedOutboundCall{
		targetName: LarkExcerpt(meta.Chat, 120),
	}
	// Separate native message routes from POST media upload routes.
	if kind, chatID, messageID := LarkMessageTarget(c); kind != "" {
		out.outbound = true
		if SafeGatePathID(chatID) {
			out.targetID = chatID
		}
		if SafeGatePathID(messageID) {
			out.replyTo = messageID
		}
		out.targetKind = previewTargetKind(out.targetID, meta.InTopic)
		if !LarkPreviewCallStatic(c) {
			return out
		}
		parsed, ok := ParseCleanLarkMessage(c)
		if !ok {
			return out
		}
		_, effChatID, effMsgID, ok := LarkEffectiveTarget(c, parsed)
		if !ok {
			return out
		}
		out.targetID = effChatID
		out.replyTo = effMsgID
		out.targetKind = previewTargetKind(effChatID, parsed.InTopic || meta.InTopic)
		out.body = parsed.Text
		out.mentions = LarkPreviewMentions(parsed.Mentions, parsed.Text)
		out.complete = strings.TrimSpace(out.body) != ""
		return out
	}
	if mediaKind, chatID := larkMediaUploadTarget(c.Method, c.Path); mediaKind != "" {
		out.outbound = true
		out.targetID = chatID
		out.targetKind = previewTargetKind(chatID, meta.InTopic)
		if LarkPreviewCallStatic(c) {
			if body, _, atts, ok := parseCleanHTTPMediaUpload(c, lang); ok {
				out.body = body
				out.attachments = atts
				out.mentions = LarkPreviewMentions(nil, body)
				out.complete = true
				return out
			}
		}
		// Even when incomplete (e.g. query params or conflicting uploads), expose only a query-free safe basename.
		// i18n-ignore: matches the --upload body marker written by larkgate_parse.go
		if rawPath, isUpload := strings.CutPrefix(c.Body, "上传文件 "); isUpload {
			if name := safeAttachmentName(rawPath); name != "" {
				out.attachments = []string{name}
			}
		}
		return out
	}
	out.outbound = LarkCallOutboundMessage(c)
	return out
}

func parseOutboundCall(c LarkCall, meta LarkCardContext, lang i18n.Lang) parsedOutboundCall {
	if c.CLI {
		return parseCLIOutboundCall(c, meta, lang)
	}
	return parseHTTPOutboundCall(c, meta, lang)
}

func hasOutboundCall(calls []LarkCall) bool {
	for _, c := range calls {
		if LarkCallOutboundMessage(c) {
			return true
		}
		if !c.CLI {
			if mediaKind, _ := larkMediaUploadTarget(c.Method, c.Path); mediaKind != "" {
				return true
			}
		}
	}
	return false
}

// EnsureOutboundPreview attaches a canonical ApprovalMessagePreview to raised outward or message-send
// command-gate cards that did not receive a legacy single-call inline text preview (media/file sends,
// multi-call commands, inline-preview-off, or incomplete/dynamic outward commands).
//
// Legacy managers that do not announce OutboundPreviewReviewFloor still receive nil for these expanded
// classes so rolling upgrades never widen autonomous approval or quick-allow eligibility. On capable
// managers, every card produced here sets RequiresReview=true, aggregates full verified outgoing bodies
// before applying a single cap, omits raw local paths/unrelated shell commands, and marks incomplete
// commands explicitly truncated with unknown original length.
func EnsureOutboundPreview(ix *proto.Interaction, cfg proto.AssistantLark, calls []LarkCall, contexts []LarkCardContext, singleClean, pureCalls bool, lang i18n.Lang) {
	if ix == nil {
		return
	}
	if ix.MessagePreview != nil {
		p := ix.MessagePreview
		if !singleClean || !LarkPreviewEnabled(cfg) || p.Truncated || len(p.Attachments) > 0 || strings.TrimSpace(p.Body) == "" {
			ix.RequiresReview = true
		}
		return
	}
	if !ix.OutwardWrite && !ix.IsOutwardCard() && !hasOutboundCall(calls) {
		return
	}
	ix.RequiresReview = true
	if !cfg.OutboundPreviewReviewFloor {
		return
	}

	parsed := make([]parsedOutboundCall, len(calls))
	allComplete := pureCalls && len(calls) > 0
	var (
		attachments     []string
		mentions        []string
		sharedTargetID  string
		sharedName      string
		sharedKind      proto.ApprovalMessageTargetKind
		targetSet       bool
		targetAmbiguous bool
		op              = "write"
	)

	for i, c := range calls {
		var meta LarkCardContext
		if i < len(contexts) {
			meta = contexts[i]
		}
		pc := parseOutboundCall(c, meta, lang)
		parsed[i] = pc
		if !pc.complete {
			allComplete = false
		}
		if pc.outbound {
			op = "send"
		}
		for _, a := range pc.attachments {
			attachments = appendUniqueString(attachments, a)
		}
		mentions = append(mentions, pc.mentions...)
		if pc.targetID == "" {
			targetAmbiguous = true
		} else if !targetSet {
			sharedTargetID, sharedName, sharedKind, targetSet = pc.targetID, pc.targetName, pc.targetKind, true
		} else if sharedTargetID != pc.targetID {
			targetAmbiguous = true
		}
	}

	var (
		rawBody string
		replyTo string
	)
	if len(parsed) == 1 {
		replyTo = parsed[0].replyTo
	}
	if len(parsed) == 1 && parsed[0].complete {
		rawBody = parsed[0].body
	} else {
		var entries []string
		for i, pc := range parsed {
			if !pc.complete {
				continue
			}
			var prefixParts []string
			switch {
			case pc.targetName != "":
				prefixParts = append(prefixParts, pc.targetName)
			case pc.targetID != "":
				prefixParts = append(prefixParts, pc.targetID)
			}
			if pc.replyTo != "" {
				prefixParts = append(prefixParts, i18n.T(lang, "node-larkgate.preview_reply_prefix", i18n.Args{"id": pc.replyTo}))
			}
			entry := pc.body
			if len(prefixParts) > 0 {
				entry = "[" + strings.Join(prefixParts, " · ") + "] " + entry
			}
			if len(pc.attachments) > 0 {
				var missing []string
				for _, a := range pc.attachments {
					if !strings.Contains(pc.body, a) {
						missing = append(missing, a)
					}
				}
				if len(missing) > 0 {
					entry += " (" + strings.Join(missing, ", ") + ")"
				}
			}
			if len(parsed) > 1 {
				entries = append(entries, fmt.Sprintf("%d. %s", i+1, entry))
			} else {
				entries = append(entries, entry)
			}
		}
		rawBody = strings.Join(entries, "\n")
	}

	canonicalBody := normalizePreviewBody(rawBody)
	maxRunes := LarkPreviewMaxRunes(cfg)
	body, overCap, original := larkPreviewBodyWithRunes(canonicalBody, maxRunes)
	p := &proto.ApprovalMessagePreview{
		Channel:     "larkcli",
		Operation:   op,
		Mentions:    LarkPreviewMentions(mentions, canonicalBody),
		Attachments: attachments,
		BodyFormat:  "plain",
		Body:        body,
	}
	if canonicalBody != "" {
		p.BodySHA256 = proto.DraftSHA256(canonicalBody)
	}
	if len(calls) > 0 && targetSet && !targetAmbiguous {
		p.TargetID = proto.ApprovalMessageTargetID(LarkExcerpt(sharedTargetID, 128))
		p.TargetName = sharedName
		p.TargetKind = sharedKind
	}
	if replyTo != "" {
		p.ReplyTo = LarkExcerpt(replyTo, 128)
	}
	switch {
	case !allComplete:
		p.Truncated = true
		p.TruncationReason = proto.MessagePreviewTruncationPreview
	case overCap:
		p.Truncated = true
		p.TruncationReason = proto.MessagePreviewTruncationPreview
		p.OriginalRunes = original
	default:
		p.OriginalRunes = original
	}
	ix.MessagePreview = p
}
