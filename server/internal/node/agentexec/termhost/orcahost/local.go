// Package orcahost drives Orca desktop terminals over their local runtime socket.
//
//persona:layer application
package orcahost

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// runtimeIDRe is the Persona runtime/session id shape.
var runtimeIDRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// ProcessProbe reads local process/terminal state for an Orca Host.
type ProcessProbe interface {
	Processes(maxAge time.Duration) (map[string][]Process, error)
	ShellName(pid int) string
	Foreground(pid int) bool
	ProcessCwd(context.Context, int) string
	ResumeThread(pid int) (string, error)
	TerminalSize(context.Context, int) (int, int, error)
	ForgetOwner(key string)
}

// LaunchLocal carries node-scoped launch context and hooks for an Orca Host.
type LaunchLocal interface {
	TypingPane(context.Context) string
	TaskWorkspace(context.Context) string
	PasteGap(string) time.Duration
	WindowsShell() (string, error)
	NewID() string
	Missing(error) error
}

// PinnedBox reads and types into a pinned terminal input box.
type PinnedBox interface {
	Read(context.Context) (string, error)
	Type(context.Context, string) error
}

// StartPrefix starts the Orca session id of a chat Persona started: the rest is its id.
const StartPrefix = "persona-"

// launcherModelLimit bounds the models listed on an Orca chat launcher, matching the node's maxLauncherModels.
const launcherModelLimit = 200

// ChatBook persists the bridge's chat book and open bot questions.
type ChatBook interface {
	// NoteChat records an open chat in the book and answers its entry: the Persona session it has, or gets now.
	NoteChat(entry orcawire.BookEntry, now time.Time) orcawire.BookEntry
	// NameChat records the name somebody gave a chat in Persona.
	NameChat(orca, name string)
	AppendClosed([]*orcawire.SessionRow, map[string]bool, map[string]string, map[string]bool, time.Time) []*orcawire.SessionRow
	ChatAgent(string) string
	Flush()
	ForgetChat(string)
	BotQuestions() []orcawire.BotQuestion // as KeepBotQuestions had them last, before a restart too
	KeepBotQuestions([]orcawire.BotQuestion)
}

// BridgeRuntime notifies the node runtime host of bridge state changes and checks active watches.
type BridgeRuntime interface {
	PublishChats(map[string]string)
	PublishBotHomes(*BotHomes)
	// BotsChanged tells the manager that what BotRoster answers changed, or whose a chat is. With ofBots, the chats
	// that Orca lists of its bots, by its session ids, it does so only when the book had one of them, open or closed,
	// as nobody's. It has it as the bot's then.
	BotsChanged(ofBots map[string]proto.BotRef)
	Watched(session string) bool // whether the hub watches the session
	StartID(requested string) string
}

// PicturePreviewFunc renders a base64 session image down to size (session.image's previews).
type PicturePreviewFunc func(img *proto.Image, size int) (*proto.Image, error)

// BridgeDeps bundles the narrow collaborators a Bridge uses.
type BridgeDeps struct {
	book           ChatBook
	runtime        BridgeRuntime
	picturePreview PicturePreviewFunc
	// Test-only overrides when tests inject synthetic image storage without touching the user cache.
	images   func([]proto.Image) ([]string, error)
	pictures func([]string) []proto.Image
}

// NewBridgeDeps constructs BridgeDeps from a ChatBook, a BridgeRuntime, and a PicturePreviewFunc.
func NewBridgeDeps(book ChatBook, runtime BridgeRuntime, picturePreview PicturePreviewFunc) BridgeDeps {
	return BridgeDeps{book: book, runtime: runtime, picturePreview: picturePreview}
}

func (d BridgeDeps) withImages(images func([]proto.Image) ([]string, error), pictures func([]string) []proto.Image) BridgeDeps {
	d.images = images
	d.pictures = pictures
	return d
}

// hostRefusal builds a terminal/worktree refusal with delivered=none stamped on its JSON data.
func hostRefusal(code, message string) error {
	raw, _ := json.Marshal(struct {
		Delivered string `json:"delivered"`
	}{Delivered: "none"})
	return &rpc.Error{Code: code, Message: message, Data: raw}
}

func resolveRealPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

func bridgePreview(text string) string {
	words := transcript.WithoutBotmuxSentinel(text)
	if text != "" && words == "" {
		return transcript.BotmuxSentinel
	}
	return textSnippet(words, 200)
}

func readonlyStartUnsupported() error {
	return hostRefusal("readonly_unsupported", i18n.T(i18n.Default, "rpc-errors.readonly_unsupported"))
}

