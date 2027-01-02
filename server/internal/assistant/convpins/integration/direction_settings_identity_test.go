package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/entrysources"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/triage"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// handedOver is a manager whose directions changed hands, and the seats they left:
//
//	direction x        x began it, y leads it now
//	direction <own>    x leads it since (own is the id its seat gave it)
//	direction d        d began it, c leads it now
//	direction c        c led it last, and leads d instead: nobody stands for it
//
// Everything under test stores x, own, d and c, and shows y, x and c. Shown as it is stored, c would be the setting of
// direction d at the next save; read by conversation, x would be that of the direction x leads now.
type handedOver struct {
	*testing.T
	store    *repositorystore.Store
	observer *pgx.Conn
	svc      *assistant.Service
	host     *node
	own      string
}

func handOverDirections(t *testing.T, sessions ...string) *handedOver {
	t.Helper()
	store, observer, _ := postgres(t)
	seedSessionProfile(t, store, "x", "d", "c")
	for _, lead := range []string{"x", "d", "c"} {
		ensureSeat(t, observer, lead)
	}
	handOverExisting(t, observer, "x", "y", "x", "x")
	if _, err := observer.Exec(t.Context(), `UPDATE assistant_supervisors SET ended_at=now() WHERE conversation_id='c'`); err != nil {
		t.Fatal(err)
	}
	handOverExisting(t, observer, "d", "c", "d")
	seedSessionProfile(t, store, "y", "x", "c")
	h := &handedOver{T: t, store: store, observer: observer}
	if err := observer.QueryRow(t.Context(), `SELECT 'dir_seat_'||max(seat_id) FROM assistant_supervisors WHERE conversation_id='x'`).Scan(&h.own); err != nil {
		t.Fatal(err)
	}
	h.open(sessions...)
	return h
}

func (h *handedOver) open(sessions ...string) {
	h.host = &node{Node: g.Inventory("mac", g.Main)}
	h.host.Rows = []proto.Session{idleAssistant("main-0001"), idleAssistant("x"), idleAssistant("y"), idleAssistant("c")}
	for _, id := range sessions {
		h.host.Rows = append(h.host.Rows, idleAssistant(id))
	}
	h.svc = assistant.New(assistant.Options{Store: func() assistant.Store { return h.store }, Hub: g.ObservedHub{Hub: h.host}, Devices: h.host.Fleet(), Modules: []modapi.Module{}})
}

// unreadable makes the takeovers contradict the seats, and the manager read them anew.
func (h *handedOver) unreadable() {
	h.Helper()
	if _, err := h.observer.Exec(h.Context(), `UPDATE assistant_direction_successions SET direction_id='elsewhere'`); err != nil {
		h.Fatal(err)
	}
	h.open()
}

