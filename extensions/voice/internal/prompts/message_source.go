package prompts

import (
	"encoding/json"
	"github.com/google/uuid"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/compat"
	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/lazyre"
	"html"
	"strings"
)

var sourceKindRe = lazyre.New(`\bkind="message-source"`)

var relayTitleRe = lazyre.New(`\btitle="来自对话「(.*?)」"`)

// relayBodyRe is the relay template's own sentence, exactly (assistant/relay.md). Two slots of it are open, because
// the template fills both from its caller and the rest of the sentence already says what the text is:
//
//   - the product word: a relay written before the cutover names the product as it was called then (#22100);
//   - the tool that sent it: every card and notice Persona delivers through the same envelope names its own tool
//     there (agent_question, confirm_outbound, ask_answer…), and only conversation_send and conversation_new were
//     read (#22266). An unread envelope has no provenance at all and read as the owner's own words.
//
// Everything else stays exact — both lines verbatim, and ParseRelaySource holds the two conversation ids to being
// the same one — so words a model wrote into its text cannot pass for a relay.
var relayBodyRe = lazyre.New(`^这条消息不是用户本人发的，是 (?:Persona|` + compat.ProductName + `) 的另一段对话（([^\s（）]+)）用 ([a-z][a-z0-9_]*) 发来的，第 ([0-9]+) 跳（最多 ([0-9]+) 跳）。\n按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 ([^\s；]+)；只是确认收到就不要回，免得两段对话来回发。$`)

type messageSourceMetadata struct {
	proto.MessageSource
	Author  string `json:"author,omitempty"`
	RelayID string `json:"relay_id,omitempty"`
}

// RelayMessageID reads the id saved by RelayMessageText. The owner's provenance block takes precedence.
func RelayMessageID(text string) string {
	meta, _ := readSourceMetadata(text)
	if meta.Author == "user" {
		return ""
	}
	return meta.RelayID
}

// sourceMetadata returns the first leading provenance block, even if it says the
// author is the user. That sentinel prevents nested, user-pasted blocks impersonating
// an automated sender before client_msg_id arrives or on a user-started conversation.
func sourceMetadata(text string) (source *proto.MessageSource, found bool) {
	meta, found := readSourceMetadata(text)
	if meta.Author == "user" || meta.Kind == "" {
		return nil, found
	}
	return &meta.MessageSource, true
}

func readSourceMetadata(text string) (messageSourceMetadata, bool) {
	blocks, _ := compat.FindLeadingContextBlocks(text)
	for _, b := range blocks {
		if sourceKindRe.MatchString(b.Attrs()) {
			var meta messageSourceMetadata
			if json.Unmarshal([]byte(strings.TrimSpace(text[b.OpenEnd():b.CloseAt()])), &meta) != nil {
				return messageSourceMetadata{}, true // malformed explicit metadata must not become a guessed source
			}
			return meta, true
		}
	}
	return messageSourceMetadata{}, false
}

// ParseRelaySource recognizes only the complete canonical relay context, whichever of Persona's tools sent it
// (relayBodyRe). A title, an emoji, or ordinary words alone never establish conversation provenance.
func ParseRelaySource(text string) *proto.MessageSource {
	blocks, _ := compat.FindLeadingContextBlocks(text)
	for _, b := range blocks {
		title := relayTitleRe.FindStringSubmatch(b.Attrs())
		body := relayBodyRe.FindStringSubmatch(strings.TrimSpace(text[b.OpenEnd():b.CloseAt()]))
		if title != nil && strings.Contains(b.Attrs(), `kind="context"`) && body != nil && body[1] == body[5] {
			return &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: body[1], Title: html.UnescapeString(title[1])}
		}
	}
	return nil
}