// textSnippet collapses whitespace and truncates s to most runes with an ellipsis, matching hooks.Snippet.
// Kept local so orcahost does not transitively introduce a machineops -> hooks edge under execution_test.go.
func textSnippet(s string, most int) string {
	s = wire.AssistantCardText(s)
	var out strings.Builder
	out.Grow(min(len(s), most*utf8.UTFMax))
	runes, space := 0, false
	for i, r := range s {
		if unicode.IsSpace(r) {
			space = out.Len() > 0
			continue
		}
		if space {
			if runes == most {
				return truncatedSnippet(out.String())
			}
			out.WriteByte(' ')
			runes++
			space = false
		}
		if runes == most {
			return truncatedSnippet(out.String())
		}
		_, n := utf8.DecodeRuneInString(s[i:])
		out.WriteString(s[i : i+n])
		runes++
	}
	return out.String()
}

func truncatedSnippet(s string) string {
	if !utf8.ValidString(s) {
		s = string([]rune(s))
	}
	return s + "…"
}

func jsonStringField(fields map[string]json.RawMessage, key string) string {
	raw, ok := fields[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// bridgeToolSummary builds the short, credential-redacted permission-card summary, matching hooks.ToolSummary.
func bridgeToolSummary(name string, input json.RawMessage) string {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(input, &fields)
	pick := func(keys ...string) string {
		for _, k := range keys {
			if s := jsonStringField(fields, k); s != "" {
				return s
			}
		}
		return ""
	}
	switch name {
	case "Bash":
		return pick("command")
	case "Edit", "Write", "Read", "MultiEdit", "NotebookEdit":
		return pick("file_path", "notebook_path")
	case "WebFetch":
		return pick("url")
	case "WebSearch":
		return pick("query")
	}
	if s := pick("description", "command", "path", "url", "query", "prompt"); s != "" {
		return s
	}
	if s := proto.ArgGist(input); s != "" {
		return textSnippet(s, 200)
	}
	if s := proto.RedactArgs(input); s != "" && s != "{}" && s != "null" {
		return textSnippet(s, 200)
	}
	return name
}

// StartID validates a requested Persona chat session id for Orca chat start, falling back to fallback when the
// requested id is not a valid runtime id or cannot form a valid prefixed Orca chat id.
func StartID(requested string, fallback func() string) string {
	if !runtimeIDRe.MatchString(requested) || !ValidChatID(StartPrefix+requested) {
		return fallback()
	}
	return requested
}

// imageKeep is how long an image written for Orca stays: it only has to last until Orca has read it.
const imageKeep = 24 * time.Hour

// pictureMax bounds a picture ReadPictures reads back.
const pictureMax = 32 << 20

// WriteImages writes the phone's images out as files for Orca (Orca takes images as files on this machine), named by
// their content, in a folder of this user only; images older than imageKeep go first.
func WriteImages(images []proto.Image) ([]string, error) {
	if len(images) == 0 {
		return nil, nil
	}
	dir, err := localpath.PrivateCacheDir("orca-images")
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}
	pruneOlderImages(dir, imageKeep)
	var paths []string
	for _, img := range images {
		data := StripDataURLBase64(img.Data)
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			return nil, fmt.Errorf("image: %w", err)
		}
		ext := imageExtForMime(img.Mime)
		sum := sha256.Sum256(raw)
		p := filepath.Join(dir, hex.EncodeToString(sum[:12])+ext)
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, nil
}

// StripDataURLBase64 strips a short case-insensitive ";base64," data-URL header
// without scanning or allocating a copy of the base64 payload.
func StripDataURLBase64(data string) string {
	const marker = ";base64,"
	limit := min(len(data), 256)
	comma := strings.IndexByte(data[:limit], ',')
	if comma < len(marker)-1 {
		return data
	}
	start := comma - (len(marker) - 1)
	if strings.EqualFold(data[start:comma+1], marker) {
		return data[comma+1:]
	}
	return data
}

func imageExtForMime(rawMime string) string {
	mediaType, _, err := mime.ParseMediaType(rawMime)
	if err != nil {
		mediaType = strings.ToLower(strings.TrimSpace(rawMime))
	}
	switch mediaType {
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/heic":
		return ".heic"
	case "image/heif":
		return ".heif"
	default:
		return ".png"
	}
}

// ReadPictures reads the pictures of a waiting message back from their files on this computer, for an app's message
// box; one that is gone, too large or no picture is left out.
func ReadPictures(paths []string) []proto.Image {
	var out []proto.Image
	for _, path := range paths {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Size() > pictureMax {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		mimeType := http.DetectContentType(raw)
		switch strings.ToLower(filepath.Ext(path)) {
		case ".heic":
			mimeType = "image/heic" // which the content does not tell here
		case ".heif":
			mimeType = "image/heif"
		}
		if strings.HasPrefix(mimeType, "image/") {
			out = append(out, proto.Image{Mime: mimeType, Data: base64.StdEncoding.EncodeToString(raw)})
		}
	}
	return out
}

func pruneOlderImages(dir string, keep time.Duration) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > keep {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
