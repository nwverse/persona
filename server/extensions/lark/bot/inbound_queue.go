package bot

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The inbound queue keeps two promises while slow work (downloads, quotes, forwards and the wait for a forward's
// note) runs off the long-connection ACK path:
//
//   - Order: each chat or topic is one lane, and a lane hands over one message at a time in arrival order. A text that
//     comes while its lane is busy joins the lane instead of overtaking it. Lanes run side by side.
//   - Delivery: a message is stored before the platform gets its 200 and removed only once the host has it. Until then it
//     is tried again, also by the next run. The host takes each message id once, so a repeat after a crash is safe.
//
// A message with nothing to fetch whose lane is idle skips the queue: the host's answer is its ACK.
const (
	maxInboundWorkers = 8
	maxInboundPending = 64
	// inboundDoneTTL outlasts the platform's redeliveries, the last of which comes some seven hours later.
	inboundDoneTTL  = 8 * time.Hour
	maxInboundDone  = 512
	inboundRetryMin = 500 * time.Millisecond
	inboundRetryMax = time.Minute
	// queuedReceiveTimeout leaves the hub its own wait (about a minute) for an assistant that is restarting.
	queuedReceiveTimeout   = 90 * time.Second
	defaultForwardNoteWait = 3 * time.Second

	inboundPrefix  = "inbound/"
	inboundUpper   = "inbound0" // '0' follows '/'
	inboundDoneKey = "inbound-done"
	// A longer text is stored raw beside its job: one message may exceed the limit of one record.
	maxInlineText    = 8 << 10
	inboundTextChunk = 90 << 10

	// guestIgnoredCode is the hub's final refusal of a visitor's request.
	guestIgnoredCode = "guest_topic_ignored"
)

var errInboundOverloaded = errors.New("lark bot: inbound queue full")

// inboundJob is one accepted message waiting for its turn: what the event said and what is still to be fetched,
// never fetched content or a token.
type inboundJob struct {
	Seq        int64               `json:"seq"`
	At         time.Time           `json:"at"`
	Owner      string              `json:"owner"`
	Pair       string              `json:"pair"`
	Generation int64               `json:"generation"`
	MsgType    string              `json:"type"`
	Msg        wire.ChannelMessage `json:"msg"`
	Media      []inboundMedia      `json:"media,omitempty"`
	Forward    bool                `json:"forward,omitempty"`
	Quote      bool                `json:"quote,omitempty"`
	TextParts  int                 `json:"text_parts,omitempty"`
	// Bare is stored before the message first goes in without the quote it could not read. The host keeps what it took
	// first, so a later attempt that does have the forward's history no longer stands for that forward.
	Bare bool `json:"bare,omitempty"`

	// A private forward's wait for its note, under inboundQueue.mu.
	settled bool
	note    *inboundJob
	wake    context.CancelFunc
	// history is the expanded forward this note carries. Only the lane's runner uses it.
	history string
}

func (j *inboundJob) id() string   { return j.Msg.ID }
func (j *inboundJob) lane() string { return j.Msg.ChatID + "\x00" + j.Msg.TopicID }
func (j *inboundJob) direct() bool { return j.Msg.ChatKind == "direct" }
func (j *inboundJob) slow() bool   { return len(j.Media) > 0 || j.Forward || j.Quote }

func (j *inboundJob) isNote() bool {
	return j.direct() && canBeForwardNote(j.MsgType, j.Msg.Text, j.Msg.ReplyTo)
}

// allowed checks again, at delivery, the pairing and chat that admitted the message: either can change meanwhile.
func (j *inboundJob) allowed(who policy) bool {
	if who.Owner == "" || who.Owner != j.Owner || who.Pair != j.Pair || who.Generation != j.Generation {
		return false
	}
	if j.direct() {
		return who.Chat == j.Msg.ChatID
	}
	if j.Msg.Guest != nil {
		return who.Visitors[j.Msg.ChatID]
	}
	_, enabled := who.Groups[j.Msg.ChatID]
	return enabled
}

type inboundLane struct {
	jobs    []*inboundJob // jobs[0] stays until it is finished
	running bool
}

type inboundQueue struct {
	admit  sync.Mutex // one arrival at a time, so lanes and stored sequences follow arrival order
	ledger sync.Mutex // one writer of inboundDoneKey at a time
	slots  chan struct{}
	wg     sync.WaitGroup

	mu     sync.Mutex
	run    context.Context
	seq    int64
	lanes  map[string]*inboundLane
	queued map[string]bool
	done   map[string]time.Time
	// unsure holds the ids whose store failed: the record may exist all the same, so the message delivered again
	// always takes the queue, which replaces and then removes it.
	unsure map[string]time.Time
}

func newInboundQueue() inboundQueue {
	return inboundQueue{
		slots: make(chan struct{}, maxInboundWorkers), lanes: map[string]*inboundLane{},
		queued: map[string]bool{}, done: map[string]time.Time{}, unsure: map[string]time.Time{},
	}
}

// bind ties deliveries to ctx. The function it returns waits for them to stop.
func (q *inboundQueue) bind(ctx context.Context) func() {
	set := func(ctx context.Context) {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.run = ctx
	}
	set(ctx)
	return func() {
		q.wg.Wait()
		set(nil)
	}
}

// acceptInbound takes responsibility for one admitted message. nil means the host has it, or it is stored and will be
// handed over; after an error the platform has to deliver it again.
func (s *Service) acceptInbound(ctx context.Context, job *inboundJob) error {
	q := &s.inbound
	q.admit.Lock()
	defer q.admit.Unlock()

	q.mu.Lock()
	now := s.cfg.now()
	pruneDone(q.done, now)
	pruneDone(q.unsure, now)
	_, done := q.done[job.id()]
	_, unsure := q.unsure[job.id()]
	known := q.queued[job.id()] || done && !unsure
	direct := !job.slow() && !unsure && q.lanes[job.lane()] == nil // the host's answer can be the ACK
	full := len(q.queued) >= maxInboundPending
	if !known && !full {
		q.seq++
		job.Seq, job.At = q.seq, now
	}
	q.mu.Unlock()
	switch {
	case known:
		return nil
	case direct:
		if err := s.receive(ctx, job.Msg, s.cfg.receiveTimeout); err != nil {
			return err
		}
		q.markDone(s.cfg.now(), job.id())
		return nil
	case full:
		return errInboundOverloaded
	}

	if s.cfg.records != nil {
		storeCtx, cancel := context.WithTimeout(ctx, s.cfg.receiveTimeout)
		defer cancel()
		if err := s.storeInbound(storeCtx, job); err != nil {
			q.mu.Lock()
			q.unsure[job.id()] = now
			q.mu.Unlock()
			return fmt.Errorf("store inbound message: %w", err)
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.unsure, job.id())
	q.push(job)
	s.startLane(ctx, job.lane())
	return nil
}

func (q *inboundQueue) markDone(at time.Time, ids ...string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, id := range ids {
		q.done[id] = at
	}
}

// push appends job to its lane. Whatever follows a waiting forward ends its wait, as its note or as proof that none is
// coming, so the forward at the head of a lane never blocks the note queued behind it.
func (q *inboundQueue) push(job *inboundJob) {
	lane := q.lanes[job.lane()]
	if lane == nil {
		lane = &inboundLane{}
		q.lanes[job.lane()] = lane
	}
	if n := len(lane.jobs); n > 0 {
		if last := lane.jobs[n-1]; last.Forward && !last.settled {
			last.settled = true
			if job.isNote() && job.Msg.ReplyTo == last.id() {
				last.note = job
			}
			if last.wake != nil {
				last.wake()
			}
		}
	}
	lane.jobs = append(lane.jobs, job)
	q.queued[job.id()] = true
}

// startLane starts the lane's runner unless it has one. The caller holds q.mu.
func (s *Service) startLane(ctx context.Context, key string) {
	q := &s.inbound
	lane := q.lanes[key]
	if lane == nil || lane.running {
		return
	}
	if q.run != nil {
		ctx = q.run // outlives the connection that brought the message
	}
	lane.running = true
	q.wg.Add(1)
	go func() {
		defer q.wg.Done()
		s.runLane(ctx, key, lane)
	}()
}

// runLane delivers the lane's messages in order until none is left or ctx ends. Messages left then stay queued.
func (s *Service) runLane(ctx context.Context, key string, lane *inboundLane) {
	q := &s.inbound
	for finished := 0; ; {
		q.mu.Lock()
		for _, job := range lane.jobs[:finished] {
			delete(q.queued, job.id())
		}
		lane.jobs = lane.jobs[finished:]
		if len(lane.jobs) == 0 || ctx.Err() != nil {
			lane.running = false
			if len(lane.jobs) == 0 {
				delete(q.lanes, key)
			}
			q.mu.Unlock()
			return
		}
		head := lane.jobs[0]
		q.mu.Unlock()
		finished = s.deliverInbound(ctx, head)
	}
}

// deliverInbound sees the head of a lane through and returns how many jobs that finished: two when a forward went in
// with its note, none when ctx ended first.
func (s *Service) deliverInbound(ctx context.Context, job *inboundJob) int {
	unit := []*inboundJob{job}
	if s.inboundDone(job.id()) { // the note before it carried this forward, or only its removal is left
		return s.finishInbound(ctx, unit)
	}
	if job.Forward && job.direct() && !s.awaitNote(ctx, job) {
		return 0
	}
	select {
	case s.inbound.slots <- struct{}{}:
		defer func() { <-s.inbound.slots }()
	case <-ctx.Done():
		return 0
	}

	msg, err := s.prepareInbound(ctx, job)
	if err != nil {
		return 0
	}
	if note := job.note; note != nil && !note.Bare && msg.Forward != "" {
		// Without a history the forward goes in on its own, saying so, and the note follows as an ordinary reply.
		note.history = msg.Forward
		unit = append(unit, note)
		if msg, err = s.prepareInbound(ctx, note); err != nil {
			return 0
		}
	}
	last, sent := unit[len(unit)-1], false
	if last.isNote() && msg.Forward == "" && msg.Quote == "" && !last.Bare {
		last.Bare = true
		if s.cfg.records != nil && !s.retryInbound(ctx, "store message", func() error { return s.storeInbound(ctx, last) }) {
			return 0
		}
	}
	if !isEmptyMessage(msg) && !s.retryInbound(ctx, "deliver message", func() error {
		who, err := s.cfg.identity(ctx, "")
		if err != nil {
			return err
		}
		if !last.allowed(who) {
			s.cfg.logf("lark bot: drop a waiting message: its pairing or chat is no longer allowed")
			return nil
		}
		err = s.receive(ctx, msg, max(s.cfg.receiveTimeout, queuedReceiveTimeout))
		var refusal *ext.Error
		if last.Msg.Guest != nil && errors.As(err, &refusal) && refusal.Code == guestIgnoredCode {
			return nil
		}
		sent = err == nil
		return err
	}) {
		return 0
	}
	if sent && msg.Forward != "" && last.isNote() && !last.Bare {
		// Only a note that went in with the history stands for its forward, also one still to come.
		return s.finishInbound(ctx, unit, last.Msg.ReplyTo)
	}
	return s.finishInbound(ctx, unit)
}

func (s *Service) inboundDone(id string) bool {
	s.inbound.mu.Lock()
	defer s.inbound.mu.Unlock()
	_, done := s.inbound.done[id]
	return done
}

// awaitNote waits until the forward's note, another message or the end of the window settles it.
func (s *Service) awaitNote(ctx context.Context, job *inboundJob) bool {
	q := &s.inbound
	q.mu.Lock()
	left := min(s.cfg.forwardNoteWait, job.At.Add(s.cfg.forwardNoteWait).Sub(s.cfg.now()))
	if !job.settled && left > 0 {
		waitCtx, wake := context.WithCancel(ctx)
		defer wake()
		job.wake = wake
		q.mu.Unlock()
		_ = s.cfg.wait(waitCtx, left)
		q.mu.Lock()
		job.wake = nil
	}
	defer q.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	job.settled = true
	return true
}

// prepareInbound fetches what the job names. Permanent failures become notes in the message; an error means ctx ended.
func (s *Service) prepareInbound(ctx context.Context, job *inboundJob) (wire.ChannelMessage, error) {
	msg, media := job.Msg, slices.Clone(job.Media)
	msg.Unsupported = slices.Clone(job.Msg.Unsupported)
	switch {
	case job.Forward:
		text, err := s.expandMergeForward(ctx, job.id(), nil)
		if err != nil {
			s.cfg.logf("lark bot: expand merge_forward: %v", err)
			msg.Unsupported = append(msg.Unsupported, s.message("unsupported_forward"))
		}
		msg.Forward = text
	case job.history != "":
		msg.Forward = job.history
		if job.MsgType == "text" {
			msg.Text = forwardNoteText(msg.Text)
		}
	case job.Quote:
		quoted, err := s.resolveQuote(ctx, job.Msg.ReplyTo, job.MsgType, &msg)
		if err != nil {
			return msg, err
		}
		media = append(media, quoted...)
	}
	if err := s.attachMedia(ctx, &msg, media); err != nil {
		return msg, err
	}
	msg.Unsupported = dedupeStrings(msg.Unsupported)
	return msg, ctx.Err()
}

// finishInbound records the unit, and the forward it carried, as done and removes the stored jobs in the same commit.
// The first attempt outlives ctx: a clean stop leaves nothing for the next run to repeat.
func (s *Service) finishInbound(ctx context.Context, unit []*inboundJob, carried ...string) int {
	ids, keys := slices.Clone(carried), []string{}
	for _, job := range unit {
		ids, keys = append(ids, job.id()), append(keys, job.keys()...)
	}
	s.inbound.markDone(s.cfg.now(), ids...)
	if s.cfg.records != nil && !s.retryInbound(ctx, "remove delivered message", func() error {
		storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.receiveTimeout)
		defer cancel()
		return s.removeInbound(storeCtx, keys)
	}) {
		return 0
	}
	return len(unit)
}

// retryInbound repeats op with a growing, capped wait until it succeeds (true) or ctx ends (false).
func (s *Service) retryInbound(ctx context.Context, what string, op func() error) bool {
	for delay := inboundRetryMin; ; delay = min(2*delay, inboundRetryMax) {
		err := op()
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		s.cfg.logf("lark bot: %s, will retry: %v", what, scrubError(err, ""))
		if s.cfg.wait(ctx, delay) != nil {
			return false
		}
	}
}

// keys are the job's records: the job itself, then its text when that is stored apart.
func (j *inboundJob) keys() []string {
	sum := sha256.Sum256([]byte(j.id()))
	keys := make([]string, j.TextParts+1)
	for i := range keys {
		keys[i] = fmt.Sprintf("%s%s/%d", inboundPrefix, hex.EncodeToString(sum[:]), i)
	}
	return keys
}

func (s *Service) storeInbound(ctx context.Context, job *inboundJob) error {
	stored := *job
	var text [][]byte
	if len(job.Msg.Text) > maxInlineText {
		text = slices.Collect(slices.Chunk([]byte(job.Msg.Text), inboundTextChunk))
		stored.Msg.Text = ""
	}
	job.TextParts, stored.TextParts = len(text), len(text)
	head, err := json.Marshal(&stored)
	if err != nil {
		return err
	}
	puts := make([]inboundRecord, 0, len(text)+1)
	for i, data := range append([][]byte{head}, text...) {
		puts = append(puts, inboundRecord{job.keys()[i], fmt.Sprintf("%s%016x/%d", inboundPrefix, job.Seq, i), data})
	}
	return s.rewriteRecords(ctx, puts, nil)
}

type inboundDoneEntry struct {
	ID string `json:"id"`
	At int64  `json:"at"`
}

func (s *Service) removeInbound(ctx context.Context, keys []string) error {
	q := &s.inbound
	q.ledger.Lock()
	defer q.ledger.Unlock()
	q.mu.Lock()
	pruneDone(q.done, s.cfg.now())
	entries := make([]inboundDoneEntry, 0, len(q.done))
	for id, at := range q.done {
		entries = append(entries, inboundDoneEntry{id, at.UnixMilli()})
	}
	q.mu.Unlock()
	slices.SortFunc(entries, func(a, b inboundDoneEntry) int {
		return cmp.Or(cmp.Compare(a.At, b.At), strings.Compare(a.ID, b.ID))
	})
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return s.rewriteRecords(ctx, []inboundRecord{{inboundDoneKey, inboundDoneKey, data}}, keys)
}

type inboundRecord struct {
	key, sort string
	data      []byte
}

// rewriteRecords puts and removes records in one commit under their current revisions. Reading those first lets an
// attempt whose outcome never arrived be made again.
func (s *Service) rewriteRecords(ctx context.Context, puts []inboundRecord, removes []string) error {
	keys := slices.Clone(removes)
	for _, put := range puts {
		keys = append(keys, put.key)
	}
	revisions := make(map[string]int64, len(keys))
	for len(keys) > 0 {
		res, err := s.cfg.records.RecordsGet(ctx, wire.RecordsGetParams{Collection: receiptCollection, Keys: keys})
		if err != nil {
			return err
		}
		if len(res.Results) == 0 || len(res.Results) > len(keys) {
			return errReceiptConflict
		}
		for _, lookup := range res.Results {
			if lookup.Found && lookup.Record != nil {
				if revisions[lookup.Key], err = strconv.ParseInt(lookup.Record.Revision, 10, 64); err != nil {
					return err
				}
			}
		}
		keys = keys[len(res.Results):] // a large answer covers only the first keys
	}
	var ops []wire.RecordOperation
	for _, key := range removes {
		if revisions[key] > 0 {
			ops = append(ops, ext.RecordRemove(receiptCollection, key, revisions[key]))
		}
	}
	for _, put := range puts {
		op, err := ext.RecordPut(receiptCollection, put.key, revisions[put.key], []byte(put.sort), put.data)
		if err != nil {
			return err
		}
		ops = append(ops, op)
	}
	req, err := s.cfg.records.StorageRequest(ctx)
	if err != nil {
		return err
	}
	_, err = s.cfg.records.RecordsCommit(ctx, ext.RecordBatch{RequestID: req.RequestID, Ops: ops})
	return err
}

// resumeInbound queues the stored messages again in their arrival order, before any new one can come, and starts the
// lanes. Forwards find their notes by the same rule as on arrival.
func (s *Service) resumeInbound(ctx context.Context) error {
	q := &s.inbound
	q.admit.Lock()
	defer q.admit.Unlock()
	var jobs []*inboundJob
	var done []inboundDoneEntry
	if s.cfg.records != nil {
		loadCtx, cancel := context.WithTimeout(ctx, s.cfg.resourceTimeout)
		defer cancel()
		var err error
		if done, err = s.loadInboundDone(loadCtx); err != nil {
			return err
		}
		if jobs, err = s.loadInbound(loadCtx); err != nil {
			return err
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, entry := range done {
		if _, known := q.done[entry.ID]; !known {
			q.done[entry.ID] = time.UnixMilli(entry.At)
		}
	}
	for _, job := range jobs {
		q.seq = max(q.seq, job.Seq)
		if !q.queued[job.id()] {
			q.push(job)
		}
	}
	for key := range q.lanes {
		s.startLane(ctx, key)
	}
	return nil
}

func (s *Service) loadInboundDone(ctx context.Context) (done []inboundDoneEntry, err error) {
	res, err := s.cfg.records.RecordsGet(ctx, wire.RecordsGetParams{Collection: receiptCollection, Keys: []string{inboundDoneKey}})
	if err != nil || len(res.Results) != 1 || res.Results[0].Record == nil {
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(res.Results[0].Record.DataB64)
	if err != nil {
		return nil, err
	}
	return done, json.Unmarshal(data, &done)
}

// loadInbound reads the stored jobs by sequence. It continues after the last sort key instead of using a cursor,
// which every other write to the shared collection would invalidate.
func (s *Service) loadInbound(ctx context.Context) ([]*inboundJob, error) {
	values, heads := map[string][]byte{}, []string{}
	for lower, more := []byte(inboundPrefix), true; more; {
		page, err := s.cfg.records.RecordsScan(ctx, wire.RecordsScanParams{
			Collection: receiptCollection, Order: "sort_asc", Limit: ext.RecordScanLimit,
			LowerB64: base64.StdEncoding.EncodeToString(lower), UpperB64: base64.StdEncoding.EncodeToString([]byte(inboundUpper)),
		})
		if err != nil {
			return nil, err
		}
		for _, record := range page.Records {
			if values[record.Key], err = base64.StdEncoding.DecodeString(record.DataB64); err != nil {
				return nil, err
			}
			if strings.HasSuffix(record.Key, "/0") {
				heads = append(heads, record.Key)
			}
			if lower, err = base64.StdEncoding.DecodeString(record.SortKeyB64); err != nil {
				return nil, err
			}
			lower = append(lower, 0)
		}
		more = page.HasMore && len(page.Records) > 0
	}
	var jobs []*inboundJob
	for _, key := range heads {
		job := &inboundJob{}
		if err := json.Unmarshal(values[key], job); err != nil || job.id() == "" {
			s.cfg.logf("lark bot: skip an unreadable waiting message")
			continue
		}
		if job.TextParts > 0 {
			var text bytes.Buffer
			for _, part := range job.keys()[1:] {
				text.Write(values[part])
			}
			job.Msg.Text = text.String()
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

// pruneDone forgets ids past their time, then the oldest beyond the bound.
func pruneDone(done map[string]time.Time, now time.Time) {
	for id, at := range done {
		if now.Sub(at) > inboundDoneTTL {
			delete(done, id)
		}
	}
	for len(done) > maxInboundDone {
		oldest := ""
		for id, at := range done {
			if oldest == "" || at.Before(done[oldest]) {
				oldest = id
			}
		}
		delete(done, oldest)
	}
}