func (h *handedOver) http(method, path, body string, status int) map[string]any {
	h.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(w.RoleHeader, "full")
	rec := httptest.NewRecorder()
	h.svc.ServeHTTP(rec, req)
	if rec.Code != status {
		h.Fatalf("%s %s: %d %.300s, want %d", method, path, rec.Code, rec.Body, status)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

// get is what persona_settings reads under key: its JSON.
func (h *handedOver) get(key string) (string, bool) {
	h.Helper()
	out := h.svc.Tool(h.Context(), assistant.ToolCall{Name: "persona_settings", MachineID: "mac", SessionID: "main-0001",
		Arguments: json.RawMessage(`{"action":"get","key":"` + key + `"}`)})
	return out.Content[0].Text, !out.IsError
}

// set has the owner approve value under key, doing meanwhile before the approval; it answers the card shown.
func (h *handedOver) set(key, value string, meanwhile func()) (proto.Interaction, string) {
	h.Helper()
	ctx, cancel := context.WithTimeout(h.Context(), 20*time.Second)
	defer cancel()
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- h.svc.Tool(ctx, assistant.ToolCall{Name: "persona_settings", MachineID: "mac", SessionID: "main-0001",
			Arguments: json.RawMessage(`{"action":"set","key":"` + key + `","value":` + value + `}`)})
	}()
	select {
	case card := <-h.host.Cards:
		if meanwhile != nil {
			meanwhile()
		}
		_, _ = h.svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":true}`)})
		out := <-done
		return card, out.Content[0].Text
	case out := <-done:
		return proto.Interaction{}, out.Content[0].Text
	case <-ctx.Done():
		h.Fatal(ctx.Err())
	}
	panic("unreachable")
}

func (h *handedOver) stored(key string) map[string]any {
	h.Helper()
	return g.Read[map[string]any](h.T, h.store, key)
}

func (h *handedOver) want(what string, got, want any) {
	h.Helper()
	if a, b := g.JSON(h.T, got), g.JSON(h.T, want); a != b {
		h.Errorf("%s: got %s, want %s", what, a, b)
	}
}

// jsonOf is the JSON document in a tool's answer.
func (h *handedOver) jsonOf(text string) map[string]any {
	h.Helper()
	start := strings.Index(text, "{")
	if start < 0 {
		h.Fatalf("no document in %q", text)
	}
	var out map[string]any
	if err := json.NewDecoder(strings.NewReader(text[start:])).Decode(&out); err != nil {
		h.Fatalf("%v in %q", err, text)
	}
	return out
}

type byDirection = map[string]any

// The caps the owner reads and saves again stay with their directions, and the one nobody stands for is not shown.
func TestDirectionCapsComeBackWhereTheyWere(t *testing.T) {
	const key, field = "assistant.admission", "direction_cap_by_direction"
	h := handOverDirections(t)
	before := byDirection{"x": 1, h.own: 2, "d": 3, "c": 4, "Release team": 5}
	shown, after := byDirection{"y": 1, "x": 2, "c": 3, "Release team": 5}, byDirection{"x": 1, h.own: 2, "d": 3, "Release team": 5}
	g.Put(t, h.store, key, byDirection{field: before})

	text, ok := h.get(key)
	if !ok {
		t.Fatal(text)
	}
	h.want("persona_settings get", h.jsonOf(text)[field], shown)
	view := h.http("GET", "/api/v1/assistant/admission", "", 200)
	h.want("GET", view["settings"].(map[string]any)[field], shown)

	settings := view["settings"].(map[string]any)
	settings["enabled"] = true
	body := g.JSON(t, map[string]any{"expected_revision": view["revision"], "settings": settings})
	h.want("the answer of PUT", h.http("PUT", "/api/v1/assistant/admission", body, 200)["settings"].(map[string]any)[field], shown)
	h.want("stored after PUT", h.stored(key)[field], after)

	h.http("PUT", "/api/v1/assistant/admission", `{"expected_revision":1,"settings":{"`+field+`":{"d":1,"c":2}}}`, 400)

	// The line of a direction that changes hands is its next lead's at once, and not the former one's.
	handOverExisting(t, h.observer, "y", "z", "x", "y")
	h.http("PUT", "/api/v1/assistant/directions/y/name", `{"name":"Renamed"}`, 200)
	view = h.http("GET", "/api/v1/assistant/admission", "", 200)
	h.want("after another handoff", view["settings"].(map[string]any)[field], byDirection{"z": 1, "x": 2, "c": 3, "Release team": 5})
}

// A card names a direction by who leads it. When that conversation leads another by the time the owner approves, the
// approval is for neither: nothing is saved.
func TestDirectionSettingApprovedAcrossAHandoff(t *testing.T) {
	for key, value := range map[string]string{
		"assistant.admission":        `{"direction_cap_by_direction":{"y":1}}`,
		"assistant.review_slot_gate": `{"mode":"off","directions":{"y":"enforce"}}`,
		"assistant.rulebooks":        `[{"slug":"team","title":"Team","audience":{"roles":["leader:y"]}}]`,
	} {
		t.Run(key, func(t *testing.T) {
			h := handOverDirections(t)
			_, text := h.set(key, value, func() {
				handOverExisting(t, h.observer, "y", "z", "x", "y")                             // y leads a direction of its own from here
				h.http("PUT", "/api/v1/assistant/directions/y/name", `{"name":"Renamed"}`, 200) // a write to the directions has the seats read again
			})
			if !strings.Contains(text, "Nothing was applied") {
				t.Errorf("approved for the direction y leads now: %s", text)
			}
		})
	}
}

// An enforced direction stays enforced through a read and a save, for whoever leads it.
func TestReviewGateComesBackWhereItWas(t *testing.T) {
	const key = "assistant.review_slot_gate"
	h := handOverDirections(t)
	g.Put(t, h.store, key, byDirection{"mode": "off", "directions": byDirection{"x": "enforce", h.own: "off", "d": "shadow", "c": "enforce"}})
	text, ok := h.get(key)
	if !ok {
		t.Fatal(text)
	}
	shown := h.jsonOf(text)
	h.want("persona_settings get", shown["directions"], byDirection{"y": "enforce", "x": "off", "c": "shadow"})

	shown["mode"] = "shadow"
	card, text := h.set(key, g.JSON(t, shown), nil)
	h.want("stored", h.stored(key), byDirection{"mode": "shadow", "directions": byDirection{"x": "enforce", h.own: "off", "d": "shadow"}})
	if preview := g.JSON(t, card); strings.Contains(preview, h.own) {
		t.Errorf("the card shows the id a direction keeps: %s (%s)", preview, text)
	}
}

// A rulebook's roles by direction come back where they were, and one whose only reader is a direction nobody stands for
// is read by nobody, never by everyone.
func TestRulebookRolesComeBackWhereTheyWere(t *testing.T) {
	h := handOverDirections(t)
	books := []any{
		byDirection{"slug": "team", "title": "Team", "audience": byDirection{"roles": []string{"leader:x", "leader:" + h.own, "leader:c", "leader:d", "leader:garden"}},
			"writers": byDirection{"roles": []string{"main", "leader:x"}}},
		byDirection{"slug": "gone", "title": "Gone", "audience": byDirection{"roles": []string{"leader:c"}}},
	}
	profile := g.Read[map[string]any](t, h.store, "assistant")
	profile["rulebooks"] = books
	g.Put(t, h.store, "assistant", profile)
	h.open()

	roles := func(books any, i int, who string) any {
		t.Helper()
		return books.([]any)[i].(map[string]any)[who].(map[string]any)["roles"]
	}
	read := func() []any {
		t.Helper()
		text, ok := h.get("assistant.rulebooks")
		if !ok {
			t.Fatal(text)
		}
		var books []any
		if err := json.NewDecoder(strings.NewReader(text[strings.Index(text, "["):])).Decode(&books); err != nil {
			t.Fatalf("%v in %q", err, text)
		}
		return books
	}
	shown := read()
	h.want("audience", roles(shown, 0, "audience"), []string{"leader:y", "leader:x", "leader:c", "leader:garden"})
	h.want("writers", roles(shown, 0, "writers"), []string{"main", "leader:y"})
	if left, _ := roles(shown, 1, "audience").([]any); len(left) != 0 {
		t.Errorf("%v reads the rulebook of a direction nobody stands for", left)
	}
	shown[0].(map[string]any)["title"] = "The team"
	h.set("assistant.rulebooks", g.JSON(t, shown), nil)
	h.want("stored", roles(h.stored("assistant")["rulebooks"], 0, "audience"), []string{"leader:x", "leader:" + h.own, "leader:d", "leader:garden"})
}

// The start defaults stay with their directions on every route that reads or writes them. A rule whose only direction
// nobody stands for is neither shown nor applied: without its direction it would fit every task.
func TestStartDefaultsComeBackWhereTheyWere(t *testing.T) {
	const route, profileRoute = "/api/v1/assistant/start-defaults", "/api/v1/assistant"
	h := handOverDirections(t)
	rule := func(effort string, directions ...string) any {
		return byDirection{"applies_when": byDirection{"directions": directions}, "then": byDirection{"effort": effort}}
	}
	store := func(rules ...any) {
		t.Helper()
		profile := g.Read[map[string]any](t, h.store, "assistant")
		profile["start_defaults"] = byDirection{"by": "owner", "rules": rules}
		g.Put(t, h.store, "assistant", profile)
		h.open()
	}
	matches := func(policy any) (out []any) {
		t.Helper()
		if policy == nil {
			return nil
		}
		for _, r := range policy.(map[string]any)["rules"].([]any) {
			out = append(out, r.(map[string]any)["applies_when"].(map[string]any)["directions"])
		}
		return out
	}
	shown, kept := [][]string{{"y"}, {"x"}, {"c"}}, [][]string{{"x"}, {h.own}, {"d"}}
	store(rule("low", "c"), rule("max", "x"), rule("high", h.own), rule("medium", "c", "d"))

	read := h.http("GET", route, "", 200)
	h.want("GET start-defaults", matches(read["start_defaults"]), shown)
	profile := h.http("GET", profileRoute, "", 200)
	h.want("GET assistant", matches(profile["start_defaults"]), shown)

	for lead, effort := range map[string]string{"y": "max", "x": "high", "c": "medium"} {
		body := g.JSON(t, byDirection{"task": byDirection{"machine": "mac", "direction": lead}, "caller": byDirection{"launcher": "claude"}})
		out := h.http("POST", route+"/preview", body, 200)
		if got := g.JSON(t, out); out["matched"] != true || !strings.Contains(got, effort) {
			t.Errorf("a task of %s starts with %s, want %s", lead, got, effort)
		}
	}
	if out := h.http("POST", route+"/preview", `{"task":{"machine":"mac","direction":"main-0001"},"caller":{"launcher":"claude"}}`, 200); out["matched"] != false {
		t.Errorf("a task of no direction takes a direction's rule: %v", out)
	}

	h.want("the answer of PUT start-defaults", matches(h.http("PUT", route, g.JSON(t, read), 200)["start_defaults"]), shown)
	h.want("stored", matches(h.stored("assistant")["start_defaults"]), kept)
	body := g.JSON(t, byDirection{"start_defaults": profile["start_defaults"]})
	h.want("the answer of PUT assistant", matches(h.http("PUT", profileRoute, body, 200)["start_defaults"]), shown)
	h.want("stored by PUT assistant", matches(h.stored("assistant")["start_defaults"]), kept)
}

// A pin is its direction's on every view of it, and the lead that left takes none along.
func TestDirectionPinIsShownForItsLead(t *testing.T) {
	h := handOverDirections(t)
	pin := func(model string) any {
		return byDirection{"provider": "launcher.claude", "model": model, "updated_at": time.Now().UTC()}
	}
	g.Put(t, h.store, "assistant.direction_model_pins", byDirection{"x": pin("sonnet"), "c": pin("opus")})
	out := h.http("GET", directionPinsPath, "", 200)
	pinned := byDirection{}
	for _, p := range out["pins"].([]any) {
		pinned[p.(map[string]any)["direction_id"].(string)] = p.(map[string]any)["model"]
	}
	h.want("pins", pinned, byDirection{"y": "sonnet"})
	for _, lead := range out["leads"].([]any) {
		l := lead.(map[string]any)
		if want := l["direction_id"] == "y"; l["pinned"] == true != want {
			t.Errorf("lead %v: pinned %v, want %v", l["direction_id"], l["pinned"], want)
		}
	}
}

// What cannot tell whose a setting is fails: it neither shows it under another name nor saves it.
func TestDirectionSettingsFailWithTheSeats(t *testing.T) {
	h := handOverDirections(t)
	g.Put(t, h.store, "assistant.admission", byDirection{"direction_cap_by_direction": byDirection{"x": 1}})
	g.Put(t, h.store, "assistant.review_slot_gate", byDirection{"mode": "off", "directions": byDirection{"x": "enforce"}})
	g.Put(t, h.store, "assistant.direction_model_pins", byDirection{"x": byDirection{"provider": "launcher.claude"}})
	g.Put(t, h.store, sessionsKey, byDirection{`["mac","sess"]`: byDirection{"direction": "x", "at": time.Now().UTC()}})
	profile := g.Read[map[string]any](t, h.store, "assistant")
	profile["rulebooks"] = []any{byDirection{"slug": "team", "title": "Team", "audience": byDirection{"roles": []string{"leader:x"}}}}
	profile["start_defaults"] = byDirection{"rules": []any{byDirection{"applies_when": byDirection{"directions": []string{"x"}}, "then": byDirection{"effort": "max"}}}}
	g.Put(t, h.store, "assistant", profile)
	h.unreadable()

	keys := []string{"assistant.admission", "assistant.review_slot_gate", "assistant.rulebooks"}
	before := map[string]any{"filings": h.stored(sessionsKey), "profile": h.stored("assistant")}
	for _, key := range keys {
		if text, ok := h.get(key); ok {
			t.Errorf("%s was read: %s", key, text)
		}
	}
	h.http("GET", "/api/v1/assistant/admission", "", 503)
	h.http("GET", "/api/v1/assistant/start-defaults", "", 503)
	h.http("GET", "/api/v1/assistant", "", 503)
	h.http("GET", directionPinsPath, "", 503)
	h.http("POST", "/api/v1/assistant/start-defaults/preview", `{"task":{"machine":"mac","direction":"y"}}`, 503)
	h.http("PUT", "/api/v1/assistant/start-defaults", `{"start_defaults":{"rules":[{"applies_when":{"directions":["y"]},"then":{"effort":"low"}}]}}`, 503)
	h.http("PUT", "/api/v1/assistant/sessions/mac/sess/direction", `{"direction":null}`, 503)
	h.http("PUT", "/api/v1/assistant/sessions/mac/sess/direction", `{"direction":""}`, 503)
	after := map[string]any{"filings": h.stored(sessionsKey), "profile": h.stored("assistant")}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("a refused request wrote: %v, before %v", after, before)
	}
}

