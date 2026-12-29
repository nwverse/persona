package cardledger

// Property and differential state-machine tests for the card ledger (Refs #40625).
//
// The suite drives the real Ledger against an independent reference model over
// generated command sequences. The reference model keeps its own copy of the
// documented ledger rules: per-day counts keyed by (source, owner), legacy
// pending entries, per-notification-ID settled tombstones, the eight-day TTL,
// the 25-hour replay window and the 20,000-entry high-water trim, direct versus
// outbox settlement, and all-or-nothing batched persistence.
//
// The ledger state machine maps the card-lifecycle vocabulary onto the ledger's
// own operations:
//   - create/upsert: Count and RecordResult add or fold rows by (source, owner)
//   - claim (single active owner): settle claims a notification ID by writing a
//     tombstone, so one ID is counted at most once across direct retries,
//     outbox replays and restarts
//   - release: ForgetSettled drops a tombstone so a resolved card may be counted
//     again under the same ID
//   - supersede: a tombstone expires after the eight-day TTL and a reused ID may
//     settle again
//   - answer/dismiss/expire terminal removal: a final outcome deletes the
//     pending entry and records the tombstone; missed outcomes remove and
//     tombstone without counting
//   - read-only projection parity: CardsOn and ReportDay match the model and
//     return defensive copies
//   - terminal non-resurrection: a settled ID, and a pending entry cleared by a
//     missed outcome, are never revived by a later replay
//   - idempotent re-removal: repeated settlements and removals leave state and
//     storage untouched
//   - ordering and determinism: the same command sequence from the same seed
//     reproduces the same projections, errors and stored bytes
//
// Every branch is reachable and failure-closed through explicit hit counts; no
// test uses skips or writes outside t.TempDir() (the store is in memory).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// Independent specification constants. A change to any production constant
// without a corresponding specification change fails the contract test below.
const (
	rapidSpecDays           = 8
	rapidSpecPendingMaxAge  = 8 * 24 * time.Hour
	rapidSpecReplayWindow   = 25 * time.Hour
	rapidSpecHighWater      = 20000
	rapidSpecPendingMax     = 1000
	rapidSpecLedgerDayFmt   = "2006-01-02"
	rapidSpecSettleDaysKey  = "assistant.card_ledger"
	rapidSpecToldKey        = "assistant.card_ledger_told"
	rapidSpecPendingKey     = "assistant.card_ledger_pending"
	rapidSpecSettledKey     = "assistant.card_ledger_settled"
	rapidSpecUnknownSource  = "untagged"
	rapidSpecHeldDefaultRsn = "ln_p1_held"
)

func rapidRequireBranchHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("generator branches never executed: %v (all hits: %v)", missing, hits)
	}
}

func rapidRequireWitnessHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("deterministic witness branches never executed: %v (all hits: %v)", missing, hits)
	}
}

func TestRapidLedgerSpecificationConstants(t *testing.T) {
	if Days != rapidSpecDays || PendingMax != rapidSpecPendingMax ||
		DaysKey != rapidSpecSettleDaysKey || ToldKey != rapidSpecToldKey ||
		PendingKey != rapidSpecPendingKey || SettledKey != rapidSpecSettledKey {
		t.Fatalf("ledger constants drifted from independent specification: days=%d pendingMax=%d keys=%q/%q/%q/%q",
			Days, PendingMax, DaysKey, ToldKey, PendingKey, SettledKey)
	}
	if got := pendingMaxAge; got != rapidSpecPendingMaxAge {
		t.Fatalf("pendingMaxAge = %v, independent specification = %v", got, rapidSpecPendingMaxAge)
	}
	if got := settledReplayWindow; got != rapidSpecReplayWindow {
		t.Fatalf("settledReplayWindow = %v, independent specification = %v", got, rapidSpecReplayWindow)
	}
	if got := settledHighWater; got != rapidSpecHighWater {
		t.Fatalf("settledHighWater = %d, independent specification = %d", got, rapidSpecHighWater)
	}
	if got := time.DateOnly; got != rapidSpecLedgerDayFmt {
		t.Fatalf("time.DateOnly = %q, independent specification = %q", got, rapidSpecLedgerDayFmt)
	}
}

// rapidLedgerWirePending mirrors the documented persisted pending JSON shape.
type rapidLedgerWirePending struct {
	Source string    `json:"source"`
	Owner  string    `json:"owner"`
	At     time.Time `json:"at"`
}

// rapidLedgerStore is an independent in-memory settings store implementing both
// the Store and batchSettingsStore contracts. Faults flip only the write paths.
type rapidLedgerStore struct {
	vals       map[string][]byte
	faultPut   bool
	faultBatch bool
	putCalls   int
	batchCalls int
}

func newRapidLedgerStore() *rapidLedgerStore {
	return &rapidLedgerStore{vals: map[string][]byte{}}
}

func (s *rapidLedgerStore) setRaw(key string, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		panic("rapid ledger store marshal: " + err.Error())
	}
	s.vals[key] = append([]byte(nil), raw...)
}

func (s *rapidLedgerStore) Setting(_ context.Context, key string, out any) (bool, error) {
	raw, ok := s.vals[key]
	if !ok {
		return false, nil
	}
	cp := append([]byte(nil), raw...)
	return true, json.Unmarshal(cp, out)
}

func (s *rapidLedgerStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.putCalls++
	if s.faultPut {
		return errors.New("rapid ledger put failed")
	}
	s.vals[key] = raw
	return nil
}

func (s *rapidLedgerStore) PutSettings(_ context.Context, values map[string]any) error {
	encoded := make(map[string][]byte, len(values))
	for key, v := range values {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		encoded[key] = raw
	}
	s.batchCalls++
	if s.faultBatch {
		return errors.New("rapid ledger batch failed")
	}
	for key, raw := range encoded {
		s.vals[key] = raw
	}
	return nil
}

func (s *rapidLedgerStore) snapshot() map[string]string {
	out := make(map[string]string, len(s.vals))
	for key, raw := range s.vals {
		out[key] = string(raw)
	}
	return out
}

// rapidLedgerSource is an independent (source, category) pair covering every
// ledger bucket 0..7. The table is deliberately independent of CategoryTable.
type rapidLedgerSource struct {
	Name string
	Cat  int
}

var rapidLedgerSources = []rapidLedgerSource{
	{"notify_user", 0},
	{"task_failed", 0},
	{"agent_permission", 0},
	{"untagged", 0},
	{"wholly_unknown_source", 0},
	{"decision_direction", 1},
	{"decision_owner_knows", 2},
	{"outbound_write", 3},
	{"plan_money", 4},
	{"owner_irreversible", 5},
	{"secret_form", 6},
	{"notify_scheduled", 7},
	{"minutes_ready", 7},
	{"weekly_review", 7},
}

func rapidLedgerCategory(source string) int {
	if source == "" {
		source = rapidSpecUnknownSource
	}
	for _, s := range rapidLedgerSources {
		if s.Name == source {
			return s.Cat
		}
	}
	return 0
}

// rapidOutcome is one generated notification result together with the intent
// label used for branch-hit accounting and failure diagnostics.
type rapidOutcome struct {
	Label string
	Res   assistantwire.NotifyResult
}

func rapidIntPtr(v int) *int { return &v }

func rapidLedgerOutcomes() []rapidOutcome {
	return []rapidOutcome{
		{"delivered_one", assistantwire.NotifyResult{OK: true, Devices: rapidIntPtr(1)}},
		{"delivered_many", assistantwire.NotifyResult{OK: true, Devices: rapidIntPtr(3)}},
		{"delivered_old_hub", assistantwire.NotifyResult{OK: true}},
		{"held_zero", assistantwire.NotifyResult{OK: true, Held: true, Reason: rapidSpecHeldDefaultRsn, Devices: rapidIntPtr(0)}},
		{"held_old_hub", assistantwire.NotifyResult{OK: true, Held: true}},
		{"held_with_devices", assistantwire.NotifyResult{OK: true, Held: true, Devices: rapidIntPtr(2)}},
		{"missed_no_device", assistantwire.NotifyResult{OK: true, Devices: rapidIntPtr(0), Reason: "no_device"}},
		{"missed_filtered", assistantwire.NotifyResult{OK: true, Devices: rapidIntPtr(0), Reason: "filtered"}},
		{"missed_kept", assistantwire.NotifyResult{OK: true, Devices: rapidIntPtr(0), Kept: 1, Reason: "no_device"}},
		{"missed_muted", assistantwire.NotifyResult{OK: true, Devices: rapidIntPtr(0), Reason: "muted"}},
		{"missed_cooldown", assistantwire.NotifyResult{OK: true, Devices: rapidIntPtr(0), Reason: "ln_notify_cooldown_10m"}},
		{"queued", assistantwire.NotifyResult{OK: true, Queued: true}},
		{"unknown", assistantwire.NotifyResult{OK: true, Unknown: true, Devices: rapidIntPtr(1)}},
		{"unknown_held", assistantwire.NotifyResult{OK: true, Unknown: true, Held: true, Devices: rapidIntPtr(1)}},
		{"not_ok", assistantwire.NotifyResult{OK: false, Devices: rapidIntPtr(2)}},
	}
}

// rapidSpecDelivered is the independent delivery contract from push grading:
// a notice reached a device route when it was not queued, unknown or held, was
// not muted or cooled down, and either the hub did not report device counts
// (old hub) or a positive device count took it. Kept only on offline devices,
// filtered and no-device outcomes did not interrupt the owner.
func rapidSpecDelivered(res assistantwire.NotifyResult) bool {
	if res.Queued || res.Unknown || res.Held {
		return false
	}
	if res.Reason == "muted" || res.Reason == "ln_notify_cooldown_10m" {
		return false
	}
	if res.Devices == nil {
		return true
	}
	return *res.Devices > 0
}

// rapidRefPending and rapidRefRow are the reference model's own value shapes.
type rapidRefPending struct {
	Source string
	Owner  string
	At     time.Time
}

type rapidRefRow struct {
	Source   string
	Owner    string
	N        int
	Held     int
	Category int
}

func rapidRefRowKey(source, owner string) string { return source + "\x00" + owner }

// rapidRefState is one complete ledger state: counts by day, pending entries,
// settled tombstones and the last day told.
type rapidRefState struct {
	days    map[string]map[string]rapidRefRow
	pending map[string]rapidRefPending
	settled map[string]time.Time
	told    string
}

