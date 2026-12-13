package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The knowledge base's periodic organizing (docs/assistant/knowledge.md "Daily tidying of topics (Labs)" and "Weekly
// tidying of topics (Labs)"): a Labs trial, off until the user turns it on. Its switches, the weekly pass's computer and
// its limits are one document in the settings table, kept here, in the knowledge component, as the selection is
// (kb_selection.go), so the assistant's root package takes no field for it. A missing document, or one that cannot be
// read, is off: organizing would rather not run than run when it was not asked for. The lane reads it through
// kbOrganizingNow (cached, refreshed after a PUT and every few minutes).
//
//	GET /api/v1/kb/organizing/settings   the document, limits filled in
//	PUT /api/v1/kb/organizing/settings   {"enabled": bool, "weekly"?: bool|null, "machine"?, "launcher"?, "model"?,
//	                                      "limits"?: {...}, "expected_enabled"?: bool, "expected_weekly"?: bool|null}
//
// Both are the user's: an extension or a read-only device is refused. enabled is the one switch (the Labs card's
// "organize the knowledge map regularly"): on, the daily pass runs, and the weekly pass with it unless weekly, its own
// switch, is false (absent or null: it follows enabled). machine and launcher are where the weekly pass runs (the Labs
// card fills them in with the assistant's computer and its first Claude terminal launcher, and the user can change
// them); the server fills in none: with either missing, the weekly pass skips its week and says why. model is the
// weekly session's model ("" is the launcher's own). A PUT that leaves out weekly, machine, launcher, model or limits
// keeps the saved ones; every field is omitempty, so a document an earlier version saved reads on as it is.

const (
	OrganizingKey = "kb.organizing"
	// organizingFresh is how long the cached document is used before it is read again (another process may write it).
	organizingFresh = 5 * time.Minute
	// organizingRetry is how long after a failed read the database is asked again (meanwhile organizing is off).
	organizingRetry = time.Minute
	organizingMost  = 1 << 12 // a PUT's body
	// organizingNameMost is the longest machine id, launcher name or model the document takes.
	organizingNameMost = 256

	// The daily pass's limits when the document sets none (docs/assistant/knowledge.md), and the most it may be asked.
	organizingDailyTopics    = 20
	organizingDailyCalls     = 16
	organizingDailyTopicsMax = 60
	organizingDailyCallsMax  = 48
)

// kbOrganizingDoc is the settings document as it is stored and served. A limit that is 0 or absent is the default.
type kbOrganizingDoc struct {
	Enabled bool `json:"enabled"`
	// Weekly is the weekly pass's own switch: nil follows Enabled; with Enabled off it is off whatever it says.
	Weekly   *bool               `json:"weekly,omitempty"`
	Machine  string              `json:"machine,omitempty"`  // the computer the weekly pass runs on
	Launcher string              `json:"launcher,omitempty"` // its Claude terminal launcher
	Model    string              `json:"model,omitempty"`    // the weekly session's model; "" is the launcher's
	Limits   *kbOrganizingLimits `json:"limits,omitempty"`
}

// kbOrganizingLimits are the most a pass does. The daily pass's: topics it works on in a day, and model calls it makes.
// The weekly pass's (organizingLimits says each one's default and most): the topics a round looks into, with and
// without a workflow; the agents its session may start; the list's entries in the first round and after, and its merge
// proposals; the input of one topic and of the main session, in KB, in the first round and after; its minutes.
type kbOrganizingLimits struct {
	DailyTopics        int `json:"daily_topics,omitempty"`
	DailyCalls         int `json:"daily_calls,omitempty"`
	WeeklyTopics       int `json:"weekly_topics,omitempty"`
	WeeklySerialTopics int `json:"weekly_serial_topics,omitempty"`
	WeeklyAgents       int `json:"weekly_agents,omitempty"`
	WeeklyFirstOps     int `json:"weekly_first_ops,omitempty"`
	WeeklyOps          int `json:"weekly_ops,omitempty"`
	WeeklyMerges       int `json:"weekly_merges,omitempty"`
	WeeklyFirstTopicKB int `json:"weekly_first_topic_kb,omitempty"`
	WeeklyTopicKB      int `json:"weekly_topic_kb,omitempty"`
	WeeklyFirstMainKB  int `json:"weekly_first_main_kb,omitempty"`
	WeeklyMainKB       int `json:"weekly_main_kb,omitempty"`
	WeeklyMinutes      int `json:"weekly_minutes,omitempty"`
}

