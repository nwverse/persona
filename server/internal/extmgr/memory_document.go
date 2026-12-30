package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

var errMemoryDocument = errors.New("complete exportable document unavailable")

// Ask only the collecting extension. Its structured document route reads
// the entire block tree without the assistant tool's max_chars preview.
func (h *Manager) MemoryDocument(ctx context.Context, source, link string) (string, error) {
	hp, item := h.extensions.messagingOwner(source)
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || hp == nil || hp.id != source || !slices.Contains(item.Capabilities, "documents") {
		return "", errMemoryDocument
	}
	end, err := hp.proc.BeginHTTP(ctx)
	if err != nil {
		return "", errMemoryDocument
	}
	defer end()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/messaging/"+url.PathEscape(source)+"/documents?url="+url.QueryEscape(link), nil)
	if err != nil {
		return "", errMemoryDocument
	}
	rec := &bufferedAnswer{header: http.Header{}}
	hp.serveExtensionHTTP(rec, req)
	if rec.over || rec.status != 0 && rec.status != http.StatusOK {
		return "", errMemoryDocument
	}
	return memoryDocumentText(rec.body.Bytes())
}

func memoryDocumentText(raw []byte) (string, error) {
	var doc struct {
		wire.MessagingDocument
		Truncated bool `json:"truncated"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Truncated || doc.Partial || doc.Permission == nil || !doc.Permission.Copy || !doc.Permission.Export {
		return "", errMemoryDocument
	}
	var out strings.Builder
	var visit func([]wire.MessagingDocBlock)
	visit = func(blocks []wire.MessagingDocBlock) {
		for _, b := range blocks {
			for _, p := range b.Parts {
				if p.Kind == "break" {
					out.WriteByte('\n')
				} else {
					out.WriteString(p.Text)
				}
			}
			out.WriteByte('\n')
			visit(b.Items)
			for _, row := range b.Rows {
				visit(row)
			}
		}
	}
	visit(doc.Blocks)
	if strings.TrimSpace(out.String()) == "" {
		return "", errMemoryDocument
	}
	return strings.TrimSpace(out.String()), nil
}