func newRapidRefState() rapidRefState {
	return rapidRefState{
		days:    map[string]map[string]rapidRefRow{},
		pending: map[string]rapidRefPending{},
		settled: map[string]time.Time{},
	}
}

func (s rapidRefState) clone() rapidRefState {
	out := newRapidRefState()
	for day, rows := range s.days {
		cp := make(map[string]rapidRefRow, len(rows))
		for k, row := range rows {
			cp[k] = row
		}
		out.days[day] = cp
	}
	for id, p := range s.pending {
		out.pending[id] = p
	}
	for id, at := range s.settled {
		out.settled[id] = at
	}
	out.told = s.told
	return out
}

func (s *rapidRefState) addCount(at time.Time, source, owner string, category, n, held int) {
	day := at.Format(rapidSpecLedgerDayFmt)
	rows := s.days[day]
	if rows == nil {
		rows = map[string]rapidRefRow{}
		s.days[day] = rows
	}
	key := rapidRefRowKey(source, owner)
	row, ok := rows[key]
	if ok {
		row.N += n
		row.Held += held
		row.Category = category
		rows[key] = row
	} else {
		rows[key] = rapidRefRow{Source: source, Owner: owner, N: n, Held: held, Category: category}
	}
	oldest := at.AddDate(0, 0, -rapidSpecDays).Format(rapidSpecLedgerDayFmt)
	for d := range s.days {
		if d < oldest {
			delete(s.days, d)
		}
	}
}

func rapidSpecPruneSettled(settled map[string]time.Time, at time.Time) bool {
	removed := false
	cutoff := at.Add(-rapidSpecPendingMaxAge)
	for id, ts := range settled {
		if !ts.IsZero() && ts.Before(cutoff) {
			delete(settled, id)
			removed = true
		}
	}
	if len(settled) <= rapidSpecHighWater {
		return removed
	}
	replayCutoff := at.Add(-rapidSpecReplayWindow)
	historical := make([]string, 0, len(settled))
	for id, ts := range settled {
		if ts.Before(replayCutoff) {
			historical = append(historical, id)
		}
	}
	if len(historical) == 0 {
		return removed
	}
	sort.Slice(historical, func(i, j int) bool {
		a, b := settled[historical[i]], settled[historical[j]]
		if a.Before(b) {
			return true
		}
		if b.Before(a) {
			return false
		}
		return historical[i] < historical[j]
	})
	remove := len(settled) - rapidSpecHighWater
	if remove > len(historical) {
		remove = len(historical)
	}
	for _, id := range historical[:remove] {
		delete(settled, id)
		removed = true
	}
	return removed
}

// rapidRefModel holds the reference model's in-memory state and the state it
// believes the store holds, so write failures and restarts are modeled exactly.
type rapidRefModel struct {
	mem    rapidRefState
	disk   rapidRefState
	loaded bool
}

func newRapidRefModel(seed rapidLedgerSeed) *rapidRefModel {
	m := &rapidRefModel{mem: newRapidRefState(), disk: newRapidRefState()}
	for day, rows := range seed.Days {
		for _, row := range rows {
			m.disk.addCountRaw(day, row)
		}
	}
	for id, p := range seed.Pending {
		m.disk.pending[id] = rapidRefPending{Source: p.Source, Owner: p.Owner, At: p.At}
	}
	for id, at := range seed.Settled {
		m.disk.settled[id] = at
	}
	m.disk.told = seed.Told
	return m
}

func (s *rapidRefState) addCountRaw(day string, c cardpolicy.LedgerCount) {
	rows := s.days[day]
	if rows == nil {
		rows = map[string]rapidRefRow{}
		s.days[day] = rows
	}
	key := rapidRefRowKey(c.Source, c.Owner)
	row, ok := rows[key]
	if ok {
		row.N += c.N
		row.Held += c.Held
		row.Category = c.Category
		rows[key] = row
	} else {
		rows[key] = rapidRefRow{Source: c.Source, Owner: c.Owner, N: c.N, Held: c.Held, Category: c.Category}
	}
}

func (m *rapidRefModel) ensureLoaded() {
	if !m.loaded {
		m.mem = m.disk.clone()
		m.loaded = true
	}
}

func (m *rapidRefModel) restart() {
	m.loaded = false
	m.mem = newRapidRefState()
}

func (m *rapidRefModel) count(st *rapidLedgerStore, at time.Time, c cardpolicy.LedgerCount) {
	m.ensureLoaded()
	m.mem.addCount(at, c.Source, c.Owner, c.Category, c.N, c.Held)
	if !st.faultPut {
		m.disk.days = m.mem.clone().days
	}
}

func (m *rapidRefModel) saveState(st *rapidLedgerStore, state rapidRefState) error {
	if !st.faultBatch {
		state = state.clone()
		m.disk.days = state.days
		m.disk.pending = state.pending
		m.disk.settled = state.settled
		return nil
	}
	return errors.New("rapid ledger batch failed")
}

func (m *rapidRefModel) settle(st *rapidLedgerStore, at time.Time, results []assistantwire.OutboxNotificationResult,
	identity map[string][2]string, hasIdentity bool, retainOnWriteError bool) error {
	if len(results) == 0 {
		return nil
	}
	m.ensureLoaded()
	state := m.mem.clone()
	changed := rapidSpecPruneSettled(state.settled, at)
	for _, item := range results {
		res := item.Result
		id := string(item.ID)
		if id == "" || !res.OK || res.Unknown || res.Queued {
			continue
		}
		if _, already := state.settled[id]; already {
			continue
		}
		var source, owner string
		var ok bool
		if hasIdentity {
			if mapped, found := identity[id]; found {
				source, owner, ok = mapped[0], mapped[1], true
			}
		}
		if ok {
			if source == "" {
				source = rapidSpecUnknownSource
			}
		} else {
			p, found := state.pending[id]
			if !found {
				continue
			}
			source, owner = p.Source, p.Owner
		}
		delete(state.pending, id)
		state.settled[id] = at
		changed = true
		cat := rapidLedgerCategory(source)
		switch {
		case res.Held:
			state.addCount(at, source, owner, cat, 0, 1)
		case rapidSpecDelivered(res):
			state.addCount(at, source, owner, cat, 1, 0)
		}
	}
	if !changed {
		return nil
	}
	rapidSpecPruneSettled(state.settled, at)
	err := m.saveState(st, state)
	if err != nil && !retainOnWriteError {
		return err
	}
	m.mem = state
	return err
}

func (m *rapidRefModel) recordResult(st *rapidLedgerStore, at time.Time, source, owner, id string,
	res assistantwire.NotifyResult) {
	if source == "" {
		source = rapidSpecUnknownSource
	}
	if res.Queued {
		return
	}
	if id != "" {
		if res.Unknown {
			return
		}
		res.OK = true
		identity := map[string][2]string{id: {source, owner}}
		_ = m.settle(st, at, []assistantwire.OutboxNotificationResult{{
			ID: assistantwire.NotificationID(id), Result: res,
		}}, identity, true, true)
		return
	}
	cat := rapidLedgerCategory(source)
	switch {
	case res.Held:
		m.count(st, at, cardpolicy.LedgerCount{Source: source, Category: cat, Owner: owner, Held: 1})
	case rapidSpecDelivered(res):
		m.count(st, at, cardpolicy.LedgerCount{Source: source, Category: cat, Owner: owner, N: 1})
	}
}

func (m *rapidRefModel) forgetSettled(st *rapidLedgerStore, id string) {
	if id == "" {
		return
	}
	m.ensureLoaded()
	if _, ok := m.mem.settled[id]; !ok {
		return
	}
	state := m.mem.clone()
	delete(state.settled, id)
	_ = m.saveState(st, state)
	m.mem.settled = state.settled
}

func (m *rapidRefModel) cardsOn(day string) ([]cardpolicy.LedgerCount, bool) {
	m.ensureLoaded()
	return rapidRefRows(m.mem, day), true
}

func (m *rapidRefModel) reportDay(day string) ([]cardpolicy.LedgerCount, bool) {
	m.ensureLoaded()
	if m.mem.told >= day {
		return nil, false
	}
	return rapidRefRows(m.mem, day), true
}

func (m *rapidRefModel) markTold(st *rapidLedgerStore, day string, ctx context.Context) {
	_ = ctx
	m.ensureLoaded()
	m.mem.told = day
	if !st.faultPut {
		m.disk.told = day
	}
}

func rapidRefRows(s rapidRefState, day string) []cardpolicy.LedgerCount {
	rows := s.days[day]
	if len(rows) == 0 {
		return nil
	}
	out := make([]cardpolicy.LedgerCount, 0, len(rows))
	for _, row := range rows {
		out = append(out, cardpolicy.LedgerCount{
			Source: row.Source, Category: row.Category, Owner: row.Owner, N: row.N, Held: row.Held,
		})
	}
	rapidCanonicalRows(out)
	return out
}

func rapidCanonicalRows(rows []cardpolicy.LedgerCount) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Source != rows[j].Source {
			return rows[i].Source < rows[j].Source
		}
		return rows[i].Owner < rows[j].Owner
	})
}

// rapidLedgerSeed is the initial persisted state written before the first load.
type rapidLedgerSeed struct {
	Days    map[string][]cardpolicy.LedgerCount
	Pending map[string]rapidLedgerWirePending
	Settled map[string]time.Time
	Told    string
}

func (seed rapidLedgerSeed) store() *rapidLedgerStore {
	st := newRapidLedgerStore()
	if len(seed.Days) > 0 {
		st.setRaw(DaysKey, seed.Days)
	}
	if seed.Told != "" {
		st.setRaw(ToldKey, seed.Told)
	}
	if len(seed.Pending) > 0 {
		st.setRaw(PendingKey, seed.Pending)
	}
	if len(seed.Settled) > 0 {
		st.setRaw(SettledKey, seed.Settled)
	}
	return st
}

// rapidLedgerOp is one command in a differential command sequence.
type rapidLedgerOp struct {
	Kind      string
	At        time.Time
	Source    string
	Owner     string
	ID        string
	Outcome   rapidOutcome
	Results   []assistantwire.OutboxNotificationResult
	Identity  map[string][2]string
	HasIdent  bool
	Count     cardpolicy.LedgerCount
	Day       string
	FaultPut  bool
	FaultB    bool
	PendingID string
	PendSrc   string
	PendOwner string
	PendAt    time.Time
	Tag       string
}