// organizingLimit is one limit of the document: its key, its field, its default and the most it may be set to.
type organizingLimit struct {
	key       string
	field     func(*kbOrganizingLimits) *int
	def, most int
}

// organizingLimits are the document's limits. The weekly ones are the design's caps (docs/assistant/knowledge.md
// "Weekly tidying of topics (Labs)"): 20 topics (10 without a workflow), 12 agents, 200 entries in the first round
// and 60 after, 10 merge proposals, 48 KB for one topic and 40 KB for the main session in the first round, 9 KB and 30 KB
// after, 40 minutes.
var organizingLimits = []organizingLimit{
	{"daily_topics", func(l *kbOrganizingLimits) *int { return &l.DailyTopics }, organizingDailyTopics, organizingDailyTopicsMax},
	{"daily_calls", func(l *kbOrganizingLimits) *int { return &l.DailyCalls }, organizingDailyCalls, organizingDailyCallsMax},
	{"weekly_topics", func(l *kbOrganizingLimits) *int { return &l.WeeklyTopics }, 20, 40},
	{"weekly_serial_topics", func(l *kbOrganizingLimits) *int { return &l.WeeklySerialTopics }, 10, 40},
	{"weekly_agents", func(l *kbOrganizingLimits) *int { return &l.WeeklyAgents }, 12, 30},
	{"weekly_first_ops", func(l *kbOrganizingLimits) *int { return &l.WeeklyFirstOps }, 200, 400},
	{"weekly_ops", func(l *kbOrganizingLimits) *int { return &l.WeeklyOps }, 60, 400},
	{"weekly_merges", func(l *kbOrganizingLimits) *int { return &l.WeeklyMerges }, 10, 30},
	{"weekly_first_topic_kb", func(l *kbOrganizingLimits) *int { return &l.WeeklyFirstTopicKB }, 48, 256},
	{"weekly_topic_kb", func(l *kbOrganizingLimits) *int { return &l.WeeklyTopicKB }, 9, 256},
	{"weekly_first_main_kb", func(l *kbOrganizingLimits) *int { return &l.WeeklyFirstMainKB }, 40, 256},
	{"weekly_main_kb", func(l *kbOrganizingLimits) *int { return &l.WeeklyMainKB }, 30, 256},
	{"weekly_minutes", func(l *kbOrganizingLimits) *int { return &l.WeeklyMinutes }, 40, 120},
}

// limit is the limit of key in force: the document's, else the default.
func (d kbOrganizingDoc) limit(key string) int {
	for _, l := range organizingLimits {
		if l.key != key {
			continue
		}
		if d.Limits != nil {
			if v := *l.field(d.Limits); v > 0 {
				return v
			}
		}
		return l.def
	}
	panic("kb organizing: no limit " + key) // a key of this file's own, never the caller's
}

// topics and calls are the daily limits in force: the document's, else the defaults.
func (d kbOrganizingDoc) topics() int { return d.limit("daily_topics") }

func (d kbOrganizingDoc) calls() int { return d.limit("daily_calls") }

// weeklyOn: the weekly pass is switched on (the switch, and its own when it says).
func (d kbOrganizingDoc) weeklyOn() bool { return d.Enabled && (d.Weekly == nil || *d.Weekly) }

// organizeWeeklyLimits are a round's limits, as the settings said when it began (kbOrganizingDoc.weeklyLimits).
type organizeWeeklyLimits struct {
	Topics       int `json:"topics"`
	SerialTopics int `json:"serial_topics"`
	Agents       int `json:"agents"`
	Ops          int `json:"ops"`
	Merges       int `json:"merges"`
	TopicBytes   int `json:"topic_bytes"`
	MainBytes    int `json:"main_bytes"`
	Minutes      int `json:"minutes"`
}

