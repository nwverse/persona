package bot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// receiptCollection is the granted "chat" records collection. It is unused by the sync store, which keeps
// its state in "state"/"journal"; send receipts live under the "send/" key prefix.
const receiptCollection = "chat"
const receiptKeyPrefix = "send/"

const (
	stateSending = "sending"
	stateSent    = "sent"
	stateUnknown = "unknown"
	stateFailed  = "failed"
)

// receiptDoc is the durable intent and outcome of one channel.send ref. The fingerprint binds the exact
// body and destination, so a reused ref with different content is a conflict, never a second send.
type receiptDoc struct {
	Ref         string    `json:"ref"`
	Fingerprint string    `json:"fp"`
	State       string    `json:"state"`
	MessageID   string    `json:"mid,omitempty"`
	MessageIDs  []string  `json:"mids,omitempty"`
	Card        bool      `json:"card,omitempty"`
	At          time.Time `json:"at"`
	Err         string    `json:"err,omitempty"`
}

// recordsClient is the storage.records subset the receipt store needs (*ext.Hub).
type recordsClient interface {
	StorageRequest(ctx context.Context) (wire.StorageRequestResult, error)
	RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error)
	RecordsCommit(ctx context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error)
}

var (
	errFingerprintConflict = errors.New("send ref reused with different content or destination")
	errReceiptConflict     = errors.New("send receipt changed concurrently")
)

func receiptKey(ref string) string { return receiptKeyOf(ref) }

func receiptKeyOf(ref string) string {
	sum := sha256.Sum256([]byte("send:" + ref))
	return receiptKeyPrefix + hex.EncodeToString(sum[:])
}

func messageIndexKey(messageID string) string {
	sum := sha256.Sum256([]byte("mid:" + messageID))
	return "mid/" + hex.EncodeToString(sum[:])
}

func fingerprintOf(p wire.ChannelSendParams) string {
	h := sha256.New()
	h.Write([]byte(p.Ref))
	h.Write([]byte{0})
	h.Write([]byte(p.Text))
	h.Write([]byte(p.Kind))
	h.Write([]byte(p.ReplyTo))
	if p.Ask != nil {
		ask, _ := json.Marshal(p.Ask)
		h.Write(ask)
	}
	for _, img := range p.Images {
		h.Write([]byte(img.Mime))
		h.Write([]byte(img.Data))
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

func (s *Service) loadReceipt(ctx context.Context, key string) (*receiptDoc, int64, bool, error) {
	if s.cfg.records == nil {
		return nil, 0, false, errors.New("records storage unavailable")
	}
	res, err := s.cfg.records.RecordsGet(ctx, wire.RecordsGetParams{Collection: receiptCollection, Keys: []string{key}})
	if err != nil {
		return nil, 0, false, err
	}
	for _, lookup := range res.Results {
		if lookup.Key != key || !lookup.Found || lookup.Record == nil {
			continue
		}
		raw, err := decodeRecordData(lookup.Record.DataB64)
		if err != nil {
			return nil, 0, false, err
		}
		var doc receiptDoc
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, 0, false, err
		}
		rev, _ := parseRevision(lookup.Record.Revision)
		return &doc, rev, true, nil
	}
	return nil, 0, false, nil
}

func decodeRecordData(b64 string) ([]byte, error) {
	return ext.StorageValue(b64)
}

func parseRevision(v string) (int64, error) {
	var n int64
	for _, ch := range v {
		if ch < '0' || ch > '9' {
			return 0, errors.New("bad revision")
		}
		n = n*10 + int64(ch-'0')
	}
	return n, nil
}

// putReceipt commits one record at the expected revision. A commit error is returned: the caller must not
// call the platform unless the claim is known to have been stored.
func (s *Service) putReceipt(ctx context.Context, key string, expected int64, doc *receiptDoc) error {
	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	op, err := ext.RecordPut(receiptCollection, key, expected, []byte(key), data)
	if err != nil {
		return err
	}
	req, err := s.cfg.records.StorageRequest(ctx)
	if err != nil {
		return err
	}
	_, err = s.cfg.records.RecordsCommit(ctx, ext.RecordBatch{RequestID: req.RequestID, Ops: []wire.RecordOperation{op}})
	if err != nil {
		return errReceiptConflict
	}
	return nil
}

// indexMessage maps a platform message id to its send ref so edit can tell cards from text.
func (s *Service) indexMessage(ctx context.Context, messageID, key string) error {
	if messageID == "" {
		return nil
	}
	idxKey := messageIndexKey(messageID)
	op, err := ext.RecordPut(receiptCollection, idxKey, 0, []byte(idxKey), []byte(key))
	if err != nil {
		return err
	}
	req, err := s.cfg.records.StorageRequest(ctx)
	if err != nil {
		return err
	}
	_, err = s.cfg.records.RecordsCommit(ctx, ext.RecordBatch{RequestID: req.RequestID, Ops: []wire.RecordOperation{op}})
	return err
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
			raw, err := decodeRecordData(lookup.Record.DataB64)
			if err == nil {
				return strings.TrimSpace(string(raw)), nil
			}
		}
	}
	return "", nil
}