// rapidLedgerWireDecode decodes the store through the documented wire shapes.
type rapidLedgerWireDecode struct {
	Days    map[string][]cardpolicy.LedgerCount
	Told    string
	Pending map[string]rapidLedgerWirePending
	Settled map[string]time.Time
}

func rapidDecodeStore(t *testing.T, st *rapidLedgerStore) rapidLedgerWireDecode {
	t.Helper()
	out := rapidLedgerWireDecode{
		Days: map[string][]cardpolicy.LedgerCount{}, Pending: map[string]rapidLedgerWirePending{},
		Settled: map[string]time.Time{},
	}
	if raw, ok := st.vals[DaysKey]; ok {
		if err := json.Unmarshal(raw, &out.Days); err != nil {
			t.Fatalf("decode stored days: %v", err)
		}
	}
	if raw, ok := st.vals[ToldKey]; ok {
		if err := json.Unmarshal(raw, &out.Told); err != nil {
			t.Fatalf("decode stored told: %v", err)
		}
	}
	if raw, ok := st.vals[PendingKey]; ok {
		if err := json.Unmarshal(raw, &out.Pending); err != nil {
			t.Fatalf("decode stored pending: %v", err)
		}
	}
	if raw, ok := st.vals[SettledKey]; ok {
		if err := json.Unmarshal(raw, &out.Settled); err != nil {
			t.Fatalf("decode stored settled: %v", err)
		}
	}
	return out
}

func rapidCanonicalStore(t *testing.T, st *rapidLedgerStore) string {
	t.Helper()
	d := rapidDecodeStore(t, st)
	var b strings.Builder
	days := make([]string, 0, len(d.Days))
	for day := range d.Days {
		days = append(days, day)
	}
	sort.Strings(days)
	for _, day := range days {
		rows := append([]cardpolicy.LedgerCount(nil), d.Days[day]...)
		rapidCanonicalRows(rows)
		for _, r := range rows {
			fmt.Fprintf(&b, "row:%s|%s|%s|%d|%d|%d\n", day, r.Source, r.Owner, r.N, r.Held, r.Category)
		}
	}
	pending := make([]string, 0, len(d.Pending))
	for id := range d.Pending {
		pending = append(pending, id)
	}
	sort.Strings(pending)
	for _, id := range pending {
		p := d.Pending[id]
		fmt.Fprintf(&b, "pending:%s|%s|%s|%s\n", id, p.Source, p.Owner, p.At.UTC().Format(time.RFC3339Nano))
	}
	settled := make([]string, 0, len(d.Settled))
	for id := range d.Settled {
		settled = append(settled, id)
	}
	sort.Strings(settled)
	for _, id := range settled {
		fmt.Fprintf(&b, "settled:%s|%s\n", id, d.Settled[id].UTC().Format(time.RFC3339Nano))
	}
	fmt.Fprintf(&b, "told:%s\n", d.Told)
	return b.String()
}

func rapidCanonicalRef(m *rapidRefModel) string {
	state := m.mem
	if !m.loaded {
		state = m.disk
	}
	var b strings.Builder
	days := make([]string, 0, len(state.days))
	for day := range state.days {
		days = append(days, day)
	}
	sort.Strings(days)
	for _, day := range days {
		rows := make([]rapidRefRow, 0, len(state.days[day]))
		for _, row := range state.days[day] {
			rows = append(rows, row)
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].Source != rows[j].Source {
				return rows[i].Source < rows[j].Source
			}
			return rows[i].Owner < rows[j].Owner
		})
		for _, r := range rows {
			fmt.Fprintf(&b, "row:%s|%s|%s|%d|%d|%d\n", day, r.Source, r.Owner, r.N, r.Held, r.Category)
		}
	}
	pending := make([]string, 0, len(state.pending))
	for id := range state.pending {
		pending = append(pending, id)
	}
	sort.Strings(pending)
	for _, id := range pending {
		p := state.pending[id]
		fmt.Fprintf(&b, "pending:%s|%s|%s|%s\n", id, p.Source, p.Owner, p.At.UTC().Format(time.RFC3339Nano))
	}
	settled := make([]string, 0, len(state.settled))
	for id := range state.settled {
		settled = append(settled, id)
	}
	sort.Strings(settled)
	for _, id := range settled {
		fmt.Fprintf(&b, "settled:%s|%s\n", id, state.settled[id].UTC().Format(time.RFC3339Nano))
	}
	fmt.Fprintf(&b, "told:%s\n", state.told)
	return b.String()
}

func rapidCanonicalDiskRef(m *rapidRefModel) string {
	var b strings.Builder
	state := m.disk
	days := make([]string, 0, len(state.days))
	for day := range state.days {
		days = append(days, day)
	}
	sort.Strings(days)
	for _, day := range days {
		rows := make([]rapidRefRow, 0, len(state.days[day]))
		for _, row := range state.days[day] {
			rows = append(rows, row)
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].Source != rows[j].Source {
				return rows[i].Source < rows[j].Source
			}
			return rows[i].Owner < rows[j].Owner
		})
		for _, r := range rows {
			fmt.Fprintf(&b, "row:%s|%s|%s|%d|%d|%d\n", day, r.Source, r.Owner, r.N, r.Held, r.Category)
		}
	}
	pending := make([]string, 0, len(state.pending))
	for id := range state.pending {
		pending = append(pending, id)
	}
	sort.Strings(pending)
	for _, id := range pending {
		p := state.pending[id]
		fmt.Fprintf(&b, "pending:%s|%s|%s|%s\n", id, p.Source, p.Owner, p.At.UTC().Format(time.RFC3339Nano))
	}
	settled := make([]string, 0, len(state.settled))
	for id := range state.settled {
		settled = append(settled, id)
	}
	sort.Strings(settled)
	for _, id := range settled {
		fmt.Fprintf(&b, "settled:%s|%s\n", id, state.settled[id].UTC().Format(time.RFC3339Nano))
	}
	fmt.Fprintf(&b, "told:%s\n", state.told)
	return b.String()
}

// rapidLedgerRunner applies one command to the production Ledger and the
// reference model and asserts their observable outcomes agree.
type rapidLedgerRunner struct {
	t      *testing.T
	st     *rapidLedgerStore
	l      *Ledger
	m      *rapidRefModel
	ctx    context.Context
	hits   map[string]int
	days   []string
	logBuf strings.Builder
}

func newRapidLedgerRunner(t *testing.T, seed rapidLedgerSeed, hits map[string]int) *rapidLedgerRunner {
	t.Helper()
	st := seed.store()
	r := &rapidLedgerRunner{
		t: t, st: st, l: &Ledger{}, m: newRapidRefModel(seed), ctx: context.Background(), hits: hits,
	}
	r.days = []string{"2026-12-20", "2026-12-21", "2026-12-22", "2026-12-28", "2026-12-29", "2026-12-30"}
	return r
}

func (r *rapidLedgerRunner) logf(format string, args ...any) {
	fmt.Fprintf(&r.logBuf, format, args...)
}

func (r *rapidLedgerRunner) assertState() {
	r.t.Helper()
	if r.m.loaded {
		if got, want := rapidCanonicalStore(r.t, r.st), rapidCanonicalDiskRef(r.m); got != want {
			r.t.Fatalf("storage diverged from reference model:\n--- store ---\n%s--- model disk ---\n%s", got, want)
		}
	}
	for _, day := range r.days {
		r.probeCards(day)
		r.probeReport(day)
	}
}

func (r *rapidLedgerRunner) probeCards(day string) []cardpolicy.LedgerCount {
	r.t.Helper()
	want, wantOK := r.m.cardsOn(day)
	got, ok := r.l.CardsOn(r.ctx, r.st, day, r.logf)
	if ok != wantOK {
		r.t.Fatalf("CardsOn(%q) ok = %v, model = %v", day, ok, wantOK)
	}
	if !ok {
		return nil
	}
	canonical := append([]cardpolicy.LedgerCount(nil), got...)
	rapidCanonicalRows(canonical)
	if !reflect.DeepEqual(canonical, want) {
		r.t.Fatalf("CardsOn(%q) = %+v, model = %+v", day, canonical, want)
	}
	return canonical
}

func (r *rapidLedgerRunner) probeReport(day string) ([]cardpolicy.LedgerCount, bool) {
	r.t.Helper()
	want, wantOK := r.m.reportDay(day)
	got, ok := r.l.ReportDay(r.ctx, r.st, day, r.logf)
	if ok != wantOK {
		r.t.Fatalf("ReportDay(%q) ok = %v, model = %v (told=%q)", day, ok, wantOK, r.m.mem.told)
	}
	if !ok {
		if len(got) != 0 {
			r.t.Fatalf("ReportDay(%q) false with rows %+v", day, got)
		}
		return nil, false
	}
	canonical := append([]cardpolicy.LedgerCount(nil), got...)
	rapidCanonicalRows(canonical)
	if !reflect.DeepEqual(canonical, want) {
		r.t.Fatalf("ReportDay(%q) = %+v, model = %+v", day, canonical, want)
	}
	return canonical, true
}

