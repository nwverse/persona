package bot

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
)

var (
	errConflict      = errSentinel("record revision conflict")
	errUnknownCommit = errSentinel("commit outcome unknown")
)

type errSentinel string

func (e errSentinel) Error() string { return string(e) }

// fakeRecords is an in-memory structured-records backend with CAS revisions.
type fakeRecords struct {
	high     int64 // All bot records share one collection.
	mu       sync.Mutex
	records  map[string]map[string]fakeRecord
	requests int
	// commitFail makes every commit fail (simulates an unknown outcome).
	commitFail bool
}

type fakeRecord struct {
	revision int64
	sortKey  string
	data     []byte
}

func newFakeRecords() *fakeRecords {
	return &fakeRecords{records: map[string]map[string]fakeRecord{}}
}

func (f *fakeRecords) StorageRequest(_ context.Context) (wire.StorageRequestResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	return wire.StorageRequestResult{RequestID: "req-" + strconv.Itoa(f.requests)}, nil
}

func (f *fakeRecords) RecordsGet(_ context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := wire.RecordsGetResult{Results: []wire.RecordLookup{}}
	for _, key := range p.Keys {
		lookup := wire.RecordLookup{Key: key}
		if coll, ok := f.records[p.Collection]; ok {
			if rec, ok := coll[key]; ok {
				lookup.Found = true
				lookup.Record = &wire.StorageRecord{
					Key: key, Revision: strconv.FormatInt(rec.revision, 10),
					DataB64: base64.StdEncoding.EncodeToString(rec.data),
				}
			}
		}
		out.Results = append(out.Results, lookup)
	}
	return out, nil
}

func (f *fakeRecords) RecordsCommit(_ context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.commitFail {
		return wire.RecordsCommitResult{}, errUnknownCommit
	}
	for _, op := range batch.Ops {
		expected, _ := strconv.ParseInt(op.ExpectedRevision, 10, 64)
		if op.Op != "put" && (op.Op != "remove" || expected == 0) || f.records[op.Collection][op.Key].revision != expected {
			return wire.RecordsCommitResult{}, errConflict
		}
		if op.Op == "put" && base64.StdEncoding.DecodedLen(len(*op.DataB64)) > ext.RecordValueBytes+2 {
			return wire.RecordsCommitResult{}, ext.ErrRecordInvalid
		}
	}
	head := wire.RecordCommitHead{Collection: receiptCollection}
	for _, op := range batch.Ops {
		if op.Op == "remove" {
			delete(f.records[op.Collection], op.Key)
			f.high++
			head.Changed++
			if head.FirstSeq == "" {
				head.FirstSeq = ext.RecordSequence(f.high)
			}
			continue
		}
		data, _ := base64.StdEncoding.DecodeString(*op.DataB64)
		sortKey, _ := base64.StdEncoding.DecodeString(*op.SortKeyB64)
		if f.records[op.Collection] == nil {
			f.records[op.Collection] = map[string]fakeRecord{}
		}
		if old, found := f.records[op.Collection][op.Key]; found && old.sortKey == string(sortKey) && string(old.data) == string(data) {
			continue
		}
		f.high++
		head.Changed++
		if head.FirstSeq == "" {
			head.FirstSeq = ext.RecordSequence(f.high)
		}
		f.records[op.Collection][op.Key] = fakeRecord{revision: f.high, sortKey: string(sortKey), data: data}
	}
	head.HighSeq = ext.RecordSequence(f.high)
	return wire.RecordsCommitResult{State: "committed", Heads: []wire.RecordCommitHead{head}}, nil
}

// RecordsScan answers sort_asc pages of at most three records, so callers have to follow HasMore.
func (f *fakeRecords) RecordsScan(_ context.Context, p wire.RecordsScanParams) (wire.RecordsScanResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lower, _ := base64.StdEncoding.DecodeString(p.LowerB64)
	upper, _ := base64.StdEncoding.DecodeString(p.UpperB64)
	var out wire.RecordsScanResult
	for key, rec := range f.records[p.Collection] {
		if rec.sortKey >= string(lower) && rec.sortKey < string(upper) {
			out.Records = append(out.Records, wire.StorageRecord{
				Key: key, Revision: strconv.FormatInt(rec.revision, 10),
				SortKeyB64: base64.StdEncoding.EncodeToString([]byte(rec.sortKey)),
				DataB64:    base64.StdEncoding.EncodeToString(rec.data),
			})
		}
	}
	decoded := func(r wire.StorageRecord) string {
		b, _ := base64.StdEncoding.DecodeString(r.SortKeyB64)
		return string(b)
	}
	slices.SortFunc(out.Records, func(a, b wire.StorageRecord) int { return strings.Compare(decoded(a), decoded(b)) })
	if limit := min(p.Limit, 3); len(out.Records) > limit {
		out.Records, out.HasMore = out.Records[:limit], true
	}
	return out, nil
}

