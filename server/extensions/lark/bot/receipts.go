package bot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const receiptCollection = "chat"
const receiptKeyPrefix = "send/"
const messageIndexPrefix = "mid/"

const (
	segPending = "pending" // planned; a live run moves it before dispatch, a restart treats it as unknown
	segSending = "sending"
	segSent    = "sent"
	segUnknown = "unknown"
	segFailed  = "failed"
)

// segmentDoc is one platform message: the main text/card or one image/file. Each segment has its own
// stable Feishu uuid so a retry never makes the platform deduplicate a later segment against an earlier one.
type segmentDoc struct {
	Index     int    `json:"i"`
	Kind      string `json:"k"` // card | text | image | file
	UUID      string `json:"u"`
	State     string `json:"s"`
	MessageID string `json:"mid,omitempty"`
	UploadKey string `json:"uk,omitempty"`
}

// receiptDoc is the durable intent and per-segment outcome of one channel.send ref. The fingerprint binds
// the exact structured payload, so a reused ref with different content is a conflict, never a second send.
type receiptDoc struct {
	revision int64 // Assigned by the collection, never encoded in the document.
	// stored is the exact serialized bytes of the receipt as last read from
	// storage or successfully written. It lets saveReceipt tell a real receipt
	// write from an index-only batch, whose head sequence belongs to the index.
	// It is runtime state and never encoded.
	stored []byte
	// pendingIndex is a message-id reverse index that must accompany the next
	// successful commit after an indexed save failed. It is runtime state and
	// never encoded.
	pendingIndex string
	Pair         string       `json:"pair,omitempty"`
	Generation   int64        `json:"generation,omitempty"`
	Ref          string       `json:"ref"`
	Fingerprint  string       `json:"fp"`
	State        string       `json:"state"`
	MessageID    string       `json:"mid,omitempty"`
	Segments     []segmentDoc `json:"segs"`
	At           time.Time    `json:"at"`
	Err          string       `json:"err,omitempty"`
	// CardText is the original question of a button card, clipped to the same
	// bound the hub uses when it takes the card down (channelpace.maxOverText).
	// It is cleared once the hub edits the card. Absent on receipts written by
	// older versions and on messages without buttons.
	CardText string `json:"ct,omitempty"`
}

// overCardTextLimit mirrors channelpace.maxOverText (1200 runes); the plugin
// cannot import the host package, so the bound is kept here.
const overCardTextLimit = 1200

// clipOverCardText trims and cuts text to overCardTextLimit runes with an
// ellipsis, matching channel.Clip used by the hub's takeDown text.
func clipOverCardText(s string) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= overCardTextLimit {
		return string(runes)
	}
	return string(runes[:overCardTextLimit]) + "…"
}

// recordsClient is the storage.records subset the receipt store and the inbound queue need (*ext.Hub).
type recordsClient interface {
	StorageRequest(ctx context.Context) (wire.StorageRequestResult, error)
	RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error)
	RecordsScan(ctx context.Context, p wire.RecordsScanParams) (wire.RecordsScanResult, error)
	RecordsCommit(ctx context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error)
}

var (
	errFingerprintConflict = errors.New("send ref reused with different content or destination")
	errReceiptConflict     = errors.New("send receipt changed concurrently")
	// errDefiniteNotSent marks a failure before the message request reached the platform (token, upload,
	// cancellation, no owner): retrying the segment cannot duplicate a message.
	errDefiniteNotSent = errors.New("message definitely not sent")
)

func receiptKeyOf(ref string) string {
	sum := sha256.Sum256([]byte("send:" + ref))
	return receiptKeyPrefix + hex.EncodeToString(sum[:])
}

func messageIndexKey(messageID string) string {
	sum := sha256.Sum256([]byte("mid:" + messageID))
	return messageIndexPrefix + hex.EncodeToString(sum[:])
}

// fingerprintMarshal is the JSON encoder the fingerprint hashes. It is a test seam for the encode-error path.
var fingerprintMarshal = json.Marshal

// fingerprintOf hashes the structured params, so field boundaries cannot collide the way concatenation can.
// A payload that cannot be encoded is an error, never a fallback fingerprint that could merge two contents.
func fingerprintOf(p wire.ChannelSendParams) (string, error) {
	raw, err := fingerprintMarshal(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16]), nil
}

func (s *Service) loadReceipt(ctx context.Context, key string) (*receiptDoc, bool, error) {
	if s.cfg.records == nil {
		return nil, false, errors.New("records storage unavailable")
	}
	res, err := s.cfg.records.RecordsGet(ctx, wire.RecordsGetParams{Collection: receiptCollection, Keys: []string{key}})
	if err != nil {
		return nil, false, err
	}
	for _, lookup := range res.Results {
		if lookup.Key != key || !lookup.Found || lookup.Record == nil {
			continue
		}
		data, err := ext.StorageValue(lookup.Record.DataB64)
		if err != nil {
			return nil, false, err
		}
		var doc receiptDoc
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, false, err
		}
		doc.revision, err = strconv.ParseInt(lookup.Record.Revision, 10, 64)
		if err != nil || doc.revision <= 0 {
			return nil, false, errReceiptConflict
		}
		doc.stored = data
		return &doc, true, nil
	}
	return nil, false, nil
}