// Every filing stays under its direction, whoever leads it: on the direction's page, in the answer of a write, in the
// limit's count and to the Undo of one.
func TestFiledSessionsStayWithTheirDirection(t *testing.T) {
	h := handOverDirections(t, "of-x", "of-own", "of-d", "of-c", "old-spelling", "moving")
	at := time.Now().UTC()
	filing := func(direction string) any {
		return byDirection{"direction": direction, "by": "user", "at": at, "title": "t"}
	}
	g.Put(t, h.store, sessionsKey, byDirection{
		`["mac","of-x"]`: filing("x"), `["mac","of-own"]`: filing(h.own), `["mac","of-d"]`: filing("d"), `["mac","of-c"]`: filing("c"),
		`["mac","old-spelling"]`: filing("y"), // by a manager that knew no ids, while y led
	})
	page := func(lead string) []string {
		t.Helper()
		ids := readDirectionSessions(t, h.svc, lead)
		slices.Sort(ids)
		return ids
	}
	h.want("y's page", page("y"), []string{"of-x", "old-spelling"})
	h.want("x's page", page("x"), []string{"of-own"})
	h.want("c's page", page("c"), []string{"of-d"})

	put := func(session, target string) map[string]any {
		t.Helper()
		return h.http("PUT", "/api/v1/assistant/sessions/mac/"+session+"/direction", `{"direction":`+target+`}`, 200)
	}
	stored := func(session string) any {
		t.Helper()
		return h.stored(sessionsKey)[`["mac","`+session+`"]`].(map[string]any)["direction"]
	}
	h.want("filing under y", put("moving", `"y"`), byDirection{"direction": "y", "previous": nil, "changed": true})
	h.want("stored", stored("moving"), "x")
	h.want("moving to x", put("moving", `"x"`), byDirection{"direction": "x", "previous": "y", "changed": true})
	h.want("stored", stored("moving"), h.own)
	h.want("its Undo", put("moving", `"y"`), byDirection{"direction": "y", "previous": "x", "changed": true})
	h.want("stored", stored("moving"), "x")
	h.want("the same again", put("moving", `"y"`), byDirection{"direction": "y", "previous": "y", "changed": false})
	h.want("taking it out", put("moving", `null`), byDirection{"direction": nil, "previous": "y", "changed": true})

	// 50 under x's direction leave room in y's.
	full := byDirection{}
	for i := range 50 {
		id := fmt.Sprintf("full-%02d", i)
		h.host.Rows = append(h.host.Rows, idleAssistant(id))
		full[`["mac","`+id+`"]`] = filing(h.own)
	}
	rows := h.host.Rows
	g.Put(t, h.store, sessionsKey, full)
	h.open()
	h.host.Rows = rows
	h.http("PUT", "/api/v1/assistant/sessions/mac/moving/direction", `{"direction":"x"}`, 409)
	put("moving", `"y"`)
}

