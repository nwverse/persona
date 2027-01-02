package meetingcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nwverse/persona/sdk/go/textfmt"
)

const (
	maxSharedDocRunes = 16000
	maxSharedSheets   = 5
	sharedSheetRange  = "A1:T100"
	maxSharedTables   = 5
	maxSharedRows     = 50
)

var (
	chatLinkRe  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`https?://[A-Za-z0-9._~:/?#@!$&'*+,;=%-]+`) })
	scopeNameRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[a-z][a-z0-9_]*:[a-z0-9_.:-]+`) })
)

var feishuDocHosts = []string{"feishu.cn", "larksuite.com", "larkoffice.com"}

var feishuPathObjTypes = map[string]string{
	"docx":      "docx",
	"docs":      "doc",
	"doc":       "doc",
	"sheets":    "sheet",
	"sheet":     "sheet",
	"base":      "bitable",
	"bitable":   "bitable",
	"file":      "file",
	"mindnotes": "mindnote",
	"slides":    "slides",
	"wiki":      "wiki",
	"minutes":   "minutes",
}

// ParseFeishuDocURL recognizes a Feishu / Lark cloud document URL (plus any extraHosts, such as a private
// domain or test server host) and returns its canonical object type and token.
func ParseFeishuDocURL(rawURL string, extraHosts ...string) (string, string, bool) {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return "", "", false
	}
	p, err := url.Parse(u)
	if err != nil || p.Host == "" || (p.Scheme != "http" && p.Scheme != "https") {
		return "", "", false
	}
	host := strings.ToLower(p.Hostname())
	known := false
	for _, h := range feishuDocHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			known = true
			break
		}
	}
	if !known {
		for _, eh := range extraHosts {
			eh = strings.ToLower(strings.TrimSpace(eh))
			if eh != "" && (host == eh || strings.HasSuffix(host, "."+eh)) {
				known = true
				break
			}
		}
	}
	if !known {
		return "", "", false
	}
	segs := strings.Split(strings.Trim(p.Path, "/"), "/")
	for i := 0; i+1 < len(segs); i++ {
		seg := strings.ToLower(segs[i])
		objType, ok := feishuPathObjTypes[seg]
		if !ok {
			continue
		}
		tok := leadingAlnumToken(segs[i+1])
		if tok == "" {
			return "", "", false
		}
		if objType == "wiki" && (strings.EqualFold(tok, "space") || strings.EqualFold(tok, "settings")) {
			return "", "", false
		}
		return objType, tok, true
	}
	return "", "", false
}

func leadingAlnumToken(s string) string {
	end := 0
	for end < len(s) {
		c := s[end]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			end++
			continue
		}
		break
	}
	return s[:end]
}

func normalizeChatMsgType(values ...string) string {
	for _, v := range values {
		s := strings.ToLower(strings.TrimSpace(v))
		if s == "" {
			continue
		}
		switch s {
		case "1", "text":
			return "text"
		case "2", "image", "img":
			return "image"
		case "3", "reaction", "emoji":
			return "reaction"
		case "file":
			return "file"
		case "post", "rich_text":
			return "post"
		default:
			return s
		}
	}
	return ""
}

type parsedMeetingChat struct {
	msgType  string
	text     string
	imageKey string
	fileKey  string
	fileName string
	links    []string
}

func parseMeetingChatPayload(rawContent, imageKey, fileKey, fileName, explicitURL, msgType string) parsedMeetingChat {
	out := parsedMeetingChat{
		msgType:  msgType,
		imageKey: strings.TrimSpace(imageKey),
		fileKey:  strings.TrimSpace(fileKey),
		fileName: strings.TrimSpace(fileName),
	}
	addLink := func(raw string) {
		raw = strings.TrimRight(strings.TrimSpace(raw), ".,;:!?)]}>\"'")
		if raw == "" {
			return
		}
		p, err := url.Parse(raw)
		if err != nil || p.Host == "" || (p.Scheme != "http" && p.Scheme != "https") {
			return
		}
		cleaned := p.String()
		if !slices.Contains(out.links, cleaned) {
			out.links = append(out.links, cleaned)
		}
	}
	addLink(explicitURL)

	rawContent = strings.TrimSpace(rawContent)
	if rawContent != "" && strings.HasPrefix(rawContent, "{") {
		var obj struct {
			Text     string        `json:"text"`
			Title    string        `json:"title"`
			ImageKey string        `json:"image_key"`
			FileKey  string        `json:"file_key"`
			FileName string        `json:"file_name"`
			URL      string        `json:"url"`
			Href     string        `json:"href"`
			Content  [][]postNode  `json:"content"`
			ZhCN     *postLangBody `json:"zh_cn"`
			EnUS     *postLangBody `json:"en_us"`
			JaJP     *postLangBody `json:"ja_jp"`
		}
		if json.Unmarshal([]byte(rawContent), &obj) == nil {
			if out.imageKey == "" && obj.ImageKey != "" {
				out.imageKey = strings.TrimSpace(obj.ImageKey)
			}
			if out.fileKey == "" && obj.FileKey != "" {
				out.fileKey = strings.TrimSpace(obj.FileKey)
			}
			if out.fileName == "" && obj.FileName != "" {
				out.fileName = strings.TrimSpace(obj.FileName)
			}
			addLink(obj.URL)
			addLink(obj.Href)

			var textParts []string
			if t := strings.TrimSpace(obj.Text); t != "" {
				textParts = append(textParts, t)
			}
			collectPost := func(title string, rows [][]postNode) {
				if t := strings.TrimSpace(title); t != "" {
					textParts = append(textParts, t)
				}
				for _, row := range rows {
					var line strings.Builder
					for _, node := range row {
						switch strings.ToLower(strings.TrimSpace(node.Tag)) {
						case "a":
							addLink(node.Href)
							if t := strings.TrimSpace(node.Text); t != "" {
								line.WriteString(t)
							} else if node.Href != "" {
								line.WriteString(strings.TrimSpace(node.Href))
							}
						case "img":
							if out.imageKey == "" && node.ImageKey != "" {
								out.imageKey = strings.TrimSpace(node.ImageKey)
							}
						case "text", "at":
							if node.Text != "" {
								line.WriteString(node.Text)
							}
						}
					}
					if s := strings.TrimSpace(line.String()); s != "" {
						textParts = append(textParts, s)
					}
				}
			}
			if len(obj.Content) > 0 {
				collectPost(obj.Title, obj.Content)
			}
			for _, langBody := range []*postLangBody{obj.ZhCN, obj.EnUS, obj.JaJP} {
				if langBody != nil {
					collectPost(langBody.Title, langBody.Content)
				}
			}
			if len(textParts) > 0 {
				out.text = strings.TrimSpace(strings.Join(textParts, "\n"))
			} else if out.imageKey == "" && out.fileKey == "" && len(out.links) == 0 {
				out.text = rawContent
			}
		} else {
			out.text = rawContent
		}
	} else {
		out.text = rawContent
	}

	if out.text != "" {
		for _, m := range chatLinkRe().FindAllString(out.text, -1) {
			addLink(m)
		}
	}
	if out.msgType == "" {
		switch {
		case out.imageKey != "":
			out.msgType = "image"
		case out.fileKey != "":
			out.msgType = "file"
		case out.text != "":
			out.msgType = "text"
		}
	}
	return out
}

type postNode struct {
	Tag      string `json:"tag"`
	Text     string `json:"text"`
	Href     string `json:"href"`
	ImageKey string `json:"image_key"`
}

type postLangBody struct {
	Title   string       `json:"title"`
	Content [][]postNode `json:"content"`
}

// SharedDoc is the result of attempting to read a shared Feishu cloud document.
type SharedDoc struct {
	title            string
	url              string
	objType          string
	token            string
	content          string
	unreadableReason string
}

func (d SharedDoc) Title() string            { return d.title }
func (d SharedDoc) URL() string              { return d.url }
func (d SharedDoc) ObjType() string          { return d.objType }
func (d SharedDoc) Token() string            { return d.token }
func (d SharedDoc) Content() string          { return d.content }
func (d SharedDoc) UnreadableReason() string { return d.unreadableReason }

type sharedDocGetFunc func(ctx context.Context, name, path string, out any) error

// ReadSharedDoc attempts to read a shared Feishu / Lark cloud document using the bot's tenant token.
// External (non-Feishu) URLs are never fetched. Missing scopes, document permission denials, and unsupported
// document types degrade cleanly into SharedDoc.UnreadableReason with a nil error so a meeting is never disrupted.
func (c *Client) ReadSharedDoc(ctx context.Context, rawURL, objType, token string) (SharedDoc, error) {
	return c.readSharedDocWith(ctx, func(ctx context.Context, name, path string, out any) error {
		return c.call(ctx, name, http.MethodGet, path, nil, out)
	}, rawURL, objType, token)
}

// ReadSharedDocAsUser is ReadSharedDoc using a user access token (read-only GET only) when the bot's app identity
// lacks access to a shared document that the meeting owner can read. Never logs or embeds the token in errors.
func (c *Client) ReadSharedDocAsUser(ctx context.Context, userToken, rawURL, objType, token string) (SharedDoc, error) {
	userToken = strings.TrimSpace(userToken)
	if userToken == "" {
		return SharedDoc{url: strings.TrimSpace(rawURL), objType: objType, token: token}, errors.New("feishu shared doc: user token is required")
	}
	return c.readSharedDocWith(ctx, func(ctx context.Context, name, path string, out any) error {
		return c.callAsUser(ctx, userToken, name, http.MethodGet, path, nil, out)
	}, rawURL, objType, token)
}

func (c *Client) readSharedDocWith(ctx context.Context, callGet sharedDocGetFunc, rawURL, objType, token string) (SharedDoc, error) {
	rawURL = strings.TrimSpace(rawURL)
	objType = strings.ToLower(strings.TrimSpace(objType))
	token = strings.TrimSpace(token)

	if objType == "" || token == "" {
		parsedType, parsedToken, ok := ParseFeishuDocURL(rawURL, c.extraDocHost)
		if ok {
			if objType == "" {
				objType = parsedType
			}
			if token == "" {
				token = parsedToken
			}
		}
	}
	out := SharedDoc{
		url:     rawURL,
		objType: objType,
		token:   token,
	}
	if objType == "" || token == "" {
		return out, nil
	}

	if objType == "wiki" {
		nodeTitle, resolvedType, resolvedToken, err := readWikiNodeWith(ctx, callGet, token)
		if err != nil {
			out.unreadableReason = c.classifyMaterialError("wiki", err)
			return out, nil
		}
		if nodeTitle != "" {
			out.title = nodeTitle
		}
		if resolvedType != "" {
			objType = resolvedType
			out.objType = resolvedType
		}
		if resolvedToken != "" {
			token = resolvedToken
			out.token = resolvedToken
		}
	}

	switch objType {
	case "docx":
		title, content, err := readDocxContentWith(ctx, callGet, token)
		if title != "" {
			out.title = title
		}
		if err != nil {
			out.unreadableReason = c.classifyMaterialError("docx", err)
			return out, nil
		}
		out.content = textfmt.Clip(strings.TrimSpace(content), maxSharedDocRunes)
		return out, nil

	case "sheet":
		title, content, err := readSheetContentWith(ctx, callGet, token)
		if title != "" {
			out.title = title
		}
		if err != nil {
			out.unreadableReason = c.classifyMaterialError("sheet", err)
			return out, nil
		}
		out.content = textfmt.Clip(strings.TrimSpace(content), maxSharedDocRunes)
		return out, nil

	case "bitable":
		title, content, err := readBitableContentWith(ctx, callGet, token)
		if title != "" {
			out.title = title
		}
		if err != nil {
			out.unreadableReason = c.classifyMaterialError("bitable", err)
			return out, nil
		}
		out.content = textfmt.Clip(strings.TrimSpace(content), maxSharedDocRunes)
		return out, nil

	case "doc":
		content, err := readLegacyDocContentWith(ctx, callGet, token)
		if err != nil {
			out.unreadableReason = c.classifyMaterialError("doc", err)
			return out, nil
		}
		out.content = textfmt.Clip(strings.TrimSpace(content), maxSharedDocRunes)
		return out, nil

	default:
		out.unreadableReason = fmt.Sprintf("Feishu %s content cannot be read via document text API", objType)
		return out, nil
	}
}

func (c *Client) classifyMaterialError(kind string, err error) string {
	if err == nil {
		return ""
	}
	code, msg, hasAPI, tooLarge := c.errInfo(err)
	return ClassifyMaterialError(kind, code, hasAPI, msg, tooLarge)
}

func readWikiNodeWith(ctx context.Context, callGet sharedDocGetFunc, nodeToken string) (title, objType, objToken string, err error) {
	var data struct {
		Node struct {
			Title    string `json:"title"`
			ObjType  string `json:"obj_type"`
			ObjToken string `json:"obj_token"`
		} `json:"node"`
	}
	err = callGet(ctx, "wiki_node", "/open-apis/wiki/v2/spaces/get_node?token="+url.QueryEscape(nodeToken), &data)
	if err != nil {
		return "", "", "", err
	}
	return strings.TrimSpace(data.Node.Title),
		strings.ToLower(strings.TrimSpace(data.Node.ObjType)),
		strings.TrimSpace(data.Node.ObjToken),
		nil
}

func readDocxContentWith(ctx context.Context, callGet sharedDocGetFunc, docToken string) (title, content string, err error) {
	var meta struct {
		Document struct {
			Title string `json:"title"`
		} `json:"document"`
	}
	metaErr := callGet(ctx, "docx_meta", "/open-apis/docx/v1/documents/"+url.PathEscape(docToken), &meta)
	title = strings.TrimSpace(meta.Document.Title)

	var raw struct {
		Content string `json:"content"`
	}
	rawErr := callGet(ctx, "docx_raw_content", "/open-apis/docx/v1/documents/"+url.PathEscape(docToken)+"/raw_content", &raw)
	if rawErr != nil {
		return title, "", rawErr
	}
	if strings.TrimSpace(raw.Content) == "" && metaErr != nil {
		return title, "", metaErr
	}
	return title, raw.Content, nil
}

func readLegacyDocContentWith(ctx context.Context, callGet sharedDocGetFunc, docToken string) (string, error) {
	var raw struct {
		Content string `json:"content"`
	}
	if err := callGet(ctx, "doc_raw_content", "/open-apis/doc/v2/"+url.PathEscape(docToken)+"/raw_content", &raw); err != nil {
		return "", err
	}
	return raw.Content, nil
}

func readSheetContentWith(ctx context.Context, callGet sharedDocGetFunc, token string) (string, string, error) {
	var meta struct {
		Spreadsheet struct {
			Title string `json:"title"`
		} `json:"spreadsheet"`
	}
	_ = callGet(ctx, "sheet_meta", "/open-apis/sheets/v3/spreadsheets/"+url.PathEscape(token), &meta)
	title := strings.TrimSpace(meta.Spreadsheet.Title)

	var list struct {
		Sheets []struct {
			SheetID      string `json:"sheet_id"`
			Title        string `json:"title"`
			ResourceType string `json:"resource_type"`
		} `json:"sheets"`
	}
	if err := callGet(ctx, "sheet_list", "/open-apis/sheets/v3/spreadsheets/"+url.PathEscape(token)+"/sheets/query", &list); err != nil {
		return title, "", err
	}
	var b strings.Builder
	count := 0
	for _, sh := range list.Sheets {
		if sh.ResourceType != "" && sh.ResourceType != "sheet" {
			continue
		}
		if count >= maxSharedSheets {
			break
		}
		count++
		var vals struct {
			ValueRange struct {
				Values [][]any `json:"values"`
			} `json:"valueRange"`
		}
		path := "/open-apis/sheets/v2/spreadsheets/" + url.PathEscape(token) + "/values/" + url.PathEscape(sh.SheetID) + "!" + sharedSheetRange + "?valueRenderOption=ToString"
		if err := callGet(ctx, "sheet_values", path, &vals); err != nil {
			return title, "", err
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		heading := firstNonEmptyString(sh.Title, sh.SheetID)
		b.WriteString("## " + heading + "\n")
		for _, row := range vals.ValueRange.Values {
			cells := make([]string, 0, len(row))
			nonEmpty := false
			for _, cell := range row {
				s := strings.TrimSpace(formatCellValue(cell))
				if s != "" {
					nonEmpty = true
				}
				cells = append(cells, s)
			}
			if nonEmpty {
				b.WriteString(strings.Join(cells, " | ") + "\n")
			}
		}
		if b.Len() > maxSharedDocRunes*4 {
			break
		}
	}
	return title, b.String(), nil
}

func readBitableContentWith(ctx context.Context, callGet sharedDocGetFunc, token string) (string, string, error) {
	var appMeta struct {
		App struct {
			Name string `json:"name"`
		} `json:"app"`
	}
	_ = callGet(ctx, "bitable_meta", "/open-apis/bitable/v1/apps/"+url.PathEscape(token), &appMeta)
	title := strings.TrimSpace(appMeta.App.Name)

	var tables struct {
		Items []struct {
			TableID string `json:"table_id"`
			Name    string `json:"name"`
		} `json:"items"`
	}
	base := "/open-apis/bitable/v1/apps/" + url.PathEscape(token) + "/tables"
	if err := callGet(ctx, "bitable_tables", base+"?page_size=20", &tables); err != nil {
		return title, "", err
	}
	var b strings.Builder
	for i, tbl := range tables.Items {
		if i >= maxSharedTables {
			break
		}
		var recs struct {
			Items []struct {
				Fields map[string]json.RawMessage `json:"fields"`
			} `json:"items"`
		}
		path := fmt.Sprintf("%s/%s/records?page_size=%d", base, url.PathEscape(tbl.TableID), maxSharedRows)
		if err := callGet(ctx, "bitable_records", path, &recs); err != nil {
			return title, "", err
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("## " + firstNonEmptyString(tbl.Name, tbl.TableID) + "\n")
		for _, rec := range recs.Items {
			keys := make([]string, 0, len(rec.Fields))
			for k := range rec.Fields {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				var v any
				if json.Unmarshal(rec.Fields[k], &v) == nil {
					if s := strings.TrimSpace(formatCellValue(v)); s != "" {
						parts = append(parts, k+": "+s)
					}
				}
			}
			if len(parts) > 0 {
				b.WriteString("- " + strings.Join(parts, "; ") + "\n")
			}
		}
	}
	return title, b.String(), nil
}

func formatCellValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			if s := strings.TrimSpace(formatCellValue(item)); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	case map[string]any:
		for _, key := range []string{"text", "name", "title", "link"} {
			if s, ok := x[key].(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
		return ""
	default:
		return fmt.Sprint(x)
	}
}

// ClassifyMaterialError turns a Feishu document or resource API error into a concise, secret-free reason
// explaining why the material could not be read.
func ClassifyMaterialError(kind string, code int, hasAPI bool, msg string, tooLarge bool) string {
	if tooLarge {
		return "file exceeds size limit"
	}
	if hasAPI {
		switch code {
		case CodeAppScopeMissing:
			scope := extractScopeHint(msg, kind)
			if scope != "" {
				return fmt.Sprintf("missing Feishu app permission (%s)", scope)
			}
			return "missing Feishu app permission"
		case 99991663, 99991664, 99991668, 99991671, 1770032, 131006, 1254302, 230002, http.StatusForbidden:
			if kind == "im" {
				return "bot does not have permission to download this chat resource"
			}
			return "bot does not have access to this document"
		case 1770002, 131005, 1254040, 230011, http.StatusNotFound:
			if kind == "im" {
				return "meeting chat image is not downloadable via IM resource API"
			}
			return "document not found or inaccessible"
		default:
			if code > 0 {
				return fmt.Sprintf("could not read content (Feishu API code %d)", code)
			}
		}
	}
	return "could not read content (request failed)"
}

func extractScopeHint(msg, kind string) string {
	if found := scopeNameRe().FindAllString(msg, 3); len(found) > 0 {
		var dedup []string
		for _, s := range found {
			if !slices.Contains(dedup, s) {
				dedup = append(dedup, s)
			}
		}
		return strings.Join(dedup, ", ")
	}
	switch kind {
	case "docx":
		return "docx:document:readonly"
	case "wiki":
		return "wiki:node:read"
	case "sheet":
		return "sheets:spreadsheet:readonly"
	case "bitable":
		return "bitable:app:readonly"
	case "doc":
		return "docs:doc:readonly"
	case "im":
		return "im:resource"
	default:
		return ""
	}
}

// HostOfURL extracts the lowercased hostname from a URL string, or "" on parse failure.
func HostOfURL(raw string) string {
	p, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(p.Hostname())
}