func (r *rapidLedgerRunner) apply(op rapidLedgerOp) (string, error) {
	r.t.Helper()
	r.st.faultPut, r.st.faultBatch = op.FaultPut, op.FaultB
	var err error
	switch op.Kind {
	case "record_direct":
		r.hits["op:record_direct"]++
		if op.ID == "" {
			if op.Outcome.Res.Queued {
				r.hits["direct:queued_early"]++
			} else if op.Outcome.Res.Held {
				r.hits["direct:empty_id_held"]++
			} else if rapidSpecDelivered(op.Outcome.Res) {
				r.hits["direct:empty_id_delivered"]++
			} else {
				r.hits["direct:empty_id_ignored"]++
			}
		} else if op.Outcome.Res.Queued {
			r.hits["direct:id_queued_skip"]++
		} else if op.Outcome.Res.Unknown {
			r.hits["direct:id_unknown_skip"]++
		} else {
			r.hits["direct:id_final"]++
		}
		r.l.RecordResult(r.ctx, r.st, op.At, op.Source, op.Owner, op.ID, op.Outcome.Res, r.logf)
		r.m.recordResult(r.st, op.At, op.Source, op.Owner, op.ID, op.Outcome.Res)
	case "settle_outbox":
		r.hits["op:settle_outbox"]++
		if len(op.Results) == 0 {
			r.hits["outbox:empty_batch"]++
		}
		identityFn := func(id string) (string, string, bool) {
			v, ok := op.Identity[id]
			if !ok {
				return "", "", false
			}
			return v[0], v[1], true
		}
		if op.HasIdent {
			r.hits["outbox:with_identity"]++
			err = r.l.SettleOutboxWithCards(r.ctx, r.st, op.At, op.Results, identityFn, r.logf)
		} else {
			r.hits["outbox:legacy_pending"]++
			err = r.l.SettleOutbox(r.ctx, r.st, op.At, op.Results, r.logf)
		}
		wantErr := r.m.settle(r.st, op.At, op.Results, op.Identity, op.HasIdent, false)
		if (err != nil) != (wantErr != nil) {
			r.t.Fatalf("SettleOutbox error = %v, model error = %v", err, wantErr)
		}
		if err != nil {
			r.hits["outbox:write_failure_rollback"]++
		}
	case "forget_settled":
		r.hits["op:forget_settled"]++
		if op.ID == "" {
			r.hits["forget:empty_id"]++
		} else if _, ok := r.m.mem.settled[op.ID]; !ok && r.m.loaded {
			r.hits["forget:absent"]++
		} else if !r.m.loaded {
			if _, ok := r.m.disk.settled[op.ID]; !ok {
				r.hits["forget:absent"]++
			}
		} else {
			r.hits["forget:present"]++
		}
		r.l.ForgetSettled(r.st, op.ID, r.logf)
		r.m.forgetSettled(r.st, op.ID)
	case "count":
		r.hits["op:count"]++
		r.l.Count(r.ctx, r.st, op.At, op.Count, r.logf)
		r.m.count(r.st, op.At, op.Count)
	case "mark_told":
		r.hits["op:mark_told"]++
		r.l.MarkTold(r.ctx, r.st, op.Day, r.logf)
		r.m.markTold(r.st, op.Day, r.ctx)
	case "restart":
		r.hits["op:restart"]++
		r.l = &Ledger{}
		r.m.restart()
	case "seed_legacy_pending":
		r.hits["op:seed_legacy_pending"]++
		existing := map[string]rapidLedgerWirePending{}
		if raw, ok := r.st.vals[PendingKey]; ok {
			if err := json.Unmarshal(raw, &existing); err != nil {
				r.t.Fatalf("decode pending before seed: %v", err)
			}
		}
		existing[op.PendingID] = rapidLedgerWirePending{Source: op.PendSrc, Owner: op.PendOwner, At: op.PendAt}
		r.st.setRaw(PendingKey, existing)
		r.m.disk.pending[op.PendingID] = rapidRefPending{Source: op.PendSrc, Owner: op.PendOwner, At: op.PendAt}
		r.l = &Ledger{}
		r.m.restart()
	default:
		r.t.Fatalf("unknown ledger op %q", op.Kind)
	}
	// Observe pending/tombstone bookkeeping transitions for both production and
	// model so every interesting outcome is reported in the transcript.
	tag := fmt.Sprintf("%s|err=%v|mem=%s", op.Kind, err != nil, rapidCanonicalRef(r.m))
	r.assertState()
	return tag, err
}

func rapidLedgerBase() time.Time {
	return time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
}

func rapidLedgerAt(base time.Time, minutes int) time.Time {
	return base.Add(time.Duration(minutes) * time.Minute)
}

func rapidLedgerOutcome(rt *rapid.T, label string) rapidOutcome {
	outcomes := rapidLedgerOutcomes()
	idx := rapid.IntRange(0, len(outcomes)-1).Draw(rt, label)
	return outcomes[idx]
}

func rapidDrawLedgerSource(rt *rapid.T, label string) rapidLedgerSource {
	// Include the empty string, which must normalize to the untagged source.
	if rapid.Bool().Draw(rt, label+"_empty") {
		return rapidLedgerSource{Name: "", Cat: 0}
	}
	return rapidLedgerSources[rapid.IntRange(0, len(rapidLedgerSources)-1).Draw(rt, label)]
}

func rapidLedgerOwner(rt *rapid.T, label string) string {
	owners := []string{"", "owner-a", "owner-b"}
	return owners[rapid.IntRange(0, len(owners)-1).Draw(rt, label)]
}

func rapidLedgerID(rt *rapid.T, label string) string {
	ids := []string{"ntf_a", "ntf_b", "ntf_c", "card:task-failed:todo1", "", "ntf_unseeded"}
	return ids[rapid.IntRange(0, len(ids)-1).Draw(rt, label)]
}

func rapidLedgerSeedFor(rt *rapid.T) (rapidLedgerSeed, time.Time, time.Time) {
	base := rapidLedgerBase()
	seed := rapidLedgerSeed{
		Days:    map[string][]cardpolicy.LedgerCount{},
		Pending: map[string]rapidLedgerWirePending{},
		Settled: map[string]time.Time{},
	}
	ids := []string{"ntf_a", "ntf_b", "ntf_c", "card:task-failed:todo1"}
	for _, id := range ids {
		if rapid.Bool().Draw(rt, "seed_pending_"+id) {
			src := rapidDrawLedgerSource(rt, "seed_pending_src_"+id)
			seed.Pending[id] = rapidLedgerWirePending{
				Source: src.Name, Owner: rapidLedgerOwner(rt, "seed_pending_owner_"+id),
				At: rapidLedgerAt(base, rapid.IntRange(-120, 0).Draw(rt, "seed_pending_at_"+id)),
			}
		}
		if rapid.Bool().Draw(rt, "seed_settled_"+id) {
			// Mix recent, boundary, expired and zero timestamps to exercise TTL pruning.
			ages := []time.Duration{0, time.Hour, rapidSpecPendingMaxAge - time.Minute, rapidSpecPendingMaxAge, rapidSpecPendingMaxAge + time.Minute, 0}
			age := ages[rapid.IntRange(0, len(ages)-1).Draw(rt, "seed_settled_age_"+id)]
			at := base.Add(-age)
			if rapid.Bool().Draw(rt, "seed_settled_zero_"+id) {
				at = time.Time{}
			}
			seed.Settled[id] = at
		}
	}
	if rapid.Bool().Draw(rt, "seed_days") {
		src := rapidDrawLedgerSource(rt, "seed_day_src")
		seed.Days[base.Format(rapidSpecLedgerDayFmt)] = []cardpolicy.LedgerCount{{
			Source: src.Name, Category: src.Cat, Owner: rapidLedgerOwner(rt, "seed_day_owner"),
			N: rapid.IntRange(0, 3).Draw(rt, "seed_day_n"), Held: rapid.IntRange(0, 3).Draw(rt, "seed_day_held"),
		}}
	}
	if rapid.Bool().Draw(rt, "seed_told") {
		seed.Told = []string{"", "2026-12-19", "2026-12-20", "2026-12-21"}[rapid.IntRange(0, 3).Draw(rt, "seed_told_day")]
	}
	start := rapidLedgerAt(base, rapid.IntRange(-30, 0).Draw(rt, "start_min"))
	return seed, base, start
}

func rapidLedgerGenerateOp(rt *rapid.T, base, cursor time.Time) (rapidLedgerOp, time.Time) {
	step := []int{1, 5, 30, 60, 240, 24 * 60, 8 * 24 * 60, 8*24*60 + 60, 25 * 60}
	at := rapidLedgerAt(base, rapid.IntRange(-120, 12*24*60).Draw(rt, "offset"))
	if rapid.Bool().Draw(rt, "near_cursor") {
		at = cursor.Add(time.Duration(step[rapid.IntRange(0, len(step)-1).Draw(rt, "step")]) * time.Minute)
	}
	kind := []string{"record_direct", "settle_outbox", "forget_settled", "count", "mark_told", "restart", "seed_legacy_pending"}[rapid.IntRange(0, 6).Draw(rt, "kind")]
	op := rapidLedgerOp{Kind: kind, At: at}
	switch kind {
	case "record_direct":
		src := rapidDrawLedgerSource(rt, "direct_src")
		op.Source, op.Owner = src.Name, rapidLedgerOwner(rt, "direct_owner")
		if rapid.Bool().Draw(rt, "direct_empty_id") {
			op.ID = ""
		} else {
			op.ID = []string{"ntf_a", "ntf_b", "ntf_c", "card:task-failed:todo1", "ntf_unseeded"}[rapid.IntRange(0, 4).Draw(rt, "direct_nonempty_id")]
		}
		op.Outcome = rapidLedgerOutcome(rt, "direct_outcome")
		if rapid.Bool().Draw(rt, "fault_put") {
			op.FaultPut = true
		}
		if rapid.Bool().Draw(rt, "fault_batch") {
			op.FaultB = true
		}
	case "settle_outbox":
		n := rapid.IntRange(0, 3).Draw(rt, "batch_len")
		op.HasIdent = rapid.Bool().Draw(rt, "has_identity")
		op.Identity = map[string][2]string{}
		for i := 0; i < n; i++ {
			id := rapidLedgerID(rt, fmt.Sprintf("outbox_id_%d", i))
			out := rapidLedgerOutcome(rt, fmt.Sprintf("outbox_res_%d", i))
			op.Results = append(op.Results, assistantwire.OutboxNotificationResult{
				ID: assistantwire.NotificationID(id), Result: out.Res,
			})
			if op.HasIdent && id != "" && rapid.Bool().Draw(rt, fmt.Sprintf("ident_ok_%d", i)) {
				src := rapidDrawLedgerSource(rt, fmt.Sprintf("ident_src_%d", i))
				op.Identity[id] = [2]string{src.Name, rapidLedgerOwner(rt, fmt.Sprintf("ident_owner_%d", i))}
			}
		}
		if rapid.Bool().Draw(rt, "fault_batch") {
			op.FaultB = true
		}
		if rapid.Bool().Draw(rt, "fault_put") {
			op.FaultPut = true
		}
	case "forget_settled":
		op.ID = rapidLedgerID(rt, "forget_id")
		if rapid.Bool().Draw(rt, "fault_batch") {
			op.FaultB = true
		}
	case "count":
		src := rapidDrawLedgerSource(rt, "count_src")
		op.Count = cardpolicy.LedgerCount{
			Source: src.Name, Category: src.Cat, Owner: rapidLedgerOwner(rt, "count_owner"),
			N: rapid.IntRange(-1, 3).Draw(rt, "count_n"), Held: rapid.IntRange(-1, 2).Draw(rt, "count_held"),
		}
		if rapid.Bool().Draw(rt, "fault_put") {
			op.FaultPut = true
		}
	case "mark_told":
		days := []string{"2026-12-19", "2026-12-20", "2026-12-21", "2026-12-22", "2026-12-28", "2026-12-29", "2026-12-30"}
		op.Day = days[rapid.IntRange(0, len(days)-1).Draw(rt, "told_day")]
		if rapid.Bool().Draw(rt, "fault_put") {
			op.FaultPut = true
		}
	case "restart":
	case "seed_legacy_pending":
		op.PendingID = rapidLedgerID(rt, "legacy_id")
		if op.PendingID == "" {
			op.PendingID = "ntf_legacy"
		}
		src := rapidDrawLedgerSource(rt, "legacy_src")
		op.PendSrc, op.PendOwner = src.Name, rapidLedgerOwner(rt, "legacy_owner")
		op.PendAt = at
		op.FaultPut = rapid.Bool().Draw(rt, "fault_put")
		op.FaultB = rapid.Bool().Draw(rt, "fault_batch")
	}
	return op, at
}