// The owner's words are told the direction a session is filed under by who leads it now.
func TestOwnerWordsFollowTheDirection(t *testing.T) {
	h := handOverDirections(t)
	filing := func(direction string) any { return byDirection{"direction": direction, "at": time.Now().UTC()} }
	g.Put(t, h.store, sessionsKey, byDirection{`["mac","of-x"]`: filing("x"), `["mac","of-own"]`: filing(h.own), `["mac","of-c"]`: filing("c")})
	for session, want := range map[string]string{"of-x": "y", "of-own": "x", "of-c": ""} {
		if _, got := triage.LineOriginDirection(t.Context(), h.store, db.OwnerUtteranceRow{MachineID: "mac", SessionID: session}); got != want {
			t.Errorf("a line of %s is for direction %q, want %q", session, got, want)
		}
	}
}

// ledgerCards is what the ledger asks of the root for a card in a lead's own conversation.
type ledgerCards struct {
	entrysources.Host
	store assistant.Store
}

func (c ledgerCards) Store() assistant.Store                                          { return c.store }
func (ledgerCards) Logf(string, ...any)                                               {}
func (ledgerCards) OwnerMachine(context.Context) string                               { return "mac" }
func (ledgerCards) Session(context.Context, string, string) (_ proto.Session, _ bool) { return }