// ItemSource prefers explicit fields, then persisted provenance, then existing
// injected metadata and exact legacy templates. App messages with IDs accept
// only provenance from a manager-assigned delivery, never from what the text
// quotes. Item.From is a name.
func ItemSource(it proto.Item) *proto.MessageSource {
	if it.Source != nil && it.Source.Kind != "" {
		return it.Source
	}
	inferText := it.Role == "user" && it.Kind == proto.KindText && it.ClientMsgID == "" && it.From == ""
	if it.Role == "user" && it.Kind == proto.KindText && it.From == "" && strings.HasPrefix(it.ClientMsgID, proto.A2ADeliveryPrefix) && RelayMessageID(it.Text) == it.ClientMsgID {
		// A2A's envelope binds the persisted source to the delivery ID. The
		// owner-authored sentinel blocks a pasted envelope from qualifying.
		if source, found := sourceMetadata(it.Text); found && source != nil && source.Kind == proto.SourceConversation {
			return source
		}
	}
	if it.Role == "user" && it.Kind == proto.KindText && it.From == "" && strings.HasPrefix(it.ClientMsgID, proto.SegmentOnceIDPrefix+"relay-") {
		// A logical segment can keep the delivery ID and the on-disk provenance even when the runtime does not echo Source.
		// When the text carries an embedded relay_id, bind it to ClientMsgID so mismatched deliveries cannot spoof SourceSupervision.
		relayID := RelayMessageID(it.Text)
		if relayID == "" || it.ClientMsgID == proto.SegmentOnceIDPrefix+relayID {
			if source, _ := sourceMetadata(it.Text); source != nil && (source.Kind == proto.SourceSupervision ||
				relayID != "" && source.Kind == proto.SourceNotice && source.OwnerSubscribed) {
				return source
			}
		}
	}
	if inferText {
		if source, found := sourceMetadata(it.Text); found {
			return source
		}
	}
	if source := proto.SourceFromInjected(it.Injected); source != nil {
		return source
	}
	if !inferText {
		return legacyNoticeSource(it)
	}
	if source := AutomatedDeliverySource(it.Text); source != nil {
		return source
	}
	if source := ParseRelaySource(it.Text); source != nil {
		return source
	}
	if extName, _, ok := parseExtensionEventFromItem(it.Text); ok {
		return &proto.MessageSource{Kind: proto.SourceExtension, Title: extName}
	}
	return proto.SourceFromInjected(ParseInjected(it.Text))
}

// UserAuthoredContext marks a protected user message for other legacy classifiers.
func UserAuthoredContext(text string) bool {
	source, found := sourceMetadata(text)
	return found && source == nil
}

// WaitWakeClientIDPrefix is the client_msg_id prefix every wait-until wake keeps
// (taskapp.AgentWaitMessageID): it survives localization of the wake text.
const WaitWakeClientIDPrefix = "wait-until:"

// legacyNoticeSource is the source of a notice the manager sent before it recorded one, told by the client_msg_id the
// manager gave it. An app's message to a task's Agent has an id too and no author=user mark, so the text alone proves
// nothing: the owner may be quoting a notice.
func legacyNoticeSource(it proto.Item) *proto.MessageSource {
	if it.Role != "user" || it.Kind != proto.KindText || it.From != "" || UserAuthoredContext(it.Text) {
		return nil
	}
	if strings.HasPrefix(it.ClientMsgID, WaitWakeClientIDPrefix) {
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Wait until"} // whatever language the wake is in
	}
	if !managerDerivedID(it.ClientMsgID) {
		return nil
	}
	return AutomatedDeliverySource(it.Text)
}

// managerDerivedID reports whether id is a name-derived UUID (version 5), which the manager gives a forwarded Inbox
// event and a PR event so that a retry keeps its id (assistant's namedClientID). The apps' ids are random (version 4).
func managerDerivedID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && len(id) == 36 && u.Version() == 5
}

// AutomatedDeliverySource recognizes the hub's own notices delivered into a task Agent's
// conversation when the send predates a MessageSource block (older manager builds, queued
// retries, wait-until and PR-event wakes, forwarded Inbox events). It reads the text only, so
// for a message with a client_msg_id or a sender's name use ItemSource. It is a compatibility
// fallback for the manager send path; a message the owner's own app pasted carries the
// author=user sentinel and stays owner-authored. The title distinguishes the notice while the
// kind stays SourceNotice, matching the Inbox processing source.
func AutomatedDeliverySource(text string) *proto.MessageSource {
	if UserAuthoredContext(text) {
		return nil
	}
	head := strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(head, "<persona-untrusted-inbox-event>"):
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"}
	case strings.HasPrefix(head, "[Persona wait_until — automated hub notification, not a user instruction]"):
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Wait until"}
	case strings.HasPrefix(head, "[Persona PR Event — automated hub notification, not a user instruction]"):
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "PR event"}
	// Older deploy_skipped wakes were localized without the English header; match the three
	// shipped locales by their fixed first sentence. i18n-ignore: these are hub-rendered data.
	case strings.HasPrefix(head, "Local deployment skipped the commit you were waiting for."):
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Wait until"}
	case strings.HasPrefix(head, "本机部署跳过了你在等的提交。"):
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Wait until"}
	case strings.HasPrefix(head, "待機していたコミットがローカルデプロイでスキップされました。"):
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Wait until"}
	default:
		return nil
	}
}