// rapidLedgerWitnessSeed builds the controlled seed used by the deterministic
// branch exercise.
func rapidLedgerWitnessSeed() rapidLedgerSeed {
	base := rapidLedgerBase()
	return rapidLedgerSeed{
		Days: map[string][]cardpolicy.LedgerCount{
			base.Format(rapidSpecLedgerDayFmt): {{
				Source: "notify_user", Category: 0, Owner: "owner-a", N: 2, Held: 1,
			}},
		},
		Pending: map[string]rapidLedgerWirePending{
			"ntf_a": {Source: "notify_scheduled", Owner: "owner-a", At: base},
			"ntf_b": {Source: "notify_user", Owner: "owner-b", At: base},
			"ntf_c": {Source: "secret_form", Owner: "owner-a", At: base},
		},
		Settled: map[string]time.Time{
			"ntf_a": base.Add(-time.Hour),
		},
		Told: "2026-12-19",
	}
}

// rapidLedgerExerciseBranches applies one operation for every generator branch
// on a controlled runner and records hits in the given map.
func rapidLedgerExerciseBranches(t *testing.T, r *rapidLedgerRunner) {
	t.Helper()
	base := rapidLedgerBase()
	delivered := rapidLedgerOutcomes()[0]
	oldHub := rapidLedgerOutcomes()[2]
	held := rapidLedgerOutcomes()[3]
	missed := rapidLedgerOutcomes()[6]
	queued := rapidLedgerOutcomes()[11]
	unknown := rapidLedgerOutcomes()[12]
	notOK := rapidLedgerOutcomes()[14]

	// Empty outbox batch and legacy pending fallback settlement.
	r.apply(rapidLedgerOp{Kind: "settle_outbox", At: base})
	r.apply(rapidLedgerOp{
		Kind: "settle_outbox", At: base,
		Results: []assistantwire.OutboxNotificationResult{{ID: "ntf_b", Result: delivered.Res}},
	})
	// Idempotent replay of the same ID.
	r.apply(rapidLedgerOp{
		Kind: "settle_outbox", At: base,
		Results: []assistantwire.OutboxNotificationResult{{ID: "ntf_b", Result: delivered.Res}},
	})
	// Outbox results that are skipped: empty ID, not OK, unknown, queued, no identity and no pending.
	r.apply(rapidLedgerOp{
		Kind: "settle_outbox", At: base,
		Results: []assistantwire.OutboxNotificationResult{
			{ID: "", Result: delivered.Res},
			{ID: "ntf_not_ok", Result: notOK.Res},
			{ID: "ntf_unknown", Result: unknown.Res},
			{ID: "ntf_queued", Result: queued.Res},
			{ID: "ntf_unseeded", Result: delivered.Res},
		},
	})
	// WithCards identity found, untagged source normalization and a held result.
	r.apply(rapidLedgerOp{
		Kind: "settle_outbox", At: base, HasIdent: true,
		Identity: map[string][2]string{"ntf_ident": {"", "owner-a"}, "ntf_held": {"decision_direction", "owner-b"}},
		Results: []assistantwire.OutboxNotificationResult{
			{ID: "ntf_ident", Result: delivered.Res},
			{ID: "ntf_held", Result: held.Res},
		},
	})
	// WithCards identity missing falls back to the pending book.
	r.apply(rapidLedgerOp{
		Kind: "settle_outbox", At: base, HasIdent: true,
		Identity: map[string][2]string{},
		Results:  []assistantwire.OutboxNotificationResult{{ID: "ntf_c", Result: held.Res}},
	})
	// Terminal removal without counting: a missed outcome deletes pending and
	// tombstones the ID; its later delivered replay cannot resurrect it.
	r.apply(rapidLedgerOp{
		Kind: "settle_outbox", At: base,
		Results: []assistantwire.OutboxNotificationResult{{ID: "ntf_a", Result: missed.Res}},
	})
	// Direct final result with a tombstoned ID is a no-op.
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base, Source: "notify_scheduled", Owner: "owner-a", ID: "ntf_a", Outcome: delivered,
	})
	// Direct empty-ID held and delivered, ignored missing, and old-hub compatibility.
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base, Source: "notify_user", Owner: "owner-a", Outcome: held,
	})
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base, Source: "", Owner: "owner-a", Outcome: oldHub,
	})
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base, Source: "notify_user", Owner: "owner-a", Outcome: missed,
	})
	// Direct queued with or without an ID never counts or settles.
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base, Source: "notify_user", Owner: "owner-a", ID: "", Outcome: queued,
	})
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base, Source: "notify_user", Owner: "owner-a", ID: "ntf_direct_skip", Outcome: queued,
	})
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base, Source: "notify_user", Owner: "owner-a", ID: "ntf_direct_skip", Outcome: unknown,
	})
	// Direct final with an ID counts once and tombstones.
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base, Source: "minutes_ready", Owner: "owner-a", ID: "ntf_direct_final", Outcome: delivered,
	})
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base, Source: "minutes_ready", Owner: "owner-a", ID: "ntf_direct_final", Outcome: held,
	})
	// Direct count succeeds while the sequential PutSetting fails: memory keeps
	// the delta and a later save carries it forward.
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base, Source: "notify_user", Owner: "owner-ret", Outcome: delivered, FaultPut: true,
	})
	// Repeated identical record with ID while batch save fails: direct retains
	// the occurrence in memory and tombstones; storage catches up on a later save.
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base, Source: "notify_user", Owner: "owner-direct-fail", ID: "ntf_direct_fail",
		Outcome: delivered, FaultB: true,
	})
	// Outbox batch failure rolls back memory and storage, then retry commits.
	r.apply(rapidLedgerOp{
		Kind: "seed_legacy_pending", At: base, PendingID: "ntf_retry", PendSrc: "notify_scheduled", PendOwner: "owner-a",
		PendAt: base,
	})
	r.apply(rapidLedgerOp{
		Kind: "settle_outbox", At: base, FaultB: true,
		Results: []assistantwire.OutboxNotificationResult{{ID: "ntf_retry", Result: delivered.Res}},
	})
	r.apply(rapidLedgerOp{
		Kind: "settle_outbox", At: base,
		Results: []assistantwire.OutboxNotificationResult{{ID: "ntf_retry", Result: delivered.Res}},
	})
	// ForgetSettled releases the tombstone; re-settling the same ID counts again.
	r.apply(rapidLedgerOp{Kind: "forget_settled", At: base, ID: "ntf_direct_final", FaultB: true})
	r.apply(rapidLedgerOp{Kind: "forget_settled", At: base, ID: ""})
	r.apply(rapidLedgerOp{Kind: "forget_settled", At: base, ID: "never_settled"})
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base, Source: "minutes_ready", Owner: "owner-a", ID: "ntf_direct_final", Outcome: delivered,
	})
	// TTL pruning: a tombstone older than eight days expires and a reused ID counts.
	r.apply(rapidLedgerOp{
		Kind: "record_direct", At: base.Add(rapidSpecPendingMaxAge + time.Hour), Source: "task_failed",
		Owner: "owner-a", ID: "ntf_direct_final", Outcome: delivered,
	})
	// Direct Count with positive, zero and negative deltas and day retention.
	r.apply(rapidLedgerOp{
		Kind: "count", At: base, Count: cardpolicy.LedgerCount{Source: "outbound_write", Category: 3, Owner: "owner-a", N: 2, Held: 1},
	})
	r.apply(rapidLedgerOp{
		Kind: "count", At: base, Count: cardpolicy.LedgerCount{Source: "outbound_write", Category: 3, Owner: "owner-a", N: 0, Held: 0},
	})
	// Told ordering and ReportDay: earlier day reports, equal/later does not.
	r.apply(rapidLedgerOp{Kind: "mark_told", At: base, Day: "2026-12-20", FaultPut: true})
	r.apply(rapidLedgerOp{Kind: "mark_told", At: base, Day: "2026-12-22"})
	r.apply(rapidLedgerOp{Kind: "restart", At: base})
	// Load after restart reads the latest persisted state, then reports the later day.
	r.probeCards("2026-12-28")
	r.probeReport("2026-12-28")
	r.probeReport("2026-12-19")
	r.probeReport("2026-12-30")
}

// rapidLedgerWitnesses runs the deterministic branch exercise for witness
// assertions and returns its dedicated hit map.
func rapidLedgerWitnesses(t *testing.T) map[string]int {
	t.Helper()
	witnessHits := map[string]int{}
	r := newRapidLedgerRunner(t, rapidLedgerWitnessSeed(), witnessHits)
	rapidLedgerExerciseBranches(t, r)
	return witnessHits
}