// waiting counts the inbound jobs still stored.
func (f *fakeRecords) waiting() (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for key := range f.records[receiptCollection] {
		if strings.HasPrefix(key, inboundPrefix) {
			n++
		}
	}
	return n
}

// seed inserts a record directly (simulating a previous process that crashed).
func (f *fakeRecords) seed(collection, key string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.records[collection] == nil {
		f.records[collection] = map[string]fakeRecord{}
	}
	f.high++
	f.records[collection][key] = fakeRecord{revision: f.high, sortKey: key, data: data}
}

func (f *fakeRecords) get(collection, key string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rec, ok := f.records[collection][key]; ok {
		return rec.data
	}
	return nil
}

// failIndexOnceRecords fails the first commit that carries a message-id index
// op, before any op is applied. Later commits delegate normally, so the failure
// models a transient storage error with the receipt CAS revision still valid.
type failIndexOnceRecords struct {
	*fakeRecords
	mu     sync.Mutex
	failed bool
}

func (f *failIndexOnceRecords) RecordsCommit(ctx context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error) {
	f.mu.Lock()
	first := !f.failed && batchHasMessageIndex(batch)
	if first {
		f.failed = true
		f.mu.Unlock()
		return wire.RecordsCommitResult{}, errUnknownCommit
	}
	f.mu.Unlock()
	return f.fakeRecords.RecordsCommit(ctx, batch)
}

func batchHasMessageIndex(batch ext.RecordBatch) bool {
	for _, op := range batch.Ops {
		if strings.HasPrefix(op.Key, messageIndexPrefix) {
			return true
		}
	}
	return false
}

// feishuFake is an HTTP stand-in for the platform's tenant token, send/reply,
// update and upload endpoints.
type feishuFake struct {
	t *testing.T

	server *httptest.Server
	mu     sync.Mutex

	sendCalls   []sendCallRecord
	replyCalls  []sendCallRecord
	updateCalls []updateCallRecord
	uuidSeen    map[string]string
	dedupCalls  int
	imageCalls  int
	fileCalls   int

	// messageRequests counts every POST to the message endpoints, including uuid dedup hits.
	messageRequests int
	// sendScript is a FIFO of scripted replies consumed by message POSTs; when empty, sendMode decides.
	sendScript []scriptedSendReply

	// sendMode controls the first /messages answer.
	sendMode string // "ok" (default), "500", "malformed", "400"

	order         []string
	failImageSend bool
	failCardSend  bool
	uploadFail    bool
	// messageReads counts GET /im/v1/messages/:id. The default app has send scopes only, so reads are denied.
	messageReads int
	// resourceCalls counts GET /im/v1/messages/:id/resources/:key.
	resourceCalls int
	// resources holds static mock responses keyed by "<message_id>/<kind>/<key>".
	resources map[string]fakeResource
	// resourceScripts holds FIFO scripted responses keyed by "<message_id>/<kind>/<key>".
	resourceScripts map[string][]fakeResource
	// messageItems holds static data payloads ({"items":[...]}) keyed by "<message_id>" or "<message_id>:card".
	messageItems map[string]string
	// messageScripts holds FIFO scripted GET responses keyed by "<message_id>" or "<message_id>:card".
	messageScripts map[string][]scriptedGetReply
}

type fakeResource struct {
	status        int
	contentType   string
	contentLength int64
	body          []byte
	headers       http.Header
}

type scriptedGetReply struct {
	status  int
	body    string
	headers http.Header
}

type sendCallRecord struct {
	path string
	body map[string]any
}

// scriptedSendReply is one queued platform response for a message send/reply POST.
type scriptedSendReply struct {
	status  int
	code    int
	msg     string
	headers http.Header
}

type updateCallRecord struct {
	path    string
	method  string
	msgType string
	content string
}

