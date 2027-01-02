package lists

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/inboxdelta"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/i18n"
)

// listAnswer is one manager's answer to a list request.
type listAnswer struct {
	id     string
	status int
	header http.Header
	body   []byte
	// localize: a 2xx inbox list as its manager gave it, localized as it is merged (inbox_forms.go); nil when the body
	// is as the app reads it.
	localize *inboxLocalize
	// scanned: the merge's scan of body, shared with the to-do owner and Inbox metadata readers.
	scanned *scannedAnswer
}

func (a listAnswer) ok() bool { return a.status >= 200 && a.status < 300 }

// Buffer keeps what a handler writes (a manager's answer to a list request).
type Buffer struct {
	header          http.Header
	status          int
	body            bytes.Buffer
	localize        *inboxLocalize // what its listAnswer gets (ForwardInbox)
	busDecodeFailed bool
}

func NewBuffer() *Buffer { return &Buffer{header: http.Header{}} }

func (b *Buffer) Header() http.Header { return b.header }
func (b *Buffer) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}
func (b *Buffer) Flush() {} // a relayed answer flushes as it streams; this one is written whole

func (b *Buffer) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *Buffer) listAnswer(id string) listAnswer {
	return listAnswer{id: id, status: cmp.Or(b.status, http.StatusOK), header: b.header, body: b.body.Bytes(), localize: b.localize}
}

// writeBusDecodeFailure sends a malformed bus reply's 502 before it can be skipped as an unavailable manager.
func (b *Buffer) writeBusDecodeFailure(w http.ResponseWriter) bool {
	if !b.busDecodeFailed {
		return false
	}
	copyHeader(w.Header(), b.header)
	w.WriteHeader(b.status)
	_, _ = w.Write(b.body.Bytes())
	return true
}