func TestRapidLedgerDifferentialReferenceModel(t *testing.T) {
	witnessHits := rapidLedgerWitnesses(t)
	require := []string{
		"op:record_direct", "op:settle_outbox", "op:forget_settled", "op:count", "op:mark_told",
		"op:restart", "op:seed_legacy_pending",
		"direct:queued_early", "direct:empty_id_held", "direct:empty_id_delivered", "direct:empty_id_ignored",
		"direct:id_queued_skip", "direct:id_unknown_skip", "direct:id_final",
		"outbox:empty_batch", "outbox:with_identity", "outbox:legacy_pending", "outbox:write_failure_rollback",
		"forget:empty_id", "forget:absent", "forget:present",
	}
	rapidRequireWitnessHits(t, witnessHits, require)
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		seed, base, cursor := rapidLedgerSeedFor(rt)
		r := newRapidLedgerRunner(t, seed, genHits)
		steps := rapid.IntRange(30, 50).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			op, at := rapidLedgerGenerateOp(rt, base, cursor)
			if op.Kind != "restart" && op.Kind != "seed_legacy_pending" {
				cursor = at
			}
			_, _ = r.apply(op)
		}
		// A final replay of the last settled projection after a restart checks
		// storage durability and determinism. This fixed cleanup restart does not
		// count as a drawn op: only restarts chosen by Draw record op:restart.
		discard := map[string]int{}
		gen := r.hits
		r.hits = discard
		r.apply(rapidLedgerOp{Kind: "restart", At: cursor})
		r.hits = gen
		r.probeCards(base.Format(rapidSpecLedgerDayFmt))
	})
	rapidRequireBranchHits(t, genHits, require)
}

func TestRapidLedgerTerminalNonResurrectionAndIdempotentRemoval(t *testing.T) {
	const baseDay = "2026-12-20"
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	type failer interface {
		Helper()
		Fatalf(format string, args ...any)
	}
	witnessHits := map[string]int{}
	genHits := map[string]int{}
	outcomes := rapidLedgerOutcomes()
	delivered := outcomes[0]
	run := func(fail failer, hits map[string]int, out rapidOutcome, src rapidLedgerSource, owner, id string, useDirect bool, at time.Time, replays [2]rapidOutcome) {
		fail.Helper()
		hits["outcome:"+out.Label]++
		if useDirect {
			hits["path:direct"]++
		} else {
			hits["path:outbox"]++
		}
		if out.Res.Queued {
			hits["terminal:queued_skipped"]++
		} else if out.Res.Unknown {
			hits["terminal:unknown_skipped"]++
		} else if !out.Res.OK && !useDirect {
			hits["terminal:not_ok_skipped"]++
		} else {
			hits["terminal:final"]++
		}
		// Two independent runs with a pending legacy entry for the ID.
		seed := rapidLedgerSeed{
			Pending: map[string]rapidLedgerWirePending{
				id: {Source: src.Name, Owner: owner, At: base},
			},
		}
		first := rapidLedgerRunner{
			t: t, st: seed.store(), l: &Ledger{}, m: newRapidRefModel(seed), ctx: context.Background(), hits: hits,
		}
		apply := func(r *rapidLedgerRunner, res assistantwire.NotifyResult) {
			if useDirect {
				r.l.RecordResult(r.ctx, r.st, at, src.Name, owner, id, res, nil)
				r.m.recordResult(r.st, at, src.Name, owner, id, res)
			} else {
				results := []assistantwire.OutboxNotificationResult{{ID: assistantwire.NotificationID(id), Result: res}}
				err := r.l.SettleOutbox(r.ctx, r.st, at, results, nil)
				wantErr := r.m.settle(r.st, at, results, nil, false, false)
				if (err != nil) != (wantErr != nil) {
					fail.Fatalf("settle error = %v, model = %v", err, wantErr)
				}
			}
		}
		final := !out.Res.Queued && !out.Res.Unknown && (useDirect || out.Res.OK)
		beforeRaw := rapidCanonicalStore(t, first.st)
		apply(&first, out.Res)
		afterFirst, _ := first.l.CardsOn(first.ctx, first.st, baseDay, nil)
		firstRaw := rapidCanonicalStore(t, first.st)
		if !final {
			// Non-final outcomes never claim the ID and never remove pending.
			hits["terminal:nonfinal_unchanged"]++
			if len(afterFirst) != 0 || firstRaw != beforeRaw {
				fail.Fatalf("non-final outcome %s changed state: rows=%+v", out.Label, afterFirst)
			}
			if p := rapidDecodeStore(t, first.st).Pending; len(p) != 1 {
				fail.Fatalf("non-final outcome %s removed pending: %+v", out.Label, p)
			}
			// Now settle finally and continue the idempotency checks.
			apply(&first, delivered.Res)
			afterFirst, _ = first.l.CardsOn(first.ctx, first.st, baseDay, nil)
			firstRaw = rapidCanonicalStore(t, first.st)
		}
		if len(first.m.mem.pending) != 0 || len(rapidDecodeStore(t, first.st).Pending) != 0 {
			fail.Fatalf("terminal final outcome left pending entries: mem=%v store=%v (outcome=%s)", first.m.mem.pending, rapidDecodeStore(t, first.st).Pending, out.Label)
		}
		// Every later replay of the same ID (any outcome) is an idempotent removal:
		// counts, pending and stored bytes never change, including after restart.
		for i := 0; i < 2; i++ {
			replay := replays[i]
			apply(&first, replay.Res)
			hits["replay:"+replay.Label]++
		}
		afterReplays, _ := first.l.CardsOn(first.ctx, first.st, baseDay, nil)
		if !reflect.DeepEqual(afterFirst, afterReplays) {
			fail.Fatalf("replay changed counts: first=%+v replays=%+v (outcome=%s replay path=%v)", afterFirst, afterReplays, out.Label, useDirect)
		}
		if got := rapidCanonicalStore(t, first.st); got != firstRaw {
			fail.Fatalf("replay changed storage:\nbefore:\n%s\nafter:\n%s", firstRaw, got)
		}
		// A restarted ledger reads the persisted state and still rejects the replay.
		restarted := &Ledger{}
		restarted.RecordResult(context.Background(), first.st, at.Add(time.Hour), src.Name, owner, id, delivered.Res, nil)
		afterRestart, _ := restarted.CardsOn(context.Background(), first.st, baseDay, nil)
		if !reflect.DeepEqual(afterFirst, afterRestart) {
			fail.Fatalf("restart replay changed counts: first=%+v restart=%+v", afterFirst, afterRestart)
		}
		// A fresh ledger with the same seed and the same commands is deterministic.
		second := rapidLedgerRunner{
			t: t, st: seed.store(), l: &Ledger{}, m: newRapidRefModel(seed), ctx: context.Background(), hits: hits,
		}
		if final {
			second.l.RecordResult(second.ctx, second.st, at, src.Name, owner, id, out.Res, nil)
			second.m.recordResult(second.st, at, src.Name, owner, id, out.Res)
		} else {
			second.l.RecordResult(second.ctx, second.st, at, src.Name, owner, id, out.Res, nil)
			second.m.recordResult(second.st, at, src.Name, owner, id, out.Res)
			second.l.RecordResult(second.ctx, second.st, at, src.Name, owner, id, delivered.Res, nil)
			second.m.recordResult(second.st, at, src.Name, owner, id, delivered.Res)
		}
		afterSecond, _ := second.l.CardsOn(second.ctx, second.st, baseDay, nil)
		if !reflect.DeepEqual(afterFirst, afterSecond) || rapidCanonicalStore(t, first.st) != rapidCanonicalStore(t, second.st) {
			fail.Fatalf("same sequence diverged: first=%+v second=%+v", afterFirst, afterSecond)
		}
	}
	witnessCases := []struct {
		out       rapidOutcome
		useDirect bool
		id        string
	}{
		{outcomes[0], true, "ntf_1"},
		{outcomes[3], false, "ntf_2"},
		{outcomes[6], false, "card:one"},
		{outcomes[11], true, "ntf_1"},
		{outcomes[12], false, "ntf_2"},
		{outcomes[14], false, "card:one"},
	}
	for _, c := range witnessCases {
		run(t, witnessHits, c.out, rapidLedgerSources[0], "owner-a", c.id, c.useDirect, base, [2]rapidOutcome{delivered, outcomes[3]})
	}
	required := []string{
		"path:direct", "path:outbox", "terminal:queued_skipped", "terminal:unknown_skipped",
		"terminal:not_ok_skipped", "terminal:final",
		"outcome:delivered_one", "outcome:held_zero", "outcome:missed_no_device",
		"outcome:queued", "outcome:unknown", "outcome:not_ok",
	}
	rapidRequireWitnessHits(t, witnessHits, required)
	rapid.Check(t, func(rt *rapid.T) {
		runs := rapid.IntRange(8, 16).Draw(rt, "runs")
		for i := 0; i < runs; i++ {
			lb := func(name string) string { return fmt.Sprintf(name+"_%d", i) }
			out := outcomes[rapid.IntRange(0, len(outcomes)-1).Draw(rt, lb("outcome"))]
			src := rapidLedgerSources[rapid.IntRange(0, len(rapidLedgerSources)-1).Draw(rt, lb("src"))]
			owner := rapidLedgerOwner(rt, lb("owner"))
			id := []string{"ntf_1", "ntf_2", "card:one"}[rapid.IntRange(0, 2).Draw(rt, lb("id"))]
			useDirect := rapid.Bool().Draw(rt, lb("direct"))
			at := rapidLedgerAt(base, rapid.IntRange(0, 120).Draw(rt, lb("at")))
			replays := [2]rapidOutcome{
				outcomes[rapid.IntRange(0, len(outcomes)-1).Draw(rt, lb("replay_0"))],
				outcomes[rapid.IntRange(0, len(outcomes)-1).Draw(rt, lb("replay_1"))],
			}
			run(rt, genHits, out, src, owner, id, useDirect, at, replays)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

func TestRapidLedgerReadOnlyProjectionAndToldOrdering(t *testing.T) {
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		day := []string{"2026-12-19", "2026-12-20", "2026-12-21"}[rapid.IntRange(0, 2).Draw(rt, "day")]
		told := []string{"", "2026-12-19", "2026-12-20", "2026-12-21"}[rapid.IntRange(0, 3).Draw(rt, "told")]
		src := rapidLedgerSources[rapid.IntRange(0, len(rapidLedgerSources)-1).Draw(rt, "src")]
		owner := rapidLedgerOwner(rt, "owner")
		n := rapid.IntRange(0, 5).Draw(rt, "n")
		held := rapid.IntRange(0, 3).Draw(rt, "held")
		seed := rapidLedgerSeed{
			Days: map[string][]cardpolicy.LedgerCount{
				day: {{Source: src.Name, Category: src.Cat, Owner: owner, N: n, Held: held}},
			},
			Told: told,
		}
		st := seed.store()
		l := &Ledger{}
		before := rapidCanonicalStore(t, st)
		rows, ok := l.CardsOn(context.Background(), st, day, nil)
		if ok && len(rows) == 1 && rows[0].Source == src.Name && rows[0].Owner == owner && rows[0].N == n && rows[0].Held == held && rows[0].Category == src.Cat {
			genHits["cards_on_ok"]++
		} else {
			rt.Fatalf("CardsOn(%q) = %+v, want one row for %s/%s (ok=%v)", day, rows, src.Name, owner, ok)
		}
		// Mutating the returned projection must not mutate the ledger or store.
		rows[0].N += 99
		rows[0].Held += 99
		again, ok := l.CardsOn(context.Background(), st, day, nil)
		if ok && len(again) == 1 && again[0].N == n && again[0].Held == held {
			genHits["cards_isolated"]++
		} else {
			rt.Fatalf("CardsOn projection aliases ledger state: %+v", again)
		}
		if got := rapidCanonicalStore(t, st); got == before {
			genHits["cards_read_only"]++
		} else {
			rt.Fatalf("read-only CardsOn changed storage:\nbefore:\n%s\nafter:\n%s", before, got)
		}

		// ReportDay is false when told >= day and true otherwise; its rows are
		// defensive copies and it never marks the day told.
		rep, repOK := l.ReportDay(context.Background(), st, day, nil)
		wantReport := told < day
		if repOK != wantReport {
			rt.Fatalf("ReportDay(%q) told=%q ok=%v, want %v", day, told, repOK, wantReport)
		}
		if wantReport {
			if len(rep) == 1 && rep[0].N == n {
				genHits["report_pending"]++
			} else {
				rt.Fatalf("ReportDay rows = %+v", rep)
			}
			rep[0].N += 7
			rep2, rep2OK := l.ReportDay(context.Background(), st, day, nil)
			if rep2OK && len(rep2) == 1 && rep2[0].N == n {
				genHits["report_isolated"]++
			} else {
				rt.Fatalf("ReportDay projection aliases ledger state: %+v", rep2)
			}
		} else {
			if len(rep) == 0 {
				genHits["report_already_told"]++
			} else {
				rt.Fatalf("ReportDay false returned rows %+v", rep)
			}
		}
		if got := rapidCanonicalStore(t, st); got == before {
			genHits["report_read_only"]++
		} else {
			rt.Fatalf("read-only ReportDay changed storage:\nbefore:\n%s\nafter:\n%s", before, got)
		}

		// MarkTold advances spoken state even if the store write fails; a later
		// successful MarkTold persists it, and ReportDay follows.
		st.faultPut = true
		l.MarkTold(context.Background(), st, "2026-12-21", nil)
		if got := rapidCanonicalStore(t, st); got == before {
			if _, failOK := l.ReportDay(context.Background(), st, "2026-12-21", nil); !failOK {
				genHits["mark_told_failed_kept_memory"]++
			} else {
				rt.Fatalf("ReportDay after in-memory MarkTold should be false")
			}
		} else {
			rt.Fatalf("failed MarkTold wrote storage")
		}
		st.faultPut = false
		l.MarkTold(context.Background(), st, "2026-12-21", nil)
		if got := rapidDecodeStore(t, st).Told; got == "2026-12-21" {
			if _, beforeOK := l.ReportDay(context.Background(), st, "2026-12-20", nil); !beforeOK {
				genHits["mark_told_persisted"]++
			} else {
				rt.Fatalf("ReportDay before told day should be false")
			}
		} else {
			rt.Fatalf("stored told = %q, want 2026-12-21", got)
		}
	})
	rapidRequireBranchHits(t, genHits, []string{
		"cards_on_ok", "cards_isolated", "cards_read_only", "report_pending", "report_already_told",
		"report_isolated", "report_read_only", "mark_told_failed_kept_memory", "mark_told_persisted",
	})
}

func TestRapidLedgerTombstoneTTLBoundary(t *testing.T) {
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		at := rapidLedgerAt(base, rapid.IntRange(0, 10*24*60).Draw(rt, "at"))
		n := rapid.IntRange(0, 5).Draw(rt, "entries")
		settled := map[string]time.Time{}
		oracle := map[string]time.Time{}
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("id_%d", i)
			// Place timestamps around the eight-day TTL boundary, including zero.
			choices := []time.Duration{
				rapidSpecPendingMaxAge - time.Second, rapidSpecPendingMaxAge,
				rapidSpecPendingMaxAge + time.Second, rapidSpecPendingMaxAge + 36*time.Hour, time.Hour,
			}
			ts := at.Add(-choices[rapid.IntRange(0, len(choices)-1).Draw(rt, fmt.Sprintf("age_%d", i))])
			if rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("zero_%d", i)) == 0 {
				ts = time.Time{}
			}
			settled[id] = ts
			oracle[id] = ts
		}
		gotRemoved := pruneSettled(settled, at)
		wantRemoved := rapidSpecPruneSettled(oracle, at)
		if gotRemoved != wantRemoved {
			rt.Fatalf("pruneSettled removed=%v, oracle=%v (at=%v)", gotRemoved, wantRemoved, at)
		}
		if !reflect.DeepEqual(settled, oracle) {
			rt.Fatalf("pruneSettled result = %v, oracle = %v (at=%v)", settled, oracle, at)
		}
		// A young tombstone must survive; an expired non-zero tombstone must go;
		// zero timestamps are never aged out.
		cutoff := at.Add(-rapidSpecPendingMaxAge)
		for id, ts := range oracle {
			if _, ok := settled[id]; ok && !ts.IsZero() && ts.Before(cutoff) {
				rt.Fatalf("expired tombstone %q survived pruneSettled", id)
			}
		}
		if gotRemoved {
			genHits["prune_removed_some"]++
			genHits["prune_removed_true"]++
		} else {
			genHits["prune_removed_none"]++
			genHits["prune_removed_false"]++
		}
	})
	rapidRequireBranchHits(t, genHits, []string{"prune_removed_some", "prune_removed_none", "prune_removed_true", "prune_removed_false"})
}