func newFeishuFake(t *testing.T) *feishuFake {
	t.Helper()
	f := &feishuFake{
		t:               t,
		sendMode:        "ok",
		uuidSeen:        map[string]string{},
		resources:       map[string]fakeResource{},
		resourceScripts: map[string][]fakeResource{},
		messageItems:    map[string]string{},
		messageScripts:  map[string][]scriptedGetReply{},
	}
	mux := http.NewServeMux()

	mux.HandleFunc("/open-apis/auth/v3/tenant_access_token/internal", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"tenant_access_token":"tenant-token","expire":7200}`)
	})

	handleSend := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		uuid, _ := parsed["uuid"].(string)
		f.mu.Lock()
		f.messageRequests++
		if uuid != "" {
			if mid, ok := f.uuidSeen[uuid]; ok {
				f.dedupCalls++
				f.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"code":0,"data":{"message_id":"`+mid+`"}}`)
				return
			}
		}
		rec := sendCallRecord{path: r.URL.Path, body: parsed}
		if stringsContains(r.URL.Path, "/reply") {
			f.replyCalls = append(f.replyCalls, rec)
		} else {
			f.sendCalls = append(f.sendCalls, rec)
		}
		mode := f.sendMode
		msgType := toString(parsed["msg_type"])
		f.order = append(f.order, "send:"+msgType)
		failImage := f.failImageSend
		var script *scriptedSendReply
		if len(f.sendScript) > 0 {
			queued := f.sendScript[0]
			f.sendScript = f.sendScript[1:]
			script = &queued
		}
		f.mu.Unlock()

		if script != nil {
			for k, vs := range script.headers {
				for _, v := range vs {
					w.Header().Add(k, v)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(script.status)
			var payload []byte
			if script.code == 0 {
				payload = []byte(`{"code":0,"data":{"message_id":"om_scripted_1"}}`)
			} else {
				payload, _ = json.Marshal(map[string]any{"code": script.code, "msg": script.msg})
			}
			_, _ = w.Write(payload)
			if script.code == 0 && uuid != "" {
				f.mu.Lock()
				f.uuidSeen[uuid] = "om_scripted_1"
				f.mu.Unlock()
			}
			return
		}

		if failImage && msgType == "image" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"code":230001,"msg":"image rejected"}`)
			return
		}
		if f.failCardSend && msgType == "interactive" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"code":230001,"msg":"card rejected"}`)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "500":
			w.WriteHeader(500)
			_, _ = io.WriteString(w, `{"code":99991400,"msg":"busy"}`)
		case "malformed":
			w.WriteHeader(200)
			_, _ = io.WriteString(w, `{not json`)
		case "400":
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"code":230001,"msg":"bad request"}`)
		default:
			if uuid != "" {
				f.mu.Lock()
				f.uuidSeen[uuid] = "om_sent_1"
				f.mu.Unlock()
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"message_id":"om_sent_1"}}`)
		}
	}
	mux.HandleFunc("/open-apis/im/v1/messages", handleSend)
	mux.HandleFunc("/open-apis/im/v1/messages/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			f.serveMessageGet(w, r)
			return
		}
		if r.Method == http.MethodPatch || r.Method == http.MethodPut {
			body, _ := io.ReadAll(r.Body)
			var parsed map[string]any
			_ = json.Unmarshal(body, &parsed)
			f.mu.Lock()
			f.updateCalls = append(f.updateCalls, updateCallRecord{
				path: r.URL.Path, method: r.Method, msgType: toString(parsed["msg_type"]),
				content: toString(parsed["content"]),
			})
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
			return
		}
		handleSend(w, r)
	})
	mux.HandleFunc("/open-apis/im/v1/images", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.imageCalls++
		f.order = append(f.order, "upload:image")
		fail := f.uploadFail
		f.mu.Unlock()
		if fail {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"code":230001,"msg":"upload rejected"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"data":{"image_key":"img_key_1"}}`)
	})
	mux.HandleFunc("/open-apis/im/v1/files", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.fileCalls++
		f.order = append(f.order, "upload:file")
		fail := f.uploadFail
		f.mu.Unlock()
		if fail {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"code":230001,"msg":"upload rejected"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"data":{"file_key":"file_key_1"}}`)
	})

	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *feishuFake) counts() (send, reply, update, images, files int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sendCalls), len(f.replyCalls), len(f.updateCalls), f.imageCalls, f.fileCalls
}

func (f *feishuFake) eventOrder() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.order...)
}

func (f *feishuFake) updates() []updateCallRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]updateCallRecord, len(f.updateCalls))
	copy(out, f.updateCalls)
	return out
}

func (f *feishuFake) distinctUUIDs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.uuidSeen)
}

func (f *feishuFake) messageReadCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.messageReads
}