// weeklyLimits are the weekly limits in force, the first round's where they differ.
func (d kbOrganizingDoc) weeklyLimits(first bool) organizeWeeklyLimits {
	l := organizeWeeklyLimits{Topics: d.limit("weekly_topics"), SerialTopics: d.limit("weekly_serial_topics"),
		Agents: d.limit("weekly_agents"), Merges: d.limit("weekly_merges"), Minutes: d.limit("weekly_minutes")}
	l.SerialTopics = min(l.SerialTopics, l.Topics)
	if first {
		l.Ops, l.TopicBytes, l.MainBytes = d.limit("weekly_first_ops"), d.limit("weekly_first_topic_kb")<<10, d.limit("weekly_first_main_kb")<<10
	} else {
		l.Ops, l.TopicBytes, l.MainBytes = d.limit("weekly_ops"), d.limit("weekly_topic_kb")<<10, d.limit("weekly_main_kb")<<10
	}
	return l
}

// filled is the document with its limits written out, as GET serves it.
func (d kbOrganizingDoc) filled() kbOrganizingDoc {
	l := kbOrganizingLimits{}
	for _, lim := range organizingLimits {
		*lim.field(&l) = d.limit(lim.key)
	}
	d.Limits = &l
	return d
}

// validate refuses a limit out of range (0 is the default, anything else is 1 up to the most), and a machine,
// launcher or model that cannot be one.
func (d kbOrganizingDoc) validate() error {
	if d.Limits != nil {
		for _, l := range organizingLimits {
			if v := *l.field(d.Limits); v < 0 || v > l.most {
				return fmt.Errorf("limits.%s is 1 to %d (0 for the default %d)", l.key, l.most, l.def)
			}
		}
	}
	for name, v := range map[string]string{"machine": d.Machine, "launcher": d.Launcher, "model": d.Model} {
		if len(v) > organizingNameMost || strings.TrimSpace(v) != v || strings.ContainsFunc(v, unicode.IsControl) {
			return fmt.Errorf("%s is at most %d characters, with no spaces around it", name, organizingNameMost)
		}
	}
	if d.Model != "" && !proto.ValidModelID(d.Model) {
		return fmt.Errorf("model %q is not a model id", d.Model)
	}
	return nil
}

// kbOrganizingState is the document's part of the component, and what the weekly pass's routes and its lane say to
// each other: asked is when the user asked for a round now (POST /api/v1/kb/organizing/run; unix nanoseconds, 0: none),
// until the lane takes it; manual and busy are what the lane last said: the user's local day of the last manual
// round, and that a round is in progress.
type kbOrganizingState struct {
	mu       sync.Mutex // reading the database, and every change
	cur      atomic.Pointer[organizingCached]
	failedAt atomic.Int64 // unix nanoseconds of the last failed read

	asked  atomic.Int64
	manual atomic.Pointer[string]
	busy   atomic.Bool
	// clock is the routes' clock, the lane's in a test (kbOrganizeRuns.clock); nil is time.Now. Set before any route runs.
	clock func() time.Time
}

type organizingCached struct {
	doc kbOrganizingDoc // never changed once here: a change puts a new one in
	at  time.Time
}

var (
	errKBOrganizingNoDB     = i18n.Err("assistant-kb_organizing.no_db")
	errKBOrganizingConflict = errors.New("organizing settings changed since they were read")
	errKBOrganizingInvalid  = errors.New("organizing settings are not valid")
)