func TestRapidLedgerTombstoneHighWaterTrim(t *testing.T) {
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		extra := rapid.IntRange(1, 6).Draw(rt, "extra")
		historical := rapid.IntRange(1, 12).Draw(rt, "historical")
		recent := rapid.IntRange(0, 5).Draw(rt, "recent")
		total := rapidSpecHighWater + extra
		if historical > total {
			historical = total
		}
		recentCount := total - historical
		settled := make(map[string]time.Time, total+recent)
		// Entries inside the replay window must never be evicted.
		for i := 0; i < recentCount; i++ {
			settled[fmt.Sprintf("recent_%d", i)] = at.Add(-rapidSpecReplayWindow + time.Duration(i+1)*time.Second)
		}
		// Entries older than the replay window are the only eviction candidates,
		// oldest first with ascending IDs as the deterministic tie-break.
		for i := 0; i < historical; i++ {
			settled[fmt.Sprintf("hist_%d", i)] = at.Add(-rapidSpecReplayWindow - time.Duration(historical-i)*time.Second)
		}
		for i := 0; i < recent; i++ {
			settled[fmt.Sprintf("edge_%d", i)] = at.Add(-rapidSpecReplayWindow)
		}
		initial := len(settled)
		excess := initial - rapidSpecHighWater
		remove := min(excess, historical)
		wantChanged := remove > 0
		gotChanged := pruneSettled(settled, at)
		if gotChanged != wantChanged {
			rt.Fatalf("pruneSettled changed=%v, want %v (initial=%d excess=%d historical=%d)", gotChanged, wantChanged, initial, excess, historical)
		}
		if want := initial - remove; len(settled) != want {
			rt.Fatalf("pruneSettled left %d tombstones, want %d (initial=%d excess=%d historical=%d)", len(settled), want, initial, excess, historical)
		}
		for i := 0; i < historical; i++ {
			id := fmt.Sprintf("hist_%d", i)
			_, survived := settled[id]
			wantSurvived := i >= remove
			if survived != wantSurvived {
				rt.Fatalf("historical tombstone %s survived=%v, want %v (remove=%d historical=%d)", id, survived, wantSurvived, remove, historical)
			}
		}
		for i := 0; i < recent; i++ {
			if _, ok := settled[fmt.Sprintf("edge_%d", i)]; !ok {
				rt.Fatalf("tombstone at replay-window edge was evicted")
			}
		}
		sample := []int{0, recentCount / 2, recentCount - 1}
		for _, i := range sample {
			if i < 0 || i >= recentCount {
				continue
			}
			if _, ok := settled[fmt.Sprintf("recent_%d", i)]; !ok {
				rt.Fatalf("recent tombstone recent_%d was evicted", i)
			}
		}
		if remove == excess && excess > 0 {
			genHits["high_water_trimmed_to_cap"]++
		}
		if remove < excess {
			genHits["high_water_short_history"]++
		}
		if remove == historical && historical > 0 {
			genHits["high_water_all_history_removed"]++
		}
	})
	rapidRequireBranchHits(t, genHits, []string{"high_water_trimmed_to_cap", "high_water_short_history"})
}