// saveReceipt puts the receipt first, followed by the optional reverse index
// in the same batch. Revisions are collection sequences. Other records can
// advance them between any two writes, including the pairing and index.
//
// The hub assigns each changed op its own sequence and returns the first
// changed op as FirstSeq. When the receipt put is an identical no-op while the
// index op is created, FirstSeq describes the index, so doc.revision is only
// derived from it when the receipt's own bytes changed. An index request that
// fails to commit stays pending and is re-attached to later saves until a batch
// carrying it succeeds. A conflict is returned without re-reading or
// overwriting the receipt.
func (s *Service) saveReceipt(ctx context.Context, key string, doc *receiptDoc, index string) error {
	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if index != "" {
		doc.pendingIndex = index
	}
	indexID := doc.pendingIndex
	op, err := ext.RecordPut(receiptCollection, key, doc.revision, []byte(key), data)
	if err != nil {
		return err
	}
	ops := []wire.RecordOperation{op}
	if indexID != "" {
		id := messageIndexKey(indexID)
		idx, err := ext.RecordPut(receiptCollection, id, 0, []byte(id), []byte(key))
		if err != nil {
			return err
		}
		ops = append(ops, idx)
	}
	req, err := s.cfg.records.StorageRequest(ctx)
	if err != nil {
		return err
	}
	result, err := s.cfg.records.RecordsCommit(ctx, ext.RecordBatch{RequestID: req.RequestID, Ops: ops})
	if err != nil {
		// The batch may not have applied. Keep the previous revision and the
		// pending index so a later save retries the same CAS with the index.
		return err
	}
	if len(result.Heads) != 1 || result.Heads[0].Collection != receiptCollection {
		return errReceiptConflict
	}
	head := result.Heads[0]
	receiptChanged := doc.stored == nil || !bytes.Equal(data, doc.stored)
	if head.Changed == 0 {
		if doc.revision == 0 {
			// A first create must change the receipt; an empty head is malformed.
			return errReceiptConflict
		}
		// Fully idempotent batch: the receipt and any index were already stored.
	} else if receiptChanged {
		// The receipt is op 1; its own write is the first changed sequence.
		rev, err := strconv.ParseInt(head.FirstSeq, 10, 64)
		if err != nil || rev <= doc.revision {
			return errReceiptConflict
		}
		doc.revision = rev
	}
	doc.stored = data
	if indexID != "" {
		doc.pendingIndex = ""
	}
	return nil
}

func (s *Service) receiptForMessage(ctx context.Context, messageID string) (string, error) {
	if s.cfg.records == nil || messageID == "" {
		return "", nil
	}
	res, err := s.cfg.records.RecordsGet(ctx, wire.RecordsGetParams{
		Collection: receiptCollection, Keys: []string{messageIndexKey(messageID)},
	})
	if err != nil {
		return "", err
	}
	for _, lookup := range res.Results {
		if lookup.Found && lookup.Record != nil {
			raw, err := ext.StorageValue(lookup.Record.DataB64)
			if err == nil {
				return string(raw), nil
			}
		}
	}
	return "", nil
}

// segmentKindForMessage resolves the segment kind through the atomic message-id index. The plugin has
// never been registered before the atomic index existed, so there are no older receipts to scan.
func (s *Service) segmentKindForMessage(ctx context.Context, messageID string) (kind string, found bool, err error) {
	ref, err := s.receiptForMessage(ctx, messageID)
	if err != nil || ref == "" {
		return "", false, err
	}
	doc, ok, err := s.loadReceipt(ctx, ref)
	if err != nil || !ok {
		return "", false, err
	}
	for _, seg := range doc.Segments {
		if seg.MessageID == messageID {
			return seg.Kind, true, nil
		}
	}
	return "", false, nil
}

// cardTextForMessage returns the stored question body for a sent card through
// the atomic message-id index. Any missing record or read error yields "" so
// the caller can answer with a toast instead of replacing the card. The read is
// bounded by the callback window.
func (s *Service) cardTextForMessage(parent context.Context, messageID string) string {
	ctx, cancel := context.WithTimeout(parent, s.cfg.cardReadTimeout)
	defer cancel()
	ref, err := s.receiptForMessage(ctx, messageID)
	if err != nil || ref == "" {
		return ""
	}
	doc, found, err := s.loadReceipt(ctx, ref)
	if err != nil || !found {
		return ""
	}
	return doc.CardText
}

// clearCardText removes the question body once the hub edited the card. It
// never fails the caller and never logs the body: a CAS conflict or storage
// error is only a diagnostic, and the receipt/index remain usable.
func (s *Service) clearCardText(parent context.Context, messageID string) {
	if s.cfg.records == nil || messageID == "" {
		return
	}
	// The host edit call's context can end when the edit returns; clearing must
	// not be canceled with it, but stays bounded so it cannot hang the caller.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), s.cfg.cardReadTimeout)
	defer cancel()
	ref, err := s.receiptForMessage(ctx, messageID)
	if err != nil || ref == "" {
		return
	}
	doc, found, err := s.loadReceipt(ctx, ref)
	if err != nil || !found || doc.CardText == "" {
		return
	}
	doc.CardText = ""
	if err := s.saveReceipt(ctx, ref, doc, ""); err != nil {
		s.cfg.logf("lark bot: clear ended card body: %v", err)
	}
}