// organizingDoc is the document in force: the cached one while fresh, else read from the settings table (off when it
// was never saved). An error when it cannot be read.
func (c *Component) organizingDoc(ctx context.Context) (kbOrganizingDoc, error) {
	k := &c.kb.organizing
	if cur := k.cur.Load(); cur != nil && time.Since(cur.at) < organizingFresh {
		return cur.doc, nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if cur := k.cur.Load(); cur != nil && time.Since(cur.at) < organizingFresh {
		return cur.doc, nil
	}
	doc, err := c.organizingRead(ctx)
	if err != nil {
		return kbOrganizingDoc{}, err
	}
	k.cur.Store(&organizingCached{doc: doc, at: time.Now()})
	return doc, nil
}

// organizingRead reads the stored document (k.mu held).
func (c *Component) organizingRead(ctx context.Context) (kbOrganizingDoc, error) {
	st := c.host.Store()
	if st == nil {
		return kbOrganizingDoc{}, errKBOrganizingNoDB
	}
	var raw json.RawMessage
	found, err := st.Setting(ctx, OrganizingKey, &raw)
	if err != nil {
		return kbOrganizingDoc{}, err
	}
	var doc kbOrganizingDoc
	if !found || len(raw) == 0 || string(raw) == "null" {
		return doc, nil
	}
	if err := json.Unmarshal(raw, &doc); err != nil { // a document this version cannot read counts as none: off
		return kbOrganizingDoc{}, err
	}
	return doc, doc.validate()
}

// kbOrganizingNow is what the lane goes by: the document in force, or the off one when it cannot be read (asked again a
// minute later): organizing would rather not run than run on a document it could not read.
func (c *Component) kbOrganizingNow() kbOrganizingDoc {
	k := &c.kb.organizing
	if cur := k.cur.Load(); cur != nil && time.Since(cur.at) < organizingFresh {
		return cur.doc
	}
	if at := k.failedAt.Load(); at != 0 && time.Since(time.Unix(0, at)) < organizingRetry {
		return kbOrganizingDoc{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	doc, err := c.organizingDoc(ctx)
	if err != nil {
		k.failedAt.Store(time.Now().UnixNano())
		c.host.Logf("kb: the organizing settings do not read, organizing stays off meanwhile: %v", err)
		return kbOrganizingDoc{}
	}
	k.failedAt.Store(0)
	return doc
}

// putOrganizing stores the document and puts it in force. expected, when it is not nil, is what enabled was when the
// caller read it: another value is errKBOrganizingConflict, and nothing is written.
func (c *Component) putOrganizing(ctx context.Context, doc kbOrganizingDoc, expected *bool) (kbOrganizingDoc, error) {
	return c.putOrganizingEdit(ctx, func(kbOrganizingDoc) kbOrganizingDoc { return doc }, organizingExpect{enabled: expected})
}

// organizingExpect is what a PUT says the switches were when it read them. enabled nil checks nothing; weekly is
// checked when weeklySet, and then weekly nil means it followed enabled (unlike false, which is off).
type organizingExpect struct {
	enabled   *bool
	weeklySet bool
	weekly    *bool
}

// putOrganizingEdit stores edit of the stored document (a document that cannot be read is edited as none, unless
// expect checks it) and puts it in force, all under the document's lock. A document edit makes invalid is
// errKBOrganizingInvalid; one whose switches are not what expect says is errKBOrganizingConflict; nothing is written.
func (c *Component) putOrganizingEdit(ctx context.Context, edit func(cur kbOrganizingDoc) kbOrganizingDoc, expect organizingExpect) (kbOrganizingDoc, error) {
	k := &c.kb.organizing
	k.mu.Lock()
	defer k.mu.Unlock()
	cur, err := c.organizingRead(ctx)
	if err != nil {
		if expect.enabled != nil || expect.weeklySet {
			return kbOrganizingDoc{}, err
		}
		cur = kbOrganizingDoc{}
	}
	doc := edit(cur)
	if err := doc.validate(); err != nil {
		return kbOrganizingDoc{}, fmt.Errorf("%w: %v", errKBOrganizingInvalid, err)
	}
	if expect.enabled != nil && cur.Enabled != *expect.enabled {
		return kbOrganizingDoc{}, errKBOrganizingConflict
	}
	if expect.weeklySet && !organizingSameSwitch(expect.weekly, cur.Weekly) {
		return kbOrganizingDoc{}, errKBOrganizingConflict
	}
	st := c.host.Store()
	if st == nil {
		return kbOrganizingDoc{}, errKBOrganizingNoDB
	}
	if err := st.PutSetting(ctx, OrganizingKey, doc); err != nil {
		return kbOrganizingDoc{}, err
	}
	k.cur.Store(&organizingCached{doc: doc, at: time.Now()})
	k.failedAt.Store(0)
	return doc, nil
}

// organizingSameSwitch: a and b say the same of a switch that may be unset (nil, which is not false).
func organizingSameSwitch(a, b *bool) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// organizingBool reads a switch a PUT may send as true, false or null: sent says it was there at all; v nil is null.
func organizingBool(raw json.RawMessage) (v *bool, sent bool, err error) {
	if raw == nil {
		return nil, false, nil
	}
	if string(bytes.TrimSpace(raw)) == "null" {
		return nil, true, nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, true, err
	}
	return &b, true, nil
}

// ---- the routes ----

func (c *Component) kbOrganizingRoutes() {
	c.route("GET /api/v1/kb/organizing/settings", c.getKBOrganizing)
	c.route("PUT /api/v1/kb/organizing/settings", c.putKBOrganizingRoute)
	c.kbOrganizeWeeklyRoutes() // the weekly pass's: where it stands, and a round now (kb_organize_weekly.go)
}

func (c *Component) getKBOrganizing(w http.ResponseWriter, r *http.Request) {
	if !c.full(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-kb_organizing.forbidden"))
		return
	}
	doc, err := c.organizingDoc(r.Context())
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, doc.filled())
}

func (c *Component) putKBOrganizingRoute(w http.ResponseWriter, r *http.Request) {
	if !c.full(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-kb_organizing.forbidden"))
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, organizingMost))
	if err != nil {
		c.bodyError(w, err, i18n.Err("assistant-kb_organizing.invalid", i18n.Args{"detail": err.Error()}))
		return
	}
	var body struct {
		Enabled         *bool               `json:"enabled"`
		Weekly          json.RawMessage     `json:"weekly"`
		Machine         *string             `json:"machine"`
		Launcher        *string             `json:"launcher"`
		Model           *string             `json:"model"`
		Limits          *kbOrganizingLimits `json:"limits"`
		ExpectedEnabled *bool               `json:"expected_enabled"`
		ExpectedWeekly  json.RawMessage     `json:"expected_weekly"`
	}
	invalid := func(detail string) {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-kb_organizing.invalid", i18n.Args{"detail": detail}))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Enabled == nil {
		detail := "enabled is required"
		if err != nil {
			detail = err.Error()
		}
		invalid(detail)
		return
	}
	weekly, weeklySent, err := organizingBool(body.Weekly)
	if err != nil {
		invalid("weekly is true, false or null")
		return
	}
	wasWeekly, wasSent, err := organizingBool(body.ExpectedWeekly)
	if err != nil {
		invalid("expected_weekly is true, false or null")
		return
	}
	// What is not sent stays as it is: the limits, the weekly switch, the computer, the launcher and the model.
	edit := func(cur kbOrganizingDoc) kbOrganizingDoc {
		doc := cur
		doc.Enabled = *body.Enabled
		if weeklySent {
			doc.Weekly = weekly
		}
		for _, f := range []struct {
			sent *string
			to   *string
		}{{body.Machine, &doc.Machine}, {body.Launcher, &doc.Launcher}, {body.Model, &doc.Model}} {
			if f.sent != nil {
				*f.to = *f.sent
			}
		}
		if body.Limits != nil {
			doc.Limits = body.Limits
		}
		return doc
	}
	saved, err := c.putOrganizingEdit(r.Context(), edit, organizingExpect{enabled: body.ExpectedEnabled, weeklySet: wasSent, weekly: wasWeekly})
	switch {
	case errors.Is(err, errKBOrganizingConflict):
		apierr.Write(w, http.StatusConflict, i18n.Err("assistant-kb_organizing.conflict"))
	case errors.Is(err, errKBOrganizingInvalid):
		invalid(strings.TrimPrefix(err.Error(), errKBOrganizingInvalid.Error()+": "))
	case err != nil:
		apierr.Write(w, http.StatusServiceUnavailable, err)
	default:
		apierr.WriteJSON(w, saved.filled())
	}
}