// An answered card stays with the direction it was for. Without the seats it is not recorded: under the conversation of
// the day it would turn up in another direction later.
func TestDecisionIsTaggedWithItsDirection(t *testing.T) {
	h := handOverDirections(t)
	guests := meetingbook.NewPort(func() *meetingsessionapp.Service {
		return meetingbook.New(meetingbook.NewDeps(&platformtest.MemStore{}, time.Now, func(m string) string { return m }, func(a, b string) bool { return a == b }, func(error) {}))
	}, nil)
	ledger := entrysources.New(ledgerCards{store: h.store}, entrysources.WithCollaborators(func() *meetingbook.Port { return &guests }, nil,
		func() *book.Book { return labelled(t, "x", h.own, "c") }, nil,
		func(context.Context) *supervisionstore.Directory {
			seats := supervisionstore.Open(h.store, "main-0001", "", nil)
			return &seats
		}, nil, nil))
	answer := func(card, session, label string) error {
		ix := proto.Interaction{ID: card, Kind: proto.IxQuestion, MachineID: "mac", SessionID: session, TodoID: wireids.TodoID(label), CreatedAt: time.Now(),
			Questions: []proto.Question{{Question: "Ship it?", Options: []proto.QuestionOption{{Label: "Yes"}}}}}
		return ledger.CardDecisions(t.Context(), ix, proto.Resolution{Answers: map[string]string{"Ship it?": "Yes"}}, "resolved")
	}
	for _, err := range []error{answer("of-y", "y", ""), answer("of-own", "x", ""),
		answer("to-do x", "main-0001", "of x"), answer("to-do own", "main-0001", "of "+h.own), answer("to-do c", "main-0001", "of c")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	tags := func() byDirection {
		t.Helper()
		page, err := h.store.ListAssistantEntries(t.Context(), proto.AssistantEntriesParams{Type: "decision"}, true)
		if err != nil {
			t.Fatal(err)
		}
		out := byDirection{}
		for _, e := range page.Entries {
			out[string(e.Source.Card)] = entrysources.DecisionDirection(e)
		}
		return out
	}
	h.want("tags", tags(), byDirection{"of-y": "x", "of-own": h.own, "to-do x": "x", "to-do own": h.own, "to-do c": "c"})
	h.unreadable()
	if err := answer("unknown", "y", ""); err == nil || len(tags()) != 5 {
		t.Errorf("recorded without its direction: %v, %v", err, tags())
	}
}

// Bindings, outline scopes and stop-loss directives name a direction by who leads it, whichever route they come and go
// by, and are kept under its id: x means the direction x leads now, never the one that is kept as x.
func TestRecordsOfADirectionAreNamedByItsLead(t *testing.T) {
	h := handOverDirections(t)
	const bindings = "/api/v1/assistant/external-source-bindings"
	column := func(query string) []string {
		t.Helper()
		rows, err := h.observer.Query(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	ref := func(topic string) string {
		return `{"provider":"lark","container":{"kind":"chat","id":"group"},"item":{"kind":"thread","id":"` + topic + `"}}`
	}
	for _, lead := range []string{"x", "y"} {
		saved := h.http("POST", bindings, `{"external_ref":`+ref("of-"+lead)+`,"target_kind":"direction","target_id":"`+lead+`"}`, 201)
		h.want("the binding saved", saved["target_id"], lead)
	}
	h.want("bindings stored", column(`SELECT target_id FROM assistant_external_bindings ORDER BY external_ref->'item'->>'id'`), []string{h.own, "x"})
	targets := func(answer map[string]any, rows string) []string {
		t.Helper()
		out := []string{}
		for _, row := range answer[rows].([]any) {
			out = append(out, row.(map[string]any)["target_id"].(string))
		}
		slices.Sort(out)
		return out
	}
	h.want("the list", targets(h.http("GET", bindings, "", 200), "bindings"), []string{"x", "y"})
	h.want("x's bindings", targets(h.http("GET", bindings+"?target_kind=direction&target_id=x", "", 200), "bindings"), []string{"x"})
	h.want("the summary", targets(h.http("GET", "/api/v1/assistant/external-source-bindings/summary", "", 200), "bindings"), []string{"x", "y"})
	tool := func(args string) string {
		t.Helper()
		out := h.svc.Tool(h.Context(), assistant.ToolCall{Name: "external_sources_read", MachineID: "mac", SessionID: "main-0001", Arguments: json.RawMessage(args)})
		if out.IsError {
			t.Fatal(out.Content[0].Text)
		}
		return out.Content[0].Text
	}
	h.want("the tool's list", targets(h.jsonOf(tool(`{"action":"list","target_kind":"direction","target_id":"y"}`)), "bindings"), []string{"y"})
	h.want("the tool's matches", targets(h.jsonOf(tool(`{"action":"inspect","external_ref":`+ref("of-x")+`}`)), "matches"), []string{"x"})

	const outline, stoploss = "/api/v1/assistant/overview-outline/prompt-config", "/api/v1/assistant/stoploss"
	for _, lead := range []string{"x", "y", "never-seen"} {
		out := h.http("PUT", outline, `{"scope":"`+lead+`","custom_instructions":"for `+lead+`","require_explicit_subject":true}`, 200)
		h.want("the scope saved", out["scope"], lead)
	}
	// One that no seat knows is its own, and never the main conversation's.
	h.want("scopes stored", column(`SELECT scope FROM overview_outline_prompt_config ORDER BY custom_instructions`), []string{"never-seen", h.own, "x"})
	h.want("y's scope", h.http("GET", outline+"?scope=y", "", 200)["custom_instructions"], "for y")

	for _, lead := range []string{"x", "y"} {
		h.http("POST", stoploss, `{"scope":"direction","target":"`+lead+`","action":"drain","ttl_seconds":60}`, 200)
	}
	h.want("directives stored", column(`SELECT scope_target FROM stoploss_directives ORDER BY revision`), []string{h.own, "x"})
	shown := []string{}
	for _, item := range h.http("GET", stoploss, "", 200)["items"].([]any) {
		shown = append(shown, item.(map[string]any)["target"].(string))
	}
	slices.Sort(shown)
	h.want("directives", shown, []string{"x", "y"})

	h.unreadable()
	h.http("GET", bindings, "", 503)
	h.http("POST", bindings, `{"external_ref":`+ref("more")+`,"target_kind":"direction","target_id":"y"}`, 503)
	h.want("bindings stored after all", len(column(`SELECT target_id FROM assistant_external_bindings`)), 2)
}