func (f *feishuFake) serveMessageGet(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/open-apis/im/v1/messages/")
	if msgID, resKey, isRes := strings.Cut(rest, "/resources/"); isRes {
		lookup := msgID + "/" + r.URL.Query().Get("type") + "/" + resKey
		f.mu.Lock()
		f.resourceCalls++
		res, found := f.resources[lookup]
		if q := f.resourceScripts[lookup]; len(q) > 0 {
			res, f.resourceScripts[lookup], found = q[0], q[1:], true
		}
		f.mu.Unlock()
		if !found {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":234003,"msg":"resource not found"}`)
			return
		}
		for k, vs := range res.headers {
			w.Header()[k] = append([]string(nil), vs...)
		}
		if res.contentType != "" {
			w.Header().Set("Content-Type", res.contentType)
		}
		if res.contentLength > 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(res.contentLength, 10))
		}
		status := res.status
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = w.Write(res.body)
		return
	}

	key := rest
	if r.URL.Query().Get("card_msg_content_type") == "user_card_content" {
		key = rest + ":card"
	}
	f.mu.Lock()
	f.messageReads++
	var scripted *scriptedGetReply
	for _, k := range []string{key, rest} {
		if q := f.messageScripts[k]; len(q) > 0 {
			rep := q[0]
			f.messageScripts[k], scripted = q[1:], &rep
			break
		}
	}
	dataJSON, hasData := f.messageItems[key]
	if !hasData && key != rest {
		dataJSON, hasData = f.messageItems[rest]
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if scripted != nil {
		for k, vs := range scripted.headers {
			w.Header()[k] = append([]string(nil), vs...)
		}
		if scripted.status > 0 {
			w.WriteHeader(scripted.status)
		}
		_, _ = io.WriteString(w, scripted.body)
		return
	}
	if hasData {
		_, _ = io.WriteString(w, `{"code":0,"data":`+dataJSON+`}`)
		return
	}
	// The paired app is granted send scopes only (im:message:send_as_bot); reading a message
	// needs im:message:readonly and must never be required to reply.
	w.WriteHeader(http.StatusForbidden)
	_, _ = io.WriteString(w, `{"code":99991672,"msg":"no permission to read message"}`)
}

func (f *feishuFake) resourceCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resourceCalls
}

func (f *feishuFake) setResource(msgID, kind, key string, res fakeResource) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resources[msgID+"/"+kind+"/"+key] = res
}

func (f *feishuFake) queueResource(msgID, kind, key string, replies ...fakeResource) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lookup := msgID + "/" + kind + "/" + key
	f.resourceScripts[lookup] = append(f.resourceScripts[lookup], replies...)
}

func (f *feishuFake) setMessageData(msgID string, userCard bool, dataJSON string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := msgID
	if userCard {
		key += ":card"
	}
	f.messageItems[key] = dataJSON
}

func (f *feishuFake) queueMessageGet(msgID string, userCard bool, replies ...scriptedGetReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := msgID
	if userCard {
		key += ":card"
	}
	f.messageScripts[key] = append(f.messageScripts[key], replies...)
}

func (f *feishuFake) dedupCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dedupCalls
}

func (f *feishuFake) setMode(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendMode = mode
}

// queueScriptedReplies appends responses consumed in order by message POSTs.
func (f *feishuFake) queueScriptedReplies(replies ...scriptedSendReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendScript = append(f.sendScript, replies...)
}

func (f *feishuFake) messageRequestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.messageRequests
}

func toString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func stringsContains(s, sub string) bool {
	return len(s) >= len(sub) && indexOfStr(s, sub) >= 0
}

func indexOfStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// waitInbound waits until no lane is running.
func (s *Service) waitInbound(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.inbound.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// buildService wires a bot service to the fake platform HTTP server and records backend.
func buildService(t *testing.T, feishu *feishuFake, recs *fakeRecords, host Host) *Service {
	t.Helper()
	client := larkauth.NewClient(http.DefaultClient, time.Now, larkauth.App{
		AppID: testAppID, AppSecret: "secret", Open: feishu.server.URL,
	}, nil)
	id := &fakeIdentity{owner: testOwnerOpenID, ownerChat: "oc_dm", groups: map[string]bool{"oc_group_1": true}}
	cfg := config{
		appID:        testAppID,
		domain:       feishu.server.URL,
		contribution: "feishu",
		platform:     client,
		host:         host,
		identity:     id.read,
		httpClient:   http.DefaultClient,
		records:      recs,
		now:          time.Now,
		wait:         func(context.Context, time.Duration) error { return nil },
		logf:         func(string, ...any) {},
	}
	return newService(cfg)
}

var _ = strings.Contains