// A store that only implements Store (not batchSettingsStore) must fail closed:
// outbox settlement returns an error and changes neither memory nor storage.
func TestRapidLedgerNonAtomicStoreFailsClosed(t *testing.T) {
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		idx := rapid.IntRange(0, len(rapidLedgerOutcomes())-1).Draw(rt, "outcome")
		out := rapidLedgerOutcomes()[idx]
		src := rapidLedgerSources[rapid.IntRange(0, len(rapidLedgerSources)-1).Draw(rt, "src")]
		owner := rapidLedgerOwner(rt, "owner")
		id := []string{"ntf_atomic", "card:atomic"}[rapid.IntRange(0, 1).Draw(rt, "id")]
		at := rapidLedgerAt(base, rapid.IntRange(0, 240).Draw(rt, "at"))
		seed := rapidLedgerSeed{
			Pending: map[string]rapidLedgerWirePending{
				id: {Source: src.Name, Owner: owner, At: base},
			},
		}
		store := seed.store()
		nonAtomic := &rapidLedgerNonAtomicStore{rapidLedgerStore: store}
		l := &Ledger{}
		before := rapidCanonicalStore(t, store)
		err := l.SettleOutboxWithCards(context.Background(), nonAtomic, at,
			[]assistantwire.OutboxNotificationResult{{ID: assistantwire.NotificationID(id), Result: out.Res}},
			func(string) (string, string, bool) { return src.Name, owner, true }, nil)
		// Queued/unknown/!OK results change nothing and succeed; final outcomes
		// require atomic settings and fail without touching memory or storage.
		final := out.Res.OK && !out.Res.Unknown && !out.Res.Queued
		if final {
			genHits["non_atomic_final"]++
			if err == nil {
				rt.Fatalf("non-atomic settlement of %s returned nil, want error", out.Label)
			}
			rows, ok := l.CardsOn(context.Background(), nonAtomic, base.Format(rapidSpecLedgerDayFmt), nil)
			if !ok || len(rows) != 0 {
				rt.Fatalf("failed non-atomic settlement changed memory: %+v ok=%v", rows, ok)
			}
			if got := rapidCanonicalStore(t, store); got != before {
				rt.Fatalf("failed non-atomic settlement changed storage")
			}
			if p := rapidDecodeStore(t, store).Pending; len(p) != 1 {
				rt.Fatalf("failed non-atomic settlement removed pending: %+v", p)
			}
		} else {
			genHits["non_atomic_skipped"]++
			if err != nil {
				rt.Fatalf("non-final settlement returned error: %v", err)
			}
			if got := rapidCanonicalStore(t, store); got != before {
				rt.Fatalf("non-final settlement changed storage")
			}
		}
	})
	rapidRequireBranchHits(t, genHits, []string{"non_atomic_final", "non_atomic_skipped"})
}

// rapidLedgerNonAtomicStore exposes only Store, never batchSettingsStore.
type rapidLedgerNonAtomicStore struct {
	rapidLedgerStore *rapidLedgerStore
}

func (s *rapidLedgerNonAtomicStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	return s.rapidLedgerStore.Setting(ctx, key, out)
}

func (s *rapidLedgerNonAtomicStore) PutSetting(ctx context.Context, key string, v any) error {
	return s.rapidLedgerStore.PutSetting(ctx, key, v)
}

func TestRapidLedgerForgetSettledReleaseBoundaries(t *testing.T) {
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		id := []string{"", "ntf_present", "card:task-failed:todo1", "ntf_absent"}[rapid.IntRange(0, 3).Draw(rt, "id")]
		settledAt := rapidLedgerAt(base, rapid.IntRange(-240, 0).Draw(rt, "settled_at"))
		faultBatch := rapid.Bool().Draw(rt, "fault_batch")
		seed := rapidLedgerSeed{
			Pending: map[string]rapidLedgerWirePending{
				"card:task-failed:other": {Source: "task_failed", Owner: "owner-a", At: base},
				"ntf_present":            {Source: "notify_user", Owner: "owner-a", At: base},
			},
			Settled: map[string]time.Time{
				"ntf_present":            settledAt,
				"card:task-failed:todo1": settledAt,
			},
			Days: map[string][]cardpolicy.LedgerCount{
				base.Format(rapidSpecLedgerDayFmt): {{Source: "notify_user", Category: 0, Owner: "owner-a", N: 1}},
			},
		}
		store := seed.store()
		store.faultBatch = faultBatch
		l := &Ledger{}
		l.ForgetSettled(store, id, nil)
		// Pending metadata is never touched by ForgetSettled, including for the
		// released ID and the unrelated pending entry.
		if p := rapidDecodeStore(t, store).Pending; len(p) != 2 {
			rt.Fatalf("ForgetSettled(%q) touched pending: %+v", id, p)
		}
		rows, ok := l.CardsOn(context.Background(), store, base.Format(rapidSpecLedgerDayFmt), nil)
		if !ok || len(rows) != 1 || rows[0].N != 1 {
			rt.Fatalf("ForgetSettled(%q) touched counts: %+v ok=%v", id, rows, ok)
		}
		if id == "ntf_present" || id == "card:task-failed:todo1" {
			if faultBatch {
				genHits["forget_present_failed_write"]++
				if _, exists := rapidDecodeStore(t, store).Settled[id]; !exists {
					rt.Fatalf("failed ForgetSettled(%q) removed stored tombstone", id)
				}
				// In memory the release is kept and a later successful save persists it.
				store.faultBatch = false
				l.MarkTold(context.Background(), store, "2026-12-20", nil)
			}
			// Re-settling the released ID counts once more.
			delivered := assistantwire.NotifyResult{OK: true, Devices: rapidIntPtr(1)}
			err := l.SettleOutboxWithCards(context.Background(), store, base,
				[]assistantwire.OutboxNotificationResult{{ID: assistantwire.NotificationID(id), Result: delivered}},
				func(string) (string, string, bool) { return "notify_user", "owner-a", true }, nil)
			if err != nil {
				rt.Fatalf("re-settle after release: %v", err)
			}
			rows, _ := l.CardsOn(context.Background(), store, base.Format(rapidSpecLedgerDayFmt), nil)
			if len(rows) != 1 || rows[0].N != 2 {
				rt.Fatalf("re-settle after ForgetSettled(%q) rows = %+v, want N=2", id, rows)
			}
			// A second settle is idempotent.
			if err := l.SettleOutboxWithCards(context.Background(), store, base,
				[]assistantwire.OutboxNotificationResult{{ID: assistantwire.NotificationID(id), Result: delivered}},
				func(string) (string, string, bool) { return "notify_user", "owner-a", true }, nil); err != nil {
				rt.Fatalf("duplicate settle after release: %v", err)
			}
			rows, _ = l.CardsOn(context.Background(), store, base.Format(rapidSpecLedgerDayFmt), nil)
			if len(rows) != 1 || rows[0].N != 2 {
				rt.Fatalf("duplicate settle after release rows = %+v, want N=2", rows)
			}
			genHits["forget_released_and_recounted"]++
		} else if id == "" {
			genHits["forget_empty_noop"]++
			if store.batchCalls != 0 {
				rt.Fatalf("ForgetSettled(\"\") wrote store")
			}
		} else {
			genHits["forget_absent_noop"]++
			if store.batchCalls != 0 {
				rt.Fatalf("ForgetSettled(absent) wrote store")
			}
		}
	})
	rapidRequireBranchHits(t, genHits, []string{"forget_released_and_recounted", "forget_empty_noop", "forget_absent_noop", "forget_present_failed_write"})
}

func TestRapidLedgerMultiDayRetentionAndOrdering(t *testing.T) {
	days := []string{"2026-12-12", "2026-12-18", "2026-12-19", "2026-12-20", "2026-12-27", "2026-12-28", "2026-12-29"}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	witnessHits := map[string]int{}
	wseed := rapidLedgerSeed{Days: map[string][]cardpolicy.LedgerCount{}, Pending: map[string]rapidLedgerWirePending{}, Settled: map[string]time.Time{}}
	wstore := wseed.store()
	wl := &Ledger{}
	wmodel := newRapidRefModel(wseed)
	// Deterministic seven-day matrix at every retention boundary offset.
	for i, offset := range []int{0, 24 * 60, 7 * 24 * 60, 8 * 24 * 60, 8*24*60 + 60, 9 * 24 * 60} {
		at := base.Add(time.Duration(offset) * time.Minute)
		src := rapidLedgerSources[i%len(rapidLedgerSources)]
		c := cardpolicy.LedgerCount{Source: src.Name, Category: src.Cat, Owner: "owner-a", N: 1, Held: i % 2}
		wl.Count(context.Background(), wstore, at, c, nil)
		wmodel.count(wstore, at, c)
		for _, day := range days {
			got, ok := wl.CardsOn(context.Background(), wstore, day, nil)
			want, _ := wmodel.cardsOn(day)
			if !ok {
				t.Fatalf("witness CardsOn(%q) failed", day)
			}
			rapidCanonicalRows(got)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("witness day %q after Count(%v,%s,%d): got %+v, model %+v", day, at, src.Name, offset, got, want)
			}
			if len(got) > 0 {
				witnessHits["day_retained:"+day]++
			} else {
				witnessHits["day_empty:"+day]++
			}
		}
	}
	rapidRequireWitnessHits(t, witnessHits, []string{
		"day_retained:2026-12-20", "day_retained:2026-12-27", "day_empty:2026-12-12",
	})

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		// Move across the eight-day retention edge: days exactly eight days old
		// stay, older days are dropped.
		opCount := rapid.IntRange(1, 5).Draw(rt, "op_count")
		srcs := make([]rapidLedgerSource, opCount)
		for i := range srcs {
			srcs[i] = rapidLedgerSources[rapid.IntRange(0, len(rapidLedgerSources)-1).Draw(rt, fmt.Sprintf("src_%d", i))]
		}
		seed := rapidLedgerSeed{Days: map[string][]cardpolicy.LedgerCount{}, Pending: map[string]rapidLedgerWirePending{}, Settled: map[string]time.Time{}}
		store := seed.store()
		l := &Ledger{}
		model := newRapidRefModel(seed)
		for i, src := range srcs {
			offset := []int{0, 24 * 60, 7 * 24 * 60, 8 * 24 * 60, 8*24*60 + 60, 9 * 24 * 60}[rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("offset_%d", i))]
			at := base.Add(time.Duration(offset) * time.Minute)
			c := cardpolicy.LedgerCount{Source: src.Name, Category: src.Cat, Owner: "owner-a", N: 1, Held: i % 2}
			l.Count(context.Background(), store, at, c, nil)
			model.count(store, at, c)
			day := days[rapid.IntRange(0, len(days)-1).Draw(rt, fmt.Sprintf("day_%d", i))]
			got, ok := l.CardsOn(context.Background(), store, day, nil)
			want, _ := model.cardsOn(day)
			if !ok {
				rt.Fatalf("CardsOn(%q) failed", day)
			}
			rapidCanonicalRows(got)
			if !reflect.DeepEqual(got, want) {
				rt.Fatalf("day %q after Count(%v,%s,%d): got %+v, model %+v", day, at, src.Name, offset, got, want)
			}
			if len(got) > 0 {
				genHits["day_retained:"+day]++
			} else {
				genHits["day_empty:"+day]++
			}
		}
	})
	rapidRequireBranchHits(t, genHits, []string{
		"day_retained:2026-12-20", "day_retained:2026-12-27",
	})
}