// Managers are the managers a merged list asks: the default first, then the others connected now, by id.
func (h Reader) Managers(ctx context.Context) []string {
	def := h.host.DefaultOwner(ctx)
	out := []string{def}
	var rest []string
	for _, id := range h.host.Connected() {
		if id != def {
			rest = append(rest, id)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// ConnectedManagers returns connected managers in lookup order without blocking on DefaultOwner:
// at most one connected manager needs no preference read, and multiple connected managers prefer
// preferred() (falling back to assistantwire.AssistantID) ahead of the remaining sorted IDs.
func (h Reader) ConnectedManagers(preferred func() string) []string {
	connected := h.host.Connected()
	if len(connected) <= 1 {
		return connected
	}
	def := ""
	if preferred != nil {
		def = preferred()
	}
	def = cmp.Or(def, assistantwire.AssistantID)
	var out, rest []string
	for _, id := range connected {
		if id == def {
			out = append(out, id)
		} else {
			rest = append(rest, id)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// RetainedManagers also asks installed offline managers, so relayTo can serve their retained GET answers.
// Identities, never cache keys, decide who still belongs to the roster (kept a moment, busIdentities). An
// unreadable roster fails closed.
func (h Reader) RetainedManagers(ctx context.Context) ([]string, error) {
	present := map[string]bool{}
	installed, err := h.host.Installed(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range installed {
		present[id] = true
	}
	for _, id := range h.host.Connected() {
		present[id] = true
	}
	def, err := h.host.DefaultOwnerOrErr(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for id := range present {
		if id != def {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	if present[def] { // a removed external default must not reappear from its retained answer
		out = append([]string{def}, out...)
	}
	return out, nil
}

// Participants are the managers a merged request asks (Merge) and the body each is asked with: the one the request is
// for (one it names, an extension's: its own, Selector.Implied), else every manager (Managers; for a kept route also
// the installed offline ones, RetainedManagers). False when it answered.
func (h Reader) Participants(w http.ResponseWriter, r *http.Request) ([]string, []byte, bool) {
	ids := []string{}
	named, err := h.selector.Implied(r)
	if err != nil {
		apierr.WriteCode(w, http.StatusForbidden, "other_manager", err)
		return nil, nil, false
	}
	if named != "" {
		id, ok := h.host.RequestOwner(w, r)
		if !ok {
			return nil, nil, false
		}
		ids = append(ids, id)
	} else if r.Method == http.MethodGet && slices.Contains(extwire.KeptRoutes, r.URL.Path) {
		ids, err = h.RetainedManagers(r.Context())
		if err != nil {
			if errors.Is(r.Context().Err(), context.Canceled) {
				w.WriteHeader(499)
				return nil, nil, false
			}
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return nil, nil, false
		}
	} else {
		ids = h.Managers(r.Context())
	}
	if len(ids) == 0 {
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, i18n.Err("hub-assistant_link.offline"))
		return nil, nil, false
	}
	body, err := h.host.ReadBody(w, r)
	if err != nil {
		return nil, nil, false
	}
	return ids, body, true
}

// Merge answers a list request: a request for a manager (one it names, an extension's: its own, Selector.Implied) gets
// that manager's answer, else every manager is asked (ask, one after the other: the managers are few) and the lists under key merged, the default's first. Every
// item is stamped with its manager. A manager that does not answer is left out; when none does, the default's
// answer is given as it is. A paginated to-dos read is one manager's (pagedTodoList): its cursor cannot name rows of
// another manager's list.
func (h Reader) Merge(w http.ResponseWriter, r *http.Request, key string, ask func(w http.ResponseWriter, r *http.Request, id string)) {
	var todoGeneration uint64
	if key == "todos" {
		if query := r.URL.Query(); query.Has("limit") || query.Has("cursor") {
			h.pagedTodoList(w, r, key, ask)
			return
		}
		if r.Method == http.MethodGet {
			todoGeneration = h.state.todoAnswers.generation()
		}
	}
	ids, body, ok := h.Participants(w, r)
	if !ok {
		return
	}
	var todoShape todoAnswerShape
	if key == "todos" && r.Method == http.MethodGet && len(body) == 0 {
		todoShape = h.todoAnswerShape(r)
	}
	var answers []listAnswer
	for _, id := range ids {
		asked := WithBody(r, body)
		var ans listAnswer
		if key == "todos" {
			ans, ok = h.askTodoList(w, asked, id, todoShape, todoGeneration, ask)
			if !ok {
				return
			}
			if ans.ok() {
				h.state.noteTodoOwners(&ans)
			}
		} else {
			bw := NewBuffer()
			ask(bw, asked, id)
			if bw.writeBusDecodeFailure(w) {
				return
			}
			ans = bw.listAnswer(id)
		}
		answers = append(answers, ans)
	}
	if key == "todos" {
		if slices.Contains(r.URL.Query()["fields"], assistantwire.TodoFieldsNotes) && writeUnsupportedTodoNotes(w, answers) {
			return
		}
		writeTaggedList(w, r, key, answers, todoListSums(answers)) // the counts added up (todo_view.go)
		return
	}
	if key == "web_shells" {
		writeMergedWebShells(w, answers)
		return
	}
	if key == "source_options" {
		sourceOK, sourceBodies := sourceAnswerBodies(answers)
		inboxdelta.WriteSourceOptions(w, sourceOK, sourceBodies, func() {
			writeMerged(w, "source_options", answers)
		})
		return
	}
	writeMerged(w, key, answers)
}

// writeTaggedList is writeMerged with a validator, for the to-dos (#9590): the merged list is the same bytes while
// nothing it lists changed, and most "todos" events change nothing it lists (a mark, a done to-do's note), yet each
// had every app read the whole list again (about 200 KB on a busy hub). A 200 carries ETag W/"t1-<the first 128 bits
// of the SHA-256 of its bytes>"; a request whose If-None-Match names it gets 304 with the 200's headers and no body.
// set are top-level members written instead of the default's (writeMergedSet), so the tag covers them too.
func writeTaggedList(w http.ResponseWriter, r *http.Request, key string, answers []listAnswer, set map[string]json.RawMessage) {
	writeSeq, hasWriteSeq := todoWriteSeqOfAnswers(answers)
	if hasWriteSeq && key == "todos" {
		if set == nil {
			set = map[string]json.RawMessage{}
		}
		// The merged body is rebuilt from the managers, so carry the same high-water mark for clients that read it there.
		set["todo_write_seq"] = json.RawMessage(strconv.FormatUint(writeSeq, 10))
	}
	out := NewBuffer()
	writeMergedSet(out, key, answers, set)
	status := cmp.Or(out.status, http.StatusOK)
	hd := w.Header()
	for k, v := range out.header {
		hd[k] = slices.Clone(v)
	}
	if status == http.StatusOK {
		if key == "todos" {
			hd.Del(assistantwire.TodoRevisionHeader) // the base answer's manager token is not a hub-wide one
			if revision, complete := todoRevisionOfAnswers(answers); complete {
				hd.Set(assistantwire.TodoRevisionHeader, revision)
			}
			if hasWriteSeq {
				hd.Set(assistantwire.TodoWriteSeqHeader, strconv.FormatUint(writeSeq, 10))
			}
		}
		sum := sha256.Sum256(out.body.Bytes())
		tag := `W/"t1-` + hex.EncodeToString(sum[:16]) + `"`
		hd.Set("ETag", tag)
		if inm := r.Header.Values("If-None-Match"); len(inm) > 0 && TagMatches(inm, tag) {
			hd.Del("Content-Length")
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(out.body.Bytes())
}

// noteTodoOwners notes a's manager as the owner of each todo in a, a 2xx answer to a todos list. It reads the ids from
// the scan the merge then writes a from, where that scan alone says what decodedTodoIDs reads, else by decoding.
func (h *State) noteTodoOwners(a *listAnswer) {
	if ids, ok := scannedTodoIDs(a.rawScan("todos")); ok {
		for _, id := range ids {
			if len(id) > 0 {
				h.NoteTodoOwner(string(id), a.id)
			}
		}
		return
	}
	for _, id := range decodedTodoIDs(a.body) {
		if id != "" {
			h.NoteTodoOwner(id, a.id)
		}
	}
}

// decodedTodoIDs are the ids of a todos list's items as encoding/json reads them, "" for an item without one; none
// when the body does not decode.
func decodedTodoIDs(body []byte) []string {
	var t struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if json.Unmarshal(body, &t) != nil {
		return nil
	}
	ids := make([]string, len(t.Todos))
	for i, td := range t.Todos {
		ids[i] = td.ID
	}
	return ids
}

// Page answers a request on one of pagedLists: the one manager's answer (the one it names, an extension's own,
// else the default), each item under key stamped with it; the rest of the answer (the cursor) as it is.
func (h Reader) Page(w http.ResponseWriter, r *http.Request, key string, ask func(w http.ResponseWriter, r *http.Request, id string)) {
	id, ok := h.host.RequestOwner(w, r)
	if !ok {
		return
	}
	bw := NewBuffer()
	ask(bw, r, id)
	writeMerged(w, key, []listAnswer{bw.listAnswer(id)})
}

// pagedTodoList answers a paginated to-dos read from one manager. A cursor belongs to one manager's list, so merging
// pages would silently drop the other managers' rows. The request names its manager (X-Persona-Manager or ?manager=),
// an extension's token implies its own, and a hub whose roster holds exactly one manager (connected, or installed with
// a kept answer) answers from it; otherwise the read is refused rather than answered from part of the list.
func (h Reader) pagedTodoList(w http.ResponseWriter, r *http.Request, key string, ask func(http.ResponseWriter, *http.Request, string)) {
	named, err := h.selector.Implied(r)
	if err != nil {
		apierr.WriteCode(w, http.StatusForbidden, "other_manager", err)
		return
	}
	r = r.Clone(r.Context())
	r.Header.Del("If-None-Match") // the client's validator is for the hub's unpaged list
	if named == "" {
		ids, err := h.RetainedManagers(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if len(ids) == 0 {
			apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, i18n.Err("hub-assistant_link.offline"))
			return
		}
		if len(ids) > 1 {
			apierr.WriteCode(w, http.StatusBadRequest, "todos_pagination_manager_required",
				errors.New("a paginated to-do list is one manager's: name it with X-Persona-Manager or the manager query parameter"))
			return
		}
		r.Header.Set(assistantwire.ManagerHeader, ids[0])
	}
	id, ok := h.host.RequestOwner(w, r)
	if !ok {
		return
	}
	bw := NewBuffer()
	ask(bw, r, id)
	ans := bw.listAnswer(id)
	if ans.ok() {
		// Older managers ignore limit and cursor and answer the complete list. Even a final page
		// from a pagination-aware manager explicitly includes has_more=false.
		var page struct {
			HasMore *bool `json:"has_more"`
		}
		if json.Unmarshal(ans.body, &page) != nil || page.HasMore == nil {
			apierr.WriteCode(w, http.StatusNotImplemented, "todos_pagination_unsupported", i18n.Err("hub-assistant_link.todos_pagination_unsupported"))
			return
		}
		h.state.noteTodoOwners(&ans) // a page teaches the hub its rows' manager as a complete list does
	}
	writeMerged(w, key, []listAnswer{ans})
}

// writeMerged writes answers merged (see Merge): the top level of the first answer that is a JSON object (the
// default's, unless it failed), its list under key holding every such answer's items stamped with their manager, keys
// sorted, as encoding/json writes a map. An inbox answer its relay left to be localized here (listAnswer.localize)
// reads as InboxJSON on its whole body would have made it. Nobody answered that way: the default's answer as it is.
//
// Its bytes are those of decoding each answer and encoding it again (writeDecoded), written from one scan of each
// (mergeScanned, merged_scan.go): 400 inbox items took 13 ms and 6.9 MB that way, about 3.5 ms and 0.5 MB this way.
func writeMerged(w http.ResponseWriter, key string, answers []listAnswer) {
	writeMergedSet(w, key, answers, inboxStoredSourceMerge(key, answers))
}

// writeMergedSet is writeMerged with the top-level members of set (a JSON value by key, never key itself) written
// instead of the default's, or beside them when it has none: what the hub adds up over the managers (the to-dos'
// counts). Nobody answered: the default's answer as it is, without them.
func writeMergedSet(w http.ResponseWriter, key string, answers []listAnswer, set map[string]json.RawMessage) {
	if base, out := mergeScanned(key, answers, set, nil); base != nil {
		copyHeader(w.Header(), base.header)
		w.Header().Del("Content-Length")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(base.status)
		_, _ = w.Write(out)
		return
	}
	writeDecoded(w, key, answers, set)
}

// mergeScanned builds the reply without committing headers. A nil base asks for
// the decoded fallback. finish, when present, edits only the localized metadata.
func mergeScanned(key string, answers []listAnswer, set map[string]json.RawMessage, finish func([]jsonMember) []jsonMember) (*listAnswer, []byte) {
	type part struct {
		id    string
		items []scannedItem
	}
	var base *listAnswer
	var top []jsonMember
	var parts []part
	size := 0
	for i := range answers {
		a := &answers[i]
		if !a.ok() {
			continue
		}
		s, use := a.scan(key)
		switch use {
		case scanSkip:
			continue
		case scanDecode:
			return nil, nil
		}
		if base == nil {
			base, top = a, withMembers(s.members, set)
			if finish != nil {
				if top = finish(top); top == nil {
					return nil, nil
				}
			}
			for _, m := range top {
				size += len(m.key) + len(m.val) + len(`"":,`)
			}
		}
		parts = append(parts, part{a.id, s.items})
		for _, it := range s.items {
			size += len(it.raw) + len(`{"manager":"",},`) + len(a.id)
		}
	}
	if base == nil {
		return nil, nil
	}
	out := make([]byte, 0, size+len(key)+8)
	out = append(out, '{')
	listAt, _ := slices.BinarySearchFunc(top, key, func(m jsonMember, key string) int { return cmp.Compare(string(m.key), key) })
	for j := 0; j <= len(top); j++ {
		if j == listAt {
			if len(out) > 1 {
				out = append(out, ',')
			}
			out = append(out, '"')
			out = append(out, key...)
			out = append(out, `":[`...)
			first := true
			for _, p := range parts {
				var quoted [64]byte
				idJSON := sessioncache.AppendJSONID(quoted[:0], p.id)
				for _, it := range p.items {
					if !first {
						out = append(out, ',')
					}
					first = false
					var ok bool
					if out, ok = appendStamped(out, it, p.id, idJSON); !ok {
						return nil, nil
					}
				}
			}
			out = append(out, ']')
		}
		if j == len(top) {
			break
		}
		if len(out) > 1 {
			out = append(out, ',')
		}
		m := top[j]
		out = append(out, '"')
		out = append(out, m.key...)
		out = append(out, '"', ':')
		if m.asIs {
			out = append(out, m.val...)
			continue
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if enc.Encode(json.RawMessage(m.val)) != nil {
			return nil, nil
		}
		out = append(out, bytes.TrimSuffix(b.Bytes(), []byte{'\n'})...)
	}
	out = append(out, '}', '\n')
	return base, out
}

// withMembers is members (sorted by key, as an answerScan has them) with set's written instead of the ones of the same
// key, or in their place by key; members itself when set is empty, else a copy. A member of set is encoded as
// encoding/json writes a RawMessage, as writeDecoded writes it.
func withMembers(members []jsonMember, set map[string]json.RawMessage) []jsonMember {
	if len(set) == 0 {
		return members
	}
	out := slices.Clone(members)
	for k, v := range set {
		m := jsonMember{key: []byte(k), val: v}
		i, found := slices.BinarySearchFunc(out, m.key, func(x jsonMember, key []byte) int { return bytes.Compare(x.key, key) })
		if found {
			out[i] = m
		} else {
			out = slices.Insert(out, i, m)
		}
	}
	return out
}

// appendStamped appends item with "manager": id as json.Marshal writes stampManager's item in a list.
func appendStamped(out []byte, it scannedItem, id string, idJSON []byte) ([]byte, bool) {
	switch it.shape {
	case itemAsIs:
		return append(out, it.raw...), true
	case itemStamp:
		out = append(out, `{"manager":`...)
		out = append(out, idJSON...)
		if it.raw[1] == '}' {
			return append(out, '}'), true
		}
		out = append(out, ',')
		return append(out, it.raw[1:]...), true
	}
	b, err := json.Marshal(json.RawMessage(stampManager(it.raw, id)))
	return append(out, b...), err == nil
}

// writeDecoded is writeMergedSet by decoding each answer and encoding the merge again. A body that is not a JSON object
// (null included) is no answer.
func writeDecoded(w http.ResponseWriter, key string, answers []listAnswer, set map[string]json.RawMessage) {
	var base *listAnswer
	var items []json.RawMessage
	var top map[string]json.RawMessage
	for i := range answers {
		a := &answers[i]
		if !a.ok() {
			continue
		}
		a.localizeWhole()
		var t map[string]json.RawMessage
		if json.Unmarshal(a.body, &t) != nil || t == nil {
			continue
		}
		raw, has := t[key]
		var list []json.RawMessage
		if has && json.Unmarshal(raw, &list) != nil {
			continue
		}
		for _, it := range list {
			items = append(items, stampManager(it, a.id))
		}
		if base == nil {
			base, top = a, t
		}
	}
	if base == nil { // nobody answered: the default's answer as it is
		a := answers[0]
		copyHeader(w.Header(), a.header)
		w.WriteHeader(a.status)
		_, _ = w.Write(a.body)
		return
	}
	if items == nil {
		items = []json.RawMessage{}
	}
	list, _ := json.Marshal(items)
	top[key] = list
	for k, v := range set {
		top[k] = v
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(top)
	copyHeader(w.Header(), base.header)
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(base.status)
	_, _ = w.Write(buf.Bytes())
}

func copyHeader(dst, src http.Header) {
	for k, v := range src {
		dst[k] = v
	}
}

// stampManager is item (a JSON object) with "manager": id; anything else as it is.
func stampManager(item json.RawMessage, id string) json.RawMessage {
	t := bytes.TrimSpace(item)
	if len(t) < 2 || t[0] != '{' {
		return item
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(t, &fields) != nil {
		return item
	}
	idJSON, _ := json.Marshal(id)
	if _, has := fields[assistantwire.ManagerQuery]; has {
		fields[assistantwire.ManagerQuery] = idJSON
		out, _ := json.Marshal(fields)
		return out
	}
	var b bytes.Buffer
	b.WriteString(`{"manager":`)
	b.Write(idJSON)
	if len(fields) > 0 {
		b.WriteByte(',')
		b.Write(bytes.TrimSpace(t[1:]))
	} else {
		b.WriteByte('}')
	}
	return b.Bytes()
}

// WithBody is r with body to read again.
func WithBody(r *http.Request, body []byte) *http.Request {
	r2 := r.Clone(r.Context())
	if body == nil {
		r2.Body = http.NoBody
	} else {
		r2.Body = readCloser{bytes.NewReader(body)}
	}
	return r2
}

type readCloser struct{ *bytes.Reader }

func (readCloser) Close() error { return nil }

// Reply is the buffered manager response for a relay that must inspect it.
func (b *Buffer) Reply() assistantwire.HTTPResponse {
	return assistantwire.HTTPResponse{Status: cmp.Or(b.status, http.StatusOK), Header: b.header, Body: b.body.Bytes()}
}

// DecodeFailed prevents a malformed bus response from being treated as an offline manager.
func (b *Buffer) DecodeFailed() { b.busDecodeFailed = true }
