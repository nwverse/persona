package federation

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

type artifactCenterBoundaryHost struct {
	Host
	selfID           string
	centerID         string
	view             *TopologyView
	records          map[string]*Record
	busState         map[string]map[string]string
	cards            map[string]string
	busCalls         int
	cardRaiseCalls   int
	cardResolveCalls int
	lastFrom         string
	lastNamespace    string
}

func newArtifactCenterBoundaryHost(selfID, centerID string, members ...string) *artifactCenterBoundaryHost {
	recs := make(map[string]*Record, len(members))
	for _, m := range members {
		recs[m] = &Record{HubID: m, Center: centerID}
	}
	return &artifactCenterBoundaryHost{
		selfID:   selfID,
		centerID: centerID,
		records:  recs,
		busState: make(map[string]map[string]string),
		cards:    make(map[string]string),
	}
}

func (h *artifactCenterBoundaryHost) HubID() string       { return h.selfID }
func (h *artifactCenterBoundaryHost) CenterID() string    { return h.centerID }
func (h *artifactCenterBoundaryHost) IsCenter() bool      { return h.selfID != "" && h.selfID == h.centerID }
func (h *artifactCenterBoundaryHost) View() *TopologyView { return h.view }
func (h *artifactCenterBoundaryHost) CenterStore() CenterStore {
	return &noopRelayedCenterStore{}
}

func (h *artifactCenterBoundaryHost) verifyMember(from string) error {
	if !h.IsCenter() || from == "" || from == h.selfID {
		return errors.New("web publishing is temporarily unavailable")
	}
	rec := h.records[from]
	if rec == nil || rec.Center != h.selfID {
		return errors.New("sender is not authorized for web publishing relay")
	}
	return nil
}

func (h *artifactCenterBoundaryHost) MeshHandleArtifactsBus(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.busCalls++
	h.lastFrom = from
	if err := h.verifyMember(from); err != nil {
		return nil, err
	}
	var req struct {
		Method    string `json:"method"`
		ManagerID string `json:"manager_id"`
		Key       string `json:"key"`
		Value     string `json:"value"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" || strings.HasPrefix(req.ManagerID, "mesh:") {
		return nil, errors.New("invalid relayed web publishing request")
	}
	ns := "mesh:" + from + ":" + req.ManagerID
	h.lastNamespace = ns
	bucket := h.busState[ns]
	if bucket == nil {
		bucket = make(map[string]string)
		h.busState[ns] = bucket
	}
	switch req.Method {
	case "set":
		bucket[req.Key] = req.Value
		return map[string]any{"ok": true, "namespace": ns}, nil
	case "get":
		v, ok := bucket[req.Key]
		if !ok {
			return nil, errors.New("not_found")
		}
		return map[string]any{"value": v, "namespace": ns}, nil
	case "delete":
		delete(bucket, req.Key)
		return map[string]any{"deleted": true, "namespace": ns}, nil
	default:
		return nil, errors.New("unknown web publishing method")
	}
}

func (h *artifactCenterBoundaryHost) MeshHandleArtifactsCardRaise(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.cardRaiseCalls++
	h.lastFrom = from
	if err := h.verifyMember(from); err != nil {
		return nil, err
	}
	var req struct {
		ManagerID string `json:"manager_id"`
		ID        string `json:"id"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" || strings.HasPrefix(req.ManagerID, "mesh:") || req.ID == "" {
		return nil, errors.New("invalid web publishing confirmation card")
	}
	ns := "mesh:" + from + ":" + req.ManagerID
	h.lastNamespace = ns
	if owner, exists := h.cards[req.ID]; exists && owner != ns {
		return nil, errors.New("confirmation card belongs to another manager")
	}
	h.cards[req.ID] = ns
	return map[string]any{"ok": true, "namespace": ns}, nil
}

func (h *artifactCenterBoundaryHost) MeshHandleArtifactsCardResolve(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.cardResolveCalls++
	h.lastFrom = from
	if err := h.verifyMember(from); err != nil {
		return nil, err
	}
	var req struct {
		ManagerID string `json:"manager_id"`
		ID        string `json:"id"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" || req.ID == "" {
		return nil, errors.New("invalid confirmation card resolution")
	}
	ns := "mesh:" + from + ":" + req.ManagerID
	h.lastNamespace = ns
	if owner, exists := h.cards[req.ID]; exists && owner == ns {
		delete(h.cards, req.ID)
	}
	return map[string]any{"ok": true, "namespace": ns}, nil
}

type artifactMemberBoundaryHost struct {
	Host
	selfID            string
	centerID          string
	view              *TopologyView
	draftSettledCalls int
	stateSettledCalls int
	draftEvents       []string
	stateEvents       []string
	lastFrom          string
}

func (h *artifactMemberBoundaryHost) HubID() string       { return h.selfID }
func (h *artifactMemberBoundaryHost) CenterID() string    { return h.centerID }
func (h *artifactMemberBoundaryHost) IsCenter() bool      { return h.selfID != "" && h.selfID == h.centerID }
func (h *artifactMemberBoundaryHost) View() *TopologyView { return h.view }
func (h *artifactMemberBoundaryHost) CenterStore() CenterStore {
	return &noopRelayedCenterStore{}
}

func (h *artifactMemberBoundaryHost) isMemberOfCenter(from string) bool {
	return h.centerID != "" && h.selfID != h.centerID && from != "" && from == h.centerID
}

func (h *artifactMemberBoundaryHost) MeshHandleArtifactsDraftSettled(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.draftSettledCalls++
	h.lastFrom = from
	if !h.isMemberOfCenter(from) {
		return nil, errors.New("unauthorized draft settlement")
	}
	var req struct {
		ManagerID string `json:"manager_id"`
		EventID   string `json:"event_id"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" {
		return nil, errors.New("invalid draft settlement payload")
	}
	h.draftEvents = append(h.draftEvents, req.ManagerID+":"+req.EventID)
	return map[string]any{"ok": true}, nil
}

func (h *artifactMemberBoundaryHost) MeshHandleArtifactsStateSettled(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.stateSettledCalls++
	h.lastFrom = from
	if !h.isMemberOfCenter(from) {
		return nil, errors.New("unauthorized state settlement")
	}
	var req struct {
		ManagerID string `json:"manager_id"`
		EventID   string `json:"event_id"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" {
		return nil, errors.New("invalid state settlement payload")
	}
	h.stateEvents = append(h.stateEvents, req.ManagerID+":"+req.EventID)
	return map[string]any{"ok": true}, nil
}

type noopRelayedCenterStore struct {
	CenterStore
	revokedCalls int
}

func (s *noopRelayedCenterStore) ApplyRevokedTokens(_ context.Context, _ []db.ExportedToken) ([]string, error) {
	s.revokedCalls++
	return nil, nil
}

func TestMeshRelayArtifactsCenterBlocksMemberImpersonation(t *testing.T) {
	host := newArtifactCenterBoundaryHost("center-a", "center-a", "member-a", "member-b")
	victimNS := "mesh:member-a:assistant"
	host.busState[victimNS] = map[string]string{"k1": "victim-secret"}
	host.cards["ix-victim"] = victimNS

	p := &peer{Host: host}
	victimLink := &peerLink{HubID: "member-a"}
	attackerLink := &peerLink{HubID: "member-b"}
	strangerLink := &peerLink{HubID: "stranger-c"}

	busRead := json.RawMessage(`{"method":"get","manager_id":"assistant","key":"k1"}`)
	busOverwrite := json.RawMessage(`{"method":"set","manager_id":"assistant","key":"k1","value":"tampered"}`)
	busDelete := json.RawMessage(`{"method":"delete","manager_id":"assistant","key":"k1"}`)
	cardRaiseForged := json.RawMessage(`{"manager_id":"assistant","id":"ix-forged"}`)
	cardResolveVictim := json.RawMessage(`{"manager_id":"assistant","id":"ix-victim"}`)

	// 1. Empty caller or self-addressed caller is rejected on all three center callbacks.
	for _, method := range []string{meshMethodArtifactsBus, meshMethodArtifactsCardRaise, meshMethodArtifactsCardResolve} {
		for _, fromID := range []string{"", "center-a"} {
			if _, err := p.meshRelay(t.Context(), attackerLink, meshRelayReq{
				To: "center-a", From: fromID, TTL: meshTTL, Method: method, Params: busOverwrite,
			}); err == nil {
				t.Fatalf("expected invalid caller error for method=%s from=%q", method, fromID)
			}
		}
	}

	// 2. First-hop mismatch (TTL == meshTTL, From=member-a over member-b link) is rejected.
	for _, tc := range []struct {
		method string
		params json.RawMessage
	}{
		{meshMethodArtifactsBus, busOverwrite},
		{meshMethodArtifactsCardRaise, cardRaiseForged},
		{meshMethodArtifactsCardResolve, cardResolveVictim},
	} {
		if _, err := p.meshRelay(t.Context(), attackerLink, meshRelayReq{
			To: "center-a", From: "member-a", TTL: meshTTL, Method: tc.method, Params: tc.params,
		}); err == nil {
			t.Fatalf("expected first-hop mismatch rejected for %s", tc.method)
		}
	}

	// 3. Decremented-TTL spoofing by member-b impersonating member-a MUST be rejected across all 3 callbacks.
	for _, ttl := range []int{meshTTL - 1, 2, 1} {
		for _, tc := range []struct {
			name   string
			method string
			params json.RawMessage
		}{
			{"bus-read", meshMethodArtifactsBus, busRead},
			{"bus-overwrite", meshMethodArtifactsBus, busOverwrite},
			{"bus-delete", meshMethodArtifactsBus, busDelete},
			{"card-raise", meshMethodArtifactsCardRaise, cardRaiseForged},
			{"card-resolve", meshMethodArtifactsCardResolve, cardResolveVictim},
		} {
			if _, err := p.meshRelay(t.Context(), attackerLink, meshRelayReq{
				To: "center-a", From: "member-a", TTL: ttl, Method: tc.method, Params: tc.params,
			}); err == nil {
				t.Fatalf("expected spoofed %s (method=%s) rejected at ttl=%d", tc.name, tc.method, ttl)
			}
		}
	}

	// 4. Unknown direct link (nil or empty HubID) with TTL < meshTTL claiming From=member-a MUST be rejected.
	for _, link := range []*peerLink{nil, {HubID: ""}} {
		for _, tc := range []struct {
			method string
			params json.RawMessage
		}{
			{meshMethodArtifactsBus, busOverwrite},
			{meshMethodArtifactsCardRaise, cardRaiseForged},
			{meshMethodArtifactsCardResolve, cardResolveVictim},
		} {
			if _, err := p.meshRelay(t.Context(), link, meshRelayReq{
				To: "center-a", From: "member-a", TTL: meshTTL - 1, Method: tc.method, Params: tc.params,
			}); err == nil {
				t.Fatalf("expected missing direct link (%+v) rejected for %s", link, tc.method)
			}
		}
	}

	if host.busCalls != 0 || host.cardRaiseCalls != 0 || host.cardResolveCalls != 0 {
		t.Fatalf("spoofed calls reached center handlers: bus=%d raise=%d resolve=%d, want 0/0/0",
			host.busCalls, host.cardRaiseCalls, host.cardResolveCalls)
	}
	if got := host.busState[victimNS]["k1"]; got != "victim-secret" {
		t.Fatalf("victim state mutated: got %q, want victim-secret", got)
	}
	if _, leaked := host.cards["ix-forged"]; leaked {
		t.Fatal("forged card was published under victim namespace")
	}
	if owner := host.cards["ix-victim"]; owner != victimNS {
		t.Fatalf("victim card was cleared or reassigned: owner=%q, want %q", owner, victimNS)
	}

	// 5. Direct call from a non-member passes authenticated directFrom and is rejected by center member check.
	if _, err := p.meshRelay(t.Context(), strangerLink, meshRelayReq{
		To: "center-a", From: "stranger-c", TTL: meshTTL, Method: meshMethodArtifactsBus, Params: busOverwrite,
	}); err == nil {
		t.Fatal("expected non-member direct call rejected by center member boundary")
	}
	if host.busCalls != 1 || host.lastFrom != "stranger-c" {
		t.Fatalf("non-member direct call: busCalls=%d lastFrom=%q, want 1 stranger-c", host.busCalls, host.lastFrom)
	}

	// 6. Direct call by member-b under its own identity is isolated to mesh:member-b:assistant.
	if _, err := p.meshRelay(t.Context(), attackerLink, meshRelayReq{
		To: "center-a", From: "member-b", TTL: meshTTL, Method: meshMethodArtifactsBus, Params: busOverwrite,
	}); err != nil {
		t.Fatalf("direct member-b call to its own namespace failed: %v", err)
	}
	if host.lastNamespace != "mesh:member-b:assistant" || host.busState[victimNS]["k1"] != "victim-secret" {
		t.Fatalf("namespace isolation violated: lastNS=%q victimVal=%q", host.lastNamespace, host.busState[victimNS]["k1"])
	}
	// member-b resolving ix-victim under its own identity cannot clear victim's card.
	if _, err := p.meshRelay(t.Context(), attackerLink, meshRelayReq{
		To: "center-a", From: "member-b", TTL: meshTTL, Method: meshMethodArtifactsCardResolve, Params: cardResolveVictim,
	}); err != nil {
		t.Fatalf("direct member-b card resolve failed: %v", err)
	}
	if host.cards["ix-victim"] != victimNS {
		t.Fatal("member-b cleared member-a card under its own identity")
	}

	// 7. Legitimate direct calls from member-a succeed on all 3 callbacks in mesh:member-a:assistant.
	if _, err := p.meshRelay(t.Context(), victimLink, meshRelayReq{
		To: "center-a", From: "member-a", TTL: meshTTL, Method: meshMethodArtifactsBus,
		Params: json.RawMessage(`{"method":"set","manager_id":"assistant","key":"k1","value":"legit-update"}`),
	}); err != nil {
		t.Fatalf("direct member-a artifacts.bus failed: %v", err)
	}
	if got := host.busState[victimNS]["k1"]; got != "legit-update" {
		t.Fatalf("member-a legitimate update: got %q, want legit-update", got)
	}
	if _, err := p.meshRelay(t.Context(), victimLink, meshRelayReq{
		To: "center-a", From: "member-a", TTL: meshTTL, Method: meshMethodArtifactsCardRaise,
		Params: json.RawMessage(`{"manager_id":"assistant","id":"ix-legit"}`),
	}); err != nil {
		t.Fatalf("direct member-a artifacts.card.raise failed: %v", err)
	}
	if host.cards["ix-legit"] != victimNS {
		t.Fatalf("member-a legitimate card raise: owner=%q, want %q", host.cards["ix-legit"], victimNS)
	}
	if _, err := p.meshRelay(t.Context(), victimLink, meshRelayReq{
		To: "center-a", From: "member-a", TTL: meshTTL, Method: meshMethodArtifactsCardResolve, Params: cardResolveVictim,
	}); err != nil {
		t.Fatalf("direct member-a artifacts.card.resolve failed: %v", err)
	}
	if _, exists := host.cards["ix-victim"]; exists {
		t.Fatal("member-a legitimate card resolve did not clear ix-victim")
	}
}

func TestMeshRelayArtifactsMemberBlocksCenterSpoof(t *testing.T) {
	host := &artifactMemberBoundaryHost{selfID: "member-a", centerID: "center-a"}
	p := &peer{Host: host}
	rogueLink := &peerLink{HubID: "member-b"}
	centerLink := &peerLink{HubID: "center-a"}

	draftPayload := json.RawMessage(`{"manager_id":"assistant","event_id":"draft-1"}`)
	statePayload := json.RawMessage(`{"manager_id":"assistant","event_id":"state-1"}`)

	// 1. Empty caller or self-addressed caller is rejected on both settlement callbacks.
	for _, tc := range []struct {
		method string
		params json.RawMessage
	}{
		{meshMethodArtifactsDraftSettled, draftPayload},
		{meshMethodArtifactsStateSettled, statePayload},
	} {
		for _, fromID := range []string{"", "member-a"} {
			if _, err := p.meshRelay(t.Context(), rogueLink, meshRelayReq{
				To: "member-a", From: fromID, TTL: meshTTL, Method: tc.method, Params: tc.params,
			}); err == nil {
				t.Fatalf("expected invalid caller error for method=%s from=%q", tc.method, fromID)
			}
		}
	}

	// 2. First-hop mismatch (TTL == meshTTL, From=center-a over member-b link) is rejected.
	for _, tc := range []struct {
		method string
		params json.RawMessage
	}{
		{meshMethodArtifactsDraftSettled, draftPayload},
		{meshMethodArtifactsStateSettled, statePayload},
	} {
		if _, err := p.meshRelay(t.Context(), rogueLink, meshRelayReq{
			To: "member-a", From: "center-a", TTL: meshTTL, Method: tc.method, Params: tc.params,
		}); err == nil {
			t.Fatalf("expected first-hop mismatch rejected for %s", tc.method)
		}
	}

	// 3. Decremented-TTL center spoofing by member-b MUST be rejected on both settlement callbacks.
	for _, ttl := range []int{meshTTL - 1, 2, 1} {
		for _, tc := range []struct {
			method string
			params json.RawMessage
		}{
			{meshMethodArtifactsDraftSettled, draftPayload},
			{meshMethodArtifactsStateSettled, statePayload},
		} {
			if _, err := p.meshRelay(t.Context(), rogueLink, meshRelayReq{
				To: "member-a", From: "center-a", TTL: ttl, Method: tc.method, Params: tc.params,
			}); err == nil {
				t.Fatalf("expected spoofed center settlement %s rejected at ttl=%d", tc.method, ttl)
			}
		}
	}

	// 4. Unknown direct link (nil or empty HubID) with TTL < meshTTL claiming From=center-a MUST be rejected.
	for _, link := range []*peerLink{nil, {HubID: ""}} {
		for _, tc := range []struct {
			method string
			params json.RawMessage
		}{
			{meshMethodArtifactsDraftSettled, draftPayload},
			{meshMethodArtifactsStateSettled, statePayload},
		} {
			if _, err := p.meshRelay(t.Context(), link, meshRelayReq{
				To: "member-a", From: "center-a", TTL: meshTTL - 1, Method: tc.method, Params: tc.params,
			}); err == nil {
				t.Fatalf("expected missing direct link (%+v) rejected for %s", link, tc.method)
			}
		}
	}

	if host.draftSettledCalls != 0 || host.stateSettledCalls != 0 || len(host.draftEvents) != 0 || len(host.stateEvents) != 0 {
		t.Fatalf("spoofed settlements reached member handler: calls=(%d,%d) events=(%v,%v)",
			host.draftSettledCalls, host.stateSettledCalls, host.draftEvents, host.stateEvents)
	}

	// 5. Direct non-center member call reaches handler with authenticated directFrom and is rejected by center check.
	for _, tc := range []struct {
		method string
		params json.RawMessage
	}{
		{meshMethodArtifactsDraftSettled, draftPayload},
		{meshMethodArtifactsStateSettled, statePayload},
	} {
		if _, err := p.meshRelay(t.Context(), rogueLink, meshRelayReq{
			To: "member-a", From: "member-b", TTL: meshTTL, Method: tc.method, Params: tc.params,
		}); err == nil {
			t.Fatalf("expected direct non-center settlement %s rejected", tc.method)
		}
		if host.lastFrom != "member-b" {
			t.Fatalf("direct non-center %s saw from=%q, want member-b", tc.method, host.lastFrom)
		}
	}
	if len(host.draftEvents) != 0 || len(host.stateEvents) != 0 {
		t.Fatalf("non-center settlement injected events: draft=%v state=%v", host.draftEvents, host.stateEvents)
	}

	// 6. Center refuses to reflect a forwarded settlement claiming From == center's own HubID.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	centerView := NewTopologyView("center-a", map[string]*ViewHub{
		"member-a": {Reachable: true, Next: "member-a"},
	})
	centerHost := &artifactMemberBoundaryHost{selfID: "center-a", centerID: "center-a", view: centerView}
	centerPeer := &peer{Host: centerHost}
	centerPeer.SetLink("member-a", &peerLink{
		HubID: "member-a",
		Ctx:   t.Context(),
		RPC:   rpc.New("p", c1),
	})
	for _, tc := range []struct {
		method string
		params json.RawMessage
	}{
		{meshMethodArtifactsDraftSettled, draftPayload},
		{meshMethodArtifactsStateSettled, statePayload},
	} {
		_, err := centerPeer.meshRelay(t.Context(), rogueLink, meshRelayReq{
			To: "member-a", From: "center-a", TTL: meshTTL - 1, Method: tc.method, Params: tc.params,
		})
		if err == nil || !strings.Contains(err.Error(), "invalid caller") {
			t.Fatalf("expected center reflection block for %s, got %v", tc.method, err)
		}
	}

	// 7. Direct authenticated center link succeeds for both settlement callbacks.
	if _, err := p.meshRelay(t.Context(), centerLink, meshRelayReq{
		To: "member-a", From: "center-a", TTL: meshTTL, Method: meshMethodArtifactsDraftSettled, Params: draftPayload,
	}); err != nil {
		t.Fatalf("direct center artifacts.draft.settled failed: %v", err)
	}
	if _, err := p.meshRelay(t.Context(), centerLink, meshRelayReq{
		To: "member-a", From: "center-a", TTL: meshTTL, Method: meshMethodArtifactsStateSettled, Params: statePayload,
	}); err != nil {
		t.Fatalf("direct center artifacts.state.settled failed: %v", err)
	}
	if len(host.draftEvents) != 1 || host.draftEvents[0] != "assistant:draft-1" {
		t.Fatalf("draftEvents = %v, want [assistant:draft-1]", host.draftEvents)
	}
	if len(host.stateEvents) != 1 || host.stateEvents[0] != "assistant:state-1" {
		t.Fatalf("stateEvents = %v, want [assistant:state-1]", host.stateEvents)
	}
}

func TestRapidMeshRelayArtifactsDirectOrigin(t *testing.T) {
	centerMethods := []string{
		meshMethodArtifactsBus,
		meshMethodArtifactsCardRaise,
		meshMethodArtifactsCardResolve,
	}
	memberMethods := []string{
		meshMethodArtifactsDraftSettled,
		meshMethodArtifactsStateSettled,
	}
	allArtifactMethods := append(append([]string{}, centerMethods...), memberMethods...)
	allMethods := append(append([]string{}, allArtifactMethods...), "creds.revoked")

	peerHubIDs := []string{"", "center-a", "member-a", "member-b", "stranger-c"}

	isCenterMethod := func(m string) bool {
		return m == meshMethodArtifactsBus || m == meshMethodArtifactsCardRaise || m == meshMethodArtifactsCardResolve
	}
	isMemberMethod := func(m string) bool {
		return m == meshMethodArtifactsDraftSettled || m == meshMethodArtifactsStateSettled
	}

	var (
		centerImpersonationBlocked  int
		centerDirectNonMemberDenied int
		centerDirectMemberOK        int
		memberCenterSpoofBlocked    int
		memberDirectNonCenterDenied int
		memberDirectCenterOK        int
		credsRevokedRelayedOK       int
	)
	spoofBlockedByMethod := make(map[string]int, len(allArtifactMethods))
	allowedByMethod := make(map[string]int, len(allArtifactMethods))

	stepsPerCheck := 80
	if testing.Short() {
		stepsPerCheck = 160
	}

	rapid.Check(t, func(rt *rapid.T) {
		for range stepsPerCheck {
			hostIsCenter := rapid.Bool().Draw(rt, "hostIsCenter")
			directFrom := rapid.SampledFrom(peerHubIDs).Draw(rt, "directFrom")
			claimedFrom := rapid.SampledFrom(peerHubIDs).Draw(rt, "claimedFrom")
			ttl := rapid.IntRange(0, meshTTL+1).Draw(rt, "ttl")
			method := rapid.SampledFrom(allMethods).Draw(rt, "method")

			var link *peerLink
			if directFrom != "" {
				link = &peerLink{HubID: directFrom}
			}

			if hostIsCenter {
				const selfID = "center-a"
				host := newArtifactCenterBoundaryHost(selfID, selfID, "member-a", "member-b")
				host.busState["mesh:member-a:assistant"] = map[string]string{"k1": "orig-a"}
				host.cards["ix-a"] = "mesh:member-a:assistant"
				p := &peer{Host: host}

				var params json.RawMessage
				switch method {
				case meshMethodArtifactsBus:
					params = json.RawMessage(`{"method":"set","manager_id":"assistant","key":"k1","value":"new-val"}`)
				case meshMethodArtifactsCardRaise:
					params = json.RawMessage(`{"manager_id":"assistant","id":"ix-new"}`)
				case meshMethodArtifactsCardResolve:
					params = json.RawMessage(`{"manager_id":"assistant","id":"ix-a"}`)
				case "creds.revoked":
					params = json.RawMessage(`{"tokens":[]}`)
				default:
					params = json.RawMessage(`{"manager_id":"assistant","event_id":"ev-1"}`)
				}

				// On center, member-only settlement callbacks must always fail and never reach the host without direct match.
				if isMemberMethod(method) {
					memberHost := &artifactMemberBoundaryHost{selfID: selfID, centerID: selfID}
					mp := &peer{Host: memberHost}
					_, err := mp.meshRelay(t.Context(), link, meshRelayReq{
						To: selfID, From: claimedFrom, TTL: ttl, Method: method, Params: params,
					})
					if err == nil {
						rt.Fatalf("center host accepted member settlement method=%s direct=%q claimed=%q ttl=%d",
							method, directFrom, claimedFrom, ttl)
					}
					if directFrom == "" || directFrom != claimedFrom {
						if memberHost.draftSettledCalls+memberHost.stateSettledCalls != 0 {
							rt.Fatalf("center host reached settlement handler without direct match: method=%s", method)
						}
					}
					continue
				}

				_, err := p.meshRelay(t.Context(), link, meshRelayReq{
					To: selfID, From: claimedFrom, TTL: ttl, Method: method, Params: params,
				})

				validTTL := ttl >= 1 && ttl <= meshTTL
				validCaller := claimedFrom != "" && claimedFrom != selfID
				firstHopOK := ttl != meshTTL || (directFrom != "" && claimedFrom == directFrom)
				passesEnvelope := validTTL && validCaller && firstHopOK

				if method == "creds.revoked" {
					if (err == nil) != passesEnvelope {
						rt.Fatalf("center creds.revoked direct=%q claimed=%q ttl=%d: err=%v wantOK=%t",
							directFrom, claimedFrom, ttl, err, passesEnvelope)
					}
					if passesEnvelope && ttl < meshTTL && directFrom != claimedFrom {
						credsRevokedRelayedOK++
					}
					continue
				}

				directMatch := directFrom != "" && directFrom == claimedFrom
				wantReachHost := passesEnvelope && directMatch
				isRegisteredMember := directFrom == "member-a" || directFrom == "member-b"
				wantSuccess := wantReachHost && isRegisteredMember

				gotCalls := host.busCalls + host.cardRaiseCalls + host.cardResolveCalls
				if wantReachHost {
					if gotCalls != 1 {
						rt.Fatalf("center method=%s direct=%q claimed=%q ttl=%d: calls=%d want 1 (err=%v)",
							method, directFrom, claimedFrom, ttl, gotCalls, err)
					}
					if host.lastFrom != directFrom {
						rt.Fatalf("center method=%s saw from=%q, want directFrom=%q", method, host.lastFrom, directFrom)
					}
				} else if gotCalls != 0 {
					rt.Fatalf("center method=%s direct=%q claimed=%q ttl=%d: blocked call reached host (%d)",
						method, directFrom, claimedFrom, ttl, gotCalls)
				}
				if (err == nil) != wantSuccess {
					rt.Fatalf("center method=%s direct=%q claimed=%q ttl=%d: err=%v wantSuccess=%t",
						method, directFrom, claimedFrom, ttl, err, wantSuccess)
				}
				// Victim namespace mesh:member-a:assistant must never be mutated unless directFrom == "member-a".
				if directFrom != "member-a" {
					if host.busState["mesh:member-a:assistant"]["k1"] != "orig-a" {
						rt.Fatalf("victim state mutated by direct=%q claimed=%q method=%s", directFrom, claimedFrom, method)
					}
					if host.cards["ix-a"] != "mesh:member-a:assistant" {
						rt.Fatalf("victim card altered by direct=%q claimed=%q method=%s", directFrom, claimedFrom, method)
					}
				}
				if passesEnvelope && !directMatch && (claimedFrom == "member-a" || claimedFrom == "member-b") {
					centerImpersonationBlocked++
					spoofBlockedByMethod[method]++
				}
				if wantReachHost && !isRegisteredMember {
					centerDirectNonMemberDenied++
				}
				if wantSuccess {
					centerDirectMemberOK++
					allowedByMethod[method]++
				}
				continue
			}

			// Member host branch.
			const selfID = "member-a"
			const centerID = "center-a"
			if isCenterMethod(method) {
				chost := newArtifactCenterBoundaryHost(selfID, centerID, "member-b")
				cp := &peer{Host: chost}
				_, err := cp.meshRelay(t.Context(), link, meshRelayReq{
					To: selfID, From: claimedFrom, TTL: ttl, Method: method,
					Params: json.RawMessage(`{"method":"set","manager_id":"assistant","key":"k1","value":"v"}`),
				})
				if err == nil {
					rt.Fatalf("member host accepted center callback method=%s direct=%q claimed=%q ttl=%d",
						method, directFrom, claimedFrom, ttl)
				}
				if directFrom == "" || directFrom != claimedFrom {
					if chost.busCalls+chost.cardRaiseCalls+chost.cardResolveCalls != 0 {
						rt.Fatalf("member host reached center handler without direct match: method=%s", method)
					}
				}
				continue
			}

			mhost := &artifactMemberBoundaryHost{selfID: selfID, centerID: centerID}
			mp := &peer{Host: mhost}
			params := json.RawMessage(`{"manager_id":"assistant","event_id":"ev-1"}`)
			if method == "creds.revoked" {
				params = json.RawMessage(`{"tokens":[]}`)
			}

			_, err := mp.meshRelay(t.Context(), link, meshRelayReq{
				To: selfID, From: claimedFrom, TTL: ttl, Method: method, Params: params,
			})

			validTTL := ttl >= 1 && ttl <= meshTTL
			validCaller := claimedFrom != "" && claimedFrom != selfID
			firstHopOK := ttl != meshTTL || (directFrom != "" && claimedFrom == directFrom)
			passesEnvelope := validTTL && validCaller && firstHopOK

			if method == "creds.revoked" {
				if (err == nil) != passesEnvelope {
					rt.Fatalf("member creds.revoked direct=%q claimed=%q ttl=%d: err=%v wantOK=%t",
						directFrom, claimedFrom, ttl, err, passesEnvelope)
				}
				if passesEnvelope && ttl < meshTTL && directFrom != claimedFrom {
					credsRevokedRelayedOK++
				}
				continue
			}

			directMatch := directFrom != "" && directFrom == claimedFrom
			wantReachHost := passesEnvelope && directMatch
			wantSuccess := wantReachHost && directFrom == centerID

			gotCalls := mhost.draftSettledCalls + mhost.stateSettledCalls
			if wantReachHost {
				if gotCalls != 1 {
					rt.Fatalf("member method=%s direct=%q claimed=%q ttl=%d: calls=%d want 1 (err=%v)",
						method, directFrom, claimedFrom, ttl, gotCalls, err)
				}
				if mhost.lastFrom != directFrom {
					rt.Fatalf("member method=%s saw from=%q, want directFrom=%q", method, mhost.lastFrom, directFrom)
				}
			} else if gotCalls != 0 {
				rt.Fatalf("member method=%s direct=%q claimed=%q ttl=%d: blocked call reached host (%d)",
					method, directFrom, claimedFrom, ttl, gotCalls)
			}
			if (err == nil) != wantSuccess {
				rt.Fatalf("member method=%s direct=%q claimed=%q ttl=%d: err=%v wantSuccess=%t",
					method, directFrom, claimedFrom, ttl, err, wantSuccess)
			}
			gotEvents := len(mhost.draftEvents) + len(mhost.stateEvents)
			if wantSuccess && gotEvents != 1 {
				rt.Fatalf("member method=%s succeeded but delivered %d events, want 1", method, gotEvents)
			}
			if !wantSuccess && gotEvents != 0 {
				rt.Fatalf("member method=%s failed but delivered %d events, want 0", method, gotEvents)
			}

			if passesEnvelope && !directMatch && claimedFrom == centerID {
				memberCenterSpoofBlocked++
				spoofBlockedByMethod[method]++
			}
			if wantReachHost && !wantSuccess {
				memberDirectNonCenterDenied++
			}
			if wantSuccess {
				memberDirectCenterOK++
				allowedByMethod[method]++
			}
		}
	})

	minBound := 5
	if testing.Short() {
		minBound = 1
	}
	if centerImpersonationBlocked < minBound || centerDirectNonMemberDenied < minBound || centerDirectMemberOK < minBound ||
		memberCenterSpoofBlocked < minBound || memberDirectNonCenterDenied < minBound || memberDirectCenterOK < minBound ||
		credsRevokedRelayedOK < minBound {
		t.Fatalf("insufficient property coverage (min=%d): centerImp=%d centerNonMem=%d centerOK=%d memberSpoof=%d memberNonCtr=%d memberOK=%d credsRevoked=%d",
			minBound, centerImpersonationBlocked, centerDirectNonMemberDenied, centerDirectMemberOK,
			memberCenterSpoofBlocked, memberDirectNonCenterDenied, memberDirectCenterOK, credsRevokedRelayedOK)
	}
	for _, m := range allArtifactMethods {
		if spoofBlockedByMethod[m] < minBound || allowedByMethod[m] < minBound {
			t.Fatalf("insufficient per-method property coverage for %s (min=%d): spoofBlocked=%d allowed=%d",
				m, minBound, spoofBlockedByMethod[m], allowedByMethod[m])
		}
	}
}

type artifactMeshNodeHost struct {
	Host
	selfID   string
	centerID string
	view     atomic.Pointer[TopologyView]

	mu                sync.Mutex
	records           map[string]*Record
	busState          map[string]map[string]string
	cards             map[string]string
	draftEvents       []string
	stateEvents       []string
	busCalls          int
	cardRaiseCalls    int
	cardResolveCalls  int
	draftSettledCalls int
	stateSettledCalls int
	relayRPCsReceived int
	lastFrom          string
	lastNamespace     string
}

func newArtifactMeshNodeHost(selfID, centerID string) *artifactMeshNodeHost {
	return &artifactMeshNodeHost{
		selfID:   selfID,
		centerID: centerID,
		records:  make(map[string]*Record),
		busState: make(map[string]map[string]string),
		cards:    make(map[string]string),
	}
}

func (h *artifactMeshNodeHost) HubID() string       { return h.selfID }
func (h *artifactMeshNodeHost) View() *TopologyView { return h.view.Load() }
func (h *artifactMeshNodeHost) CenterStore() CenterStore {
	return &noopRelayedCenterStore{}
}

func (h *artifactMeshNodeHost) setRecords(recs map[string]*Record) {
	h.mu.Lock()
	h.records = make(map[string]*Record, len(recs))
	for id, r := range recs {
		h.records[id] = r
	}
	h.mu.Unlock()
}

func (h *artifactMeshNodeHost) verifyMemberLocked(from string) error {
	if h.selfID == "" || h.selfID != h.centerID || from == "" || from == h.selfID {
		return errors.New("web publishing is temporarily unavailable")
	}
	rec := h.records[from]
	if rec == nil || rec.Center != h.selfID {
		return errors.New("sender is not authorized for web publishing relay")
	}
	return nil
}

func (h *artifactMeshNodeHost) MeshHandleArtifactsBus(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.busCalls++
	h.lastFrom = from
	if err := h.verifyMemberLocked(from); err != nil {
		return nil, err
	}
	var req struct {
		Method    string `json:"method"`
		ManagerID string `json:"manager_id"`
		Key       string `json:"key"`
		Value     string `json:"value"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" || strings.HasPrefix(req.ManagerID, "mesh:") {
		return nil, errors.New("invalid relayed web publishing request")
	}
	ns := "mesh:" + from + ":" + req.ManagerID
	h.lastNamespace = ns
	bucket := h.busState[ns]
	if bucket == nil {
		bucket = make(map[string]string)
		h.busState[ns] = bucket
	}
	switch req.Method {
	case "set":
		bucket[req.Key] = req.Value
		return map[string]any{"ok": true, "namespace": ns, "from": from}, nil
	case "get":
		v, ok := bucket[req.Key]
		if !ok {
			return nil, errors.New("not_found")
		}
		return map[string]any{"value": v, "namespace": ns, "from": from}, nil
	case "delete":
		delete(bucket, req.Key)
		return map[string]any{"deleted": true, "namespace": ns, "from": from}, nil
	default:
		return nil, errors.New("unknown web publishing method")
	}
}

func (h *artifactMeshNodeHost) MeshHandleArtifactsCardRaise(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cardRaiseCalls++
	h.lastFrom = from
	if err := h.verifyMemberLocked(from); err != nil {
		return nil, err
	}
	var req struct {
		ManagerID string `json:"manager_id"`
		ID        string `json:"id"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" || strings.HasPrefix(req.ManagerID, "mesh:") || req.ID == "" {
		return nil, errors.New("invalid web publishing confirmation card")
	}
	ns := "mesh:" + from + ":" + req.ManagerID
	h.lastNamespace = ns
	if owner, exists := h.cards[req.ID]; exists && owner != ns {
		return nil, errors.New("confirmation card belongs to another manager")
	}
	h.cards[req.ID] = ns
	return map[string]any{"ok": true, "namespace": ns, "from": from}, nil
}

func (h *artifactMeshNodeHost) MeshHandleArtifactsCardResolve(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cardResolveCalls++
	h.lastFrom = from
	if err := h.verifyMemberLocked(from); err != nil {
		return nil, err
	}
	var req struct {
		ManagerID string `json:"manager_id"`
		ID        string `json:"id"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" || req.ID == "" {
		return nil, errors.New("invalid confirmation card resolution")
	}
	ns := "mesh:" + from + ":" + req.ManagerID
	h.lastNamespace = ns
	if owner, exists := h.cards[req.ID]; exists && owner == ns {
		delete(h.cards, req.ID)
	}
	return map[string]any{"ok": true, "namespace": ns, "from": from}, nil
}

func (h *artifactMeshNodeHost) MeshHandleArtifactsDraftSettled(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.draftSettledCalls++
	h.lastFrom = from
	if h.centerID == "" || h.selfID == h.centerID || from == "" || from != h.centerID {
		return nil, errors.New("unauthorized draft settlement")
	}
	var req struct {
		ManagerID string `json:"manager_id"`
		EventID   string `json:"event_id"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" {
		return nil, errors.New("invalid draft settlement payload")
	}
	h.draftEvents = append(h.draftEvents, req.ManagerID+":"+req.EventID)
	return map[string]any{"ok": true, "from": from}, nil
}

func (h *artifactMeshNodeHost) MeshHandleArtifactsStateSettled(_ context.Context, from string, params json.RawMessage) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stateSettledCalls++
	h.lastFrom = from
	if h.centerID == "" || h.selfID == h.centerID || from == "" || from != h.centerID {
		return nil, errors.New("unauthorized state settlement")
	}
	var req struct {
		ManagerID string `json:"manager_id"`
		EventID   string `json:"event_id"`
	}
	if err := json.Unmarshal(params, &req); err != nil || req.ManagerID == "" {
		return nil, errors.New("invalid state settlement payload")
	}
	h.stateEvents = append(h.stateEvents, req.ManagerID+":"+req.EventID)
	return map[string]any{"ok": true, "from": from}, nil
}

type artifactRelayEdge struct {
	u, v   string
	cancel context.CancelFunc
	c1, c2 net.Conn
	r1, r2 *rpc.Peer
}

type artifactRelayMesh struct {
	t     *testing.T
	hosts map[string]*artifactMeshNodeHost
	peers map[string]*peer
	edges map[[2]string]*artifactRelayEdge
	extra map[string][]string // extra unilateral neighbor advertisements for adversarial tests
}

func canonicalEdgeKey(u, v string) [2]string {
	if u < v {
		return [2]string{u, v}
	}
	return [2]string{v, u}
}

func newArtifactRelayMesh(t *testing.T, nodeCenters map[string]string, edges [][2]string) *artifactRelayMesh {
	t.Helper()
	m := &artifactRelayMesh{
		t:     t,
		hosts: make(map[string]*artifactMeshNodeHost, len(nodeCenters)),
		peers: make(map[string]*peer, len(nodeCenters)),
		edges: make(map[[2]string]*artifactRelayEdge),
		extra: make(map[string][]string),
	}
	for id, centerID := range nodeCenters {
		host := newArtifactMeshNodeHost(id, centerID)
		p := &peer{Host: host}
		p.SetRunningGroup(true, Group{Center: centerID, Term: 1})
		m.hosts[id] = host
		m.peers[id] = p
	}
	for _, e := range edges {
		m.connect(e[0], e[1])
	}
	m.recomputeViews()
	return m
}

func (m *artifactRelayMesh) connect(u, v string) {
	m.t.Helper()
	key := canonicalEdgeKey(u, v)
	if _, exists := m.edges[key]; exists {
		return
	}
	edgeCtx, cancel := context.WithCancel(m.t.Context())
	c1, c2 := net.Pipe()
	r1 := rpc.New(u+"->"+v, c1)
	r2 := rpc.New(v+"->"+u, c2)
	lu := &peerLink{HubID: v, Ctx: edgeCtx, RPC: r1}
	lv := &peerLink{HubID: u, Ctx: edgeCtx, RPC: r2}
	pu, pv := m.peers[u], m.peers[v]
	hu, hv := m.hosts[u], m.hosts[v]

	r1.OnRequest = func(rctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != peerRelayMethod.Name {
			return nil, errors.New("unexpected method " + method)
		}
		hu.mu.Lock()
		hu.relayRPCsReceived++
		hu.mu.Unlock()
		var req meshRelayReq
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		return pu.meshRelay(rctx, lu, req)
	}
	r2.OnRequest = func(rctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != peerRelayMethod.Name {
			return nil, errors.New("unexpected method " + method)
		}
		hv.mu.Lock()
		hv.relayRPCsReceived++
		hv.mu.Unlock()
		var req meshRelayReq
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		return pv.meshRelay(rctx, lv, req)
	}

	pu.SetLink(v, lu)
	pv.SetLink(u, lv)

	go func() { _ = r1.Serve(edgeCtx, c1) }()
	go func() { _ = r2.Serve(edgeCtx, c2) }()

	edge := &artifactRelayEdge{u: key[0], v: key[1], cancel: cancel, c1: c1, c2: c2, r1: r1, r2: r2}
	m.edges[key] = edge
	m.t.Cleanup(func() {
		cancel()
		_ = c1.Close()
		_ = c2.Close()
		r1.Close(nil)
		r2.Close(nil)
	})
}

func (m *artifactRelayMesh) disconnect(u, v string) {
	key := canonicalEdgeKey(u, v)
	edge, ok := m.edges[key]
	if !ok {
		return
	}
	delete(m.edges, key)
	m.peers[u].SetLink(v, nil)
	m.peers[v].SetLink(u, nil)
	edge.cancel()
	_ = edge.c1.Close()
	_ = edge.c2.Close()
	edge.r1.Close(nil)
	edge.r2.Close(nil)
	m.recomputeViews()
}

func (m *artifactRelayMesh) setExtraNeighbors(hubID string, extra ...string) {
	m.extra[hubID] = append([]string(nil), extra...)
	m.recomputeViews()
}

func (m *artifactRelayMesh) recomputeViews() {
	recs := make(map[string]*Record, len(m.hosts))
	for id, host := range m.hosts {
		var nbs []Neighbor
		seen := map[string]struct{}{}
		for key := range m.edges {
			other := ""
			if key[0] == id {
				other = key[1]
			} else if key[1] == id {
				other = key[0]
			}
			if other != "" {
				nbs = append(nbs, Neighbor{HubID: other, RTTMS: 5})
				seen[other] = struct{}{}
			}
		}
		for _, ex := range m.extra[id] {
			if _, ok := seen[ex]; !ok {
				nbs = append(nbs, Neighbor{HubID: ex, RTTMS: 5})
				seen[ex] = struct{}{}
			}
		}
		recs[id] = &Record{
			HubID:     id,
			Center:    host.centerID,
			Neighbors: nbs,
		}
	}
	for id, host := range m.hosts {
		host.setRecords(recs)
		host.view.Store(ComputeView(recs[id], recs))
	}
}

func assertMultiHopArtifactFlow(t *testing.T, m *artifactRelayMesh, memberID, centerID string, relays ...string) {
	t.Helper()
	ctx := t.Context()
	member := m.peers[memberID]
	center := m.peers[centerID]
	memberHost := m.hosts[memberID]
	centerHost := m.hosts[centerID]
	wantNS := "mesh:" + memberID + ":assistant"

	// 1. Member -> Center: artifacts.bus (set + get)
	var setOut map[string]any
	if err := member.meshCall(ctx, centerID, meshMethodArtifactsBus, map[string]any{
		"method": "set", "manager_id": "assistant", "key": "k-multi", "value": "from-" + memberID,
	}, &setOut); err != nil {
		t.Fatalf("multi-hop artifacts.bus set (%s -> %s) failed: %v", memberID, centerID, err)
	}
	if setOut["from"] != memberID || setOut["namespace"] != wantNS {
		t.Fatalf("artifacts.bus set attribution = %+v, want from=%q ns=%q", setOut, memberID, wantNS)
	}

	var getOut map[string]any
	if err := member.meshCall(ctx, centerID, meshMethodArtifactsBus, map[string]any{
		"method": "get", "manager_id": "assistant", "key": "k-multi",
	}, &getOut); err != nil {
		t.Fatalf("multi-hop artifacts.bus get (%s -> %s) failed: %v", memberID, centerID, err)
	}
	if getOut["value"] != "from-"+memberID || getOut["from"] != memberID {
		t.Fatalf("artifacts.bus get = %+v, want value=from-%s from=%s", getOut, memberID, memberID)
	}

	// 2. Member -> Center: artifacts.card.raise & artifacts.card.resolve
	var raiseOut map[string]any
	if err := member.meshCall(ctx, centerID, meshMethodArtifactsCardRaise, map[string]any{
		"manager_id": "assistant", "id": "ix-multi-" + memberID,
	}, &raiseOut); err != nil {
		t.Fatalf("multi-hop artifacts.card.raise (%s -> %s) failed: %v", memberID, centerID, err)
	}
	if raiseOut["from"] != memberID || raiseOut["namespace"] != wantNS {
		t.Fatalf("artifacts.card.raise attribution = %+v, want from=%q ns=%q", raiseOut, memberID, wantNS)
	}
	centerHost.mu.Lock()
	cardOwner := centerHost.cards["ix-multi-"+memberID]
	centerHost.mu.Unlock()
	if cardOwner != wantNS {
		t.Fatalf("card owner = %q, want %q", cardOwner, wantNS)
	}

	var resolveOut map[string]any
	if err := member.meshCall(ctx, centerID, meshMethodArtifactsCardResolve, map[string]any{
		"manager_id": "assistant", "id": "ix-multi-" + memberID,
	}, &resolveOut); err != nil {
		t.Fatalf("multi-hop artifacts.card.resolve (%s -> %s) failed: %v", memberID, centerID, err)
	}
	if resolveOut["from"] != memberID || resolveOut["namespace"] != wantNS {
		t.Fatalf("artifacts.card.resolve attribution = %+v, want from=%q ns=%q", resolveOut, memberID, wantNS)
	}
	centerHost.mu.Lock()
	_, cardStillPresent := centerHost.cards["ix-multi-"+memberID]
	centerHost.mu.Unlock()
	if cardStillPresent {
		t.Fatal("multi-hop artifacts.card.resolve did not clear relayed card")
	}

	// 3. Center -> Member: artifacts.draft.settled & artifacts.state.settled
	var draftOut map[string]any
	if err := center.meshCall(ctx, memberID, meshMethodArtifactsDraftSettled, map[string]any{
		"manager_id": "assistant", "event_id": "draft-multi",
	}, &draftOut); err != nil {
		t.Fatalf("multi-hop artifacts.draft.settled (%s -> %s) failed: %v", centerID, memberID, err)
	}
	if draftOut["from"] != centerID {
		t.Fatalf("artifacts.draft.settled attribution = %+v, want from=%q", draftOut, centerID)
	}

	var stateOut map[string]any
	if err := center.meshCall(ctx, memberID, meshMethodArtifactsStateSettled, map[string]any{
		"manager_id": "assistant", "event_id": "state-multi",
	}, &stateOut); err != nil {
		t.Fatalf("multi-hop artifacts.state.settled (%s -> %s) failed: %v", centerID, memberID, err)
	}
	if stateOut["from"] != centerID {
		t.Fatalf("artifacts.state.settled attribution = %+v, want from=%q", stateOut, centerID)
	}

	memberHost.mu.Lock()
	lastMemberFrom := memberHost.lastFrom
	draftCount := len(memberHost.draftEvents)
	stateCount := len(memberHost.stateEvents)
	memberHost.mu.Unlock()
	if lastMemberFrom != centerID || draftCount == 0 || stateCount == 0 {
		t.Fatalf("member settlement state: lastFrom=%q drafts=%d states=%d", lastMemberFrom, draftCount, stateCount)
	}

	// Relays forwarded the RPCs but never executed local artifact handlers.
	for _, rID := range relays {
		rh := m.hosts[rID]
		rh.mu.Lock()
		localCalls := rh.busCalls + rh.cardRaiseCalls + rh.cardResolveCalls + rh.draftSettledCalls + rh.stateSettledCalls
		relayed := rh.relayRPCsReceived
		rh.mu.Unlock()
		if localCalls != 0 {
			t.Fatalf("relay %s executed %d local artifact handlers, want 0", rID, localCalls)
		}
		if relayed == 0 {
			t.Fatalf("relay %s received 0 relay RPCs, expected multi-hop traffic through it", rID)
		}
	}
}

func TestMeshRelayArtifactsMultiHopTwoAndThreeHop(t *testing.T) {
	t.Run("two-hop A-B-C", func(t *testing.T) {
		m := newArtifactRelayMesh(t, map[string]string{
			"member-a": "center-c",
			"relay-b":  "center-c",
			"center-c": "center-c",
		}, [][2]string{
			{"member-a", "relay-b"},
			{"relay-b", "center-c"},
		})
		if got := m.hosts["member-a"].View().Hub("center-c").Hops; got != 2 {
			t.Fatalf("member-a -> center-c hops = %d, want 2", got)
		}
		assertMultiHopArtifactFlow(t, m, "member-a", "center-c", "relay-b")
	})

	t.Run("three-hop A-B-E-C", func(t *testing.T) {
		m := newArtifactRelayMesh(t, map[string]string{
			"member-a": "center-c",
			"relay-b":  "center-c",
			"relay-e":  "center-c",
			"center-c": "center-c",
		}, [][2]string{
			{"member-a", "relay-b"},
			{"relay-b", "relay-e"},
			{"relay-e", "center-c"},
		})
		if got := m.hosts["member-a"].View().Hub("center-c").Hops; got != 3 {
			t.Fatalf("member-a -> center-c hops = %d, want 3", got)
		}
		assertMultiHopArtifactFlow(t, m, "member-a", "center-c", "relay-b", "relay-e")
	})

	t.Run("direct link A-C severed reroutes via B", func(t *testing.T) {
		m := newArtifactRelayMesh(t, map[string]string{
			"member-a": "center-c",
			"relay-b":  "center-c",
			"center-c": "center-c",
		}, [][2]string{
			{"member-a", "center-c"},
			{"member-a", "relay-b"},
			{"relay-b", "center-c"},
		})
		if got := m.hosts["member-a"].View().Hub("center-c").Hops; got != 1 {
			t.Fatalf("initial member-a -> center-c hops = %d, want 1", got)
		}
		// Seed state over direct 1-hop link first.
		var seedOut map[string]any
		if err := m.peers["member-a"].meshCall(t.Context(), "center-c", meshMethodArtifactsBus, map[string]any{
			"method": "set", "manager_id": "assistant", "key": "before-cut", "value": "persisted",
		}, &seedOut); err != nil {
			t.Fatalf("initial direct artifacts.bus set failed: %v", err)
		}

		// Break the direct A-C link; routes now traverse A-B-C (2 hops).
		m.disconnect("member-a", "center-c")
		if got := m.hosts["member-a"].View().Hub("center-c").Hops; got != 2 {
			t.Fatalf("post-cut member-a -> center-c hops = %d, want 2", got)
		}

		// Read back state written before the cut to prove namespace continuity (mesh:member-a:assistant).
		var readOut map[string]any
		if err := m.peers["member-a"].meshCall(t.Context(), "center-c", meshMethodArtifactsBus, map[string]any{
			"method": "get", "manager_id": "assistant", "key": "before-cut",
		}, &readOut); err != nil {
			t.Fatalf("post-cut rerouted artifacts.bus get failed: %v", err)
		}
		if readOut["value"] != "persisted" || readOut["from"] != "member-a" {
			t.Fatalf("post-cut read = %+v, want persisted from member-a", readOut)
		}

		assertMultiHopArtifactFlow(t, m, "member-a", "center-c", "relay-b")
	})
}

func TestMeshRelayArtifactsSymmetricRPFBlocksSpoofing(t *testing.T) {
	busParams := json.RawMessage(`{"method":"set","manager_id":"assistant","key":"k1","value":"tampered"}`)
	cardRaiseParams := json.RawMessage(`{"manager_id":"assistant","id":"ix-spoof"}`)
	cardResolveParams := json.RawMessage(`{"manager_id":"assistant","id":"ix-victim"}`)
	draftParams := json.RawMessage(`{"manager_id":"assistant","event_id":"draft-spoof"}`)
	stateParams := json.RawMessage(`{"manager_id":"assistant","event_id":"state-spoof"}`)

	t.Run("star M1-C-M2 blocks decremented TTL impersonation and unilateral neighbor lie", func(t *testing.T) {
		m := newArtifactRelayMesh(t, map[string]string{
			"member-1": "center-c",
			"member-2": "center-c",
			"center-c": "center-c",
		}, [][2]string{
			{"member-1", "center-c"},
			{"member-2", "center-c"},
		})
		centerHost := m.hosts["center-c"]
		centerHost.mu.Lock()
		centerHost.busState["mesh:member-2:assistant"] = map[string]string{"k1": "victim-secret"}
		centerHost.cards["ix-victim"] = "mesh:member-2:assistant"
		centerHost.mu.Unlock()

		linkM1 := m.peers["center-c"].Link("member-1")
		for _, ttl := range []int{meshTTL - 1, 2, 1} {
			for _, tc := range []struct {
				method string
				params json.RawMessage
			}{
				{meshMethodArtifactsBus, busParams},
				{meshMethodArtifactsCardRaise, cardRaiseParams},
				{meshMethodArtifactsCardResolve, cardResolveParams},
			} {
				if _, err := m.peers["center-c"].meshRelay(t.Context(), linkM1, meshRelayReq{
					To: "center-c", From: "member-2", TTL: ttl, Method: tc.method, Params: tc.params,
				}); err == nil {
					t.Fatalf("star topology allowed M1 spoofing M2 on %s ttl=%d", tc.method, ttl)
				}
			}
		}

		// Unilateral lie: member-1 advertises member-2 as a neighbor, but member-2 does not list member-1.
		m.setExtraNeighbors("member-1", "member-2")
		for _, tc := range []struct {
			method string
			params json.RawMessage
		}{
			{meshMethodArtifactsBus, busParams},
			{meshMethodArtifactsCardRaise, cardRaiseParams},
			{meshMethodArtifactsCardResolve, cardResolveParams},
		} {
			if _, err := m.peers["center-c"].meshRelay(t.Context(), linkM1, meshRelayReq{
				To: "center-c", From: "member-2", TTL: meshTTL - 1, Method: tc.method, Params: tc.params,
			}); err == nil {
				t.Fatalf("unilateral neighbor lie allowed M1 spoofing M2 on %s", tc.method)
			}
		}

		centerHost.mu.Lock()
		calls := centerHost.busCalls + centerHost.cardRaiseCalls + centerHost.cardResolveCalls
		victimVal := centerHost.busState["mesh:member-2:assistant"]["k1"]
		victimCard := centerHost.cards["ix-victim"]
		centerHost.mu.Unlock()
		if calls != 0 || victimVal != "victim-secret" || victimCard != "mesh:member-2:assistant" {
			t.Fatalf("star spoof mutated center: calls=%d val=%q card=%q", calls, victimVal, victimCard)
		}
	})

	t.Run("Y-topology A-B-C and B-D blocks A spoofing C toward D and spoofing D toward C at relay B", func(t *testing.T) {
		m := newArtifactRelayMesh(t, map[string]string{
			"member-a": "center-c",
			"relay-b":  "center-c",
			"center-c": "center-c",
			"member-d": "center-c",
		}, [][2]string{
			{"member-a", "relay-b"},
			{"relay-b", "center-c"},
			{"relay-b", "member-d"},
		})
		centerHost := m.hosts["center-c"]
		memberDHost := m.hosts["member-d"]
		centerHost.mu.Lock()
		centerHost.busState["mesh:member-d:assistant"] = map[string]string{"k1": "d-secret"}
		centerHost.cards["ix-victim"] = "mesh:member-d:assistant"
		centerHost.mu.Unlock()

		linkAOnB := m.peers["relay-b"].Link("member-a")

		runYAttacks := func(label string) {
			// Attack 1: A decrements TTL claiming From=center-c to inject settlements into member-d via B.
			for _, ttl := range []int{meshTTL - 1, 2, 1} {
				for _, tc := range []struct {
					method string
					params json.RawMessage
				}{
					{meshMethodArtifactsDraftSettled, draftParams},
					{meshMethodArtifactsStateSettled, stateParams},
				} {
					if _, err := m.peers["relay-b"].meshRelay(t.Context(), linkAOnB, meshRelayReq{
						To: "member-d", From: "center-c", TTL: ttl, Method: tc.method, Params: tc.params,
					}); err == nil {
						t.Fatalf("%s: relay B forwarded spoofed %s (From=center-c) from A to D at ttl=%d", label, tc.method, ttl)
					}
				}
			}

			// Attack 2: A decrements TTL claiming From=member-d to impersonate D toward center-c via B.
			for _, ttl := range []int{meshTTL - 1, 2, 1} {
				for _, tc := range []struct {
					method string
					params json.RawMessage
				}{
					{meshMethodArtifactsBus, busParams},
					{meshMethodArtifactsCardRaise, cardRaiseParams},
					{meshMethodArtifactsCardResolve, cardResolveParams},
				} {
					if _, err := m.peers["relay-b"].meshRelay(t.Context(), linkAOnB, meshRelayReq{
						To: "center-c", From: "member-d", TTL: ttl, Method: tc.method, Params: tc.params,
					}); err == nil {
						t.Fatalf("%s: relay B forwarded spoofed %s (From=member-d) from A to C at ttl=%d", label, tc.method, ttl)
					}
				}
			}
		}

		runYAttacks("clean-Y")
		// Even if A unilaterally lies that C and D are its neighbors, relay B must still reject before forwarding.
		m.setExtraNeighbors("member-a", "center-c", "member-d")
		runYAttacks("unilateral-lie-Y")

		memberDHost.mu.Lock()
		dRPCs := memberDHost.relayRPCsReceived
		dEvents := len(memberDHost.draftEvents) + len(memberDHost.stateEvents)
		memberDHost.mu.Unlock()
		centerHost.mu.Lock()
		cRPCs := centerHost.relayRPCsReceived
		cVal := centerHost.busState["mesh:member-d:assistant"]["k1"]
		cCard := centerHost.cards["ix-victim"]
		centerHost.mu.Unlock()
		if dRPCs != 0 || dEvents != 0 {
			t.Fatalf("Y attack leaked traffic to member-d: rpcs=%d events=%d", dRPCs, dEvents)
		}
		if cRPCs != 0 || cVal != "d-secret" || cCard != "mesh:member-d:assistant" {
			t.Fatalf("Y attack leaked traffic to center-c: rpcs=%d val=%q card=%q", cRPCs, cVal, cCard)
		}
	})

	t.Run("cross-group relay node rejected at endpoint and intermediate hop", func(t *testing.T) {
		// Direct cross-group relay: member-a (group C) -- rogue-x (group other-center) -- center-c (group C).
		m1 := newArtifactRelayMesh(t, map[string]string{
			"member-a": "center-c",
			"rogue-x":  "other-center",
			"center-c": "center-c",
		}, [][2]string{
			{"member-a", "rogue-x"},
			{"rogue-x", "center-c"},
		})
		if _, err := m1.peers["center-c"].meshRelay(t.Context(), m1.peers["center-c"].Link("rogue-x"), meshRelayReq{
			To: "center-c", From: "member-a", TTL: meshTTL - 1, Method: meshMethodArtifactsBus, Params: busParams,
		}); err == nil {
			t.Fatal("center accepted multi-hop artifacts.bus relayed via cross-group hub rogue-x")
		}
		if _, err := m1.peers["member-a"].meshRelay(t.Context(), m1.peers["member-a"].Link("rogue-x"), meshRelayReq{
			To: "member-a", From: "center-c", TTL: meshTTL - 1, Method: meshMethodArtifactsDraftSettled, Params: draftParams,
		}); err == nil {
			t.Fatal("member accepted multi-hop artifacts.draft.settled relayed via cross-group hub rogue-x")
		}

		// Indirect cross-group bridge: member-a (C) -- rogue-x (other-center) -- relay-b (C) -- center-c (C).
		m2 := newArtifactRelayMesh(t, map[string]string{
			"member-a": "center-c",
			"rogue-x":  "other-center",
			"relay-b":  "center-c",
			"center-c": "center-c",
		}, [][2]string{
			{"member-a", "rogue-x"},
			{"rogue-x", "relay-b"},
			{"relay-b", "center-c"},
		})
		if _, err := m2.peers["relay-b"].meshRelay(t.Context(), m2.peers["relay-b"].Link("rogue-x"), meshRelayReq{
			To: "center-c", From: "member-a", TTL: meshTTL - 1, Method: meshMethodArtifactsBus, Params: busParams,
		}); err == nil {
			t.Fatal("relay-b forwarded multi-hop artifacts.bus arriving from cross-group hub rogue-x")
		}
		if _, err := m2.peers["center-c"].meshRelay(t.Context(), m2.peers["center-c"].Link("relay-b"), meshRelayReq{
			To: "center-c", From: "member-a", TTL: meshTTL - 2, Method: meshMethodArtifactsBus, Params: busParams,
		}); err == nil {
			t.Fatal("center-c accepted path that only connects through cross-group hub rogue-x")
		}
	})

	t.Run("insufficient TTL budget and malformed TTL rejected", func(t *testing.T) {
		m := newArtifactRelayMesh(t, map[string]string{
			"member-a": "center-c",
			"relay-b":  "center-c",
			"relay-e":  "center-c",
			"center-c": "center-c",
		}, [][2]string{
			{"member-a", "relay-b"},
			{"relay-b", "relay-e"},
			{"relay-e", "center-c"},
		})
		// Distance from relay-e to member-a in G\{center-c} is 2, so TTL=meshTTL-1 (budget 1) must fail.
		if _, err := m.peers["center-c"].meshRelay(t.Context(), m.peers["center-c"].Link("relay-e"), meshRelayReq{
			To: "center-c", From: "member-a", TTL: meshTTL - 1, Method: meshMethodArtifactsBus, Params: busParams,
		}); err == nil {
			t.Fatal("expected center-c to reject artifacts.bus when dist(2) > meshTTL-ttl(1)")
		}
		// Exact budget TTL=meshTTL-2 (budget 2) succeeds.
		if _, err := m.peers["center-c"].meshRelay(t.Context(), m.peers["center-c"].Link("relay-e"), meshRelayReq{
			To: "center-c", From: "member-a", TTL: meshTTL - 2, Method: meshMethodArtifactsBus, Params: busParams,
		}); err != nil {
			t.Fatalf("expected center-c to accept artifacts.bus with exact budget TTL=meshTTL-2: %v", err)
		}

		// Same on settlement path: distance from relay-b to center-c in G\{member-a} is 2.
		if _, err := m.peers["member-a"].meshRelay(t.Context(), m.peers["member-a"].Link("relay-b"), meshRelayReq{
			To: "member-a", From: "center-c", TTL: meshTTL - 1, Method: meshMethodArtifactsStateSettled, Params: stateParams,
		}); err == nil {
			t.Fatal("expected member-a to reject artifacts.state.settled when dist(2) > meshTTL-ttl(1)")
		}
		if _, err := m.peers["member-a"].meshRelay(t.Context(), m.peers["member-a"].Link("relay-b"), meshRelayReq{
			To: "member-a", From: "center-c", TTL: meshTTL - 2, Method: meshMethodArtifactsStateSettled, Params: stateParams,
		}); err != nil {
			t.Fatalf("expected member-a to accept artifacts.state.settled with exact budget TTL=meshTTL-2: %v", err)
		}

		// Out-of-range TTL and first-hop mismatch rejected.
		for _, badTTL := range []int{0, -1, meshTTL + 1, meshTTL} {
			if _, err := m.peers["center-c"].meshRelay(t.Context(), m.peers["center-c"].Link("relay-e"), meshRelayReq{
				To: "center-c", From: "member-a", TTL: badTTL, Method: meshMethodArtifactsBus, Params: busParams,
			}); err == nil {
				t.Fatalf("expected bad TTL=%d rejected for multi-hop artifacts.bus", badTTL)
			}
		}

		// Wrong endpoint role and wrong settlement sender on multi-hop rejected before host handler.
		if _, err := m.peers["member-a"].meshRelay(t.Context(), m.peers["member-a"].Link("relay-b"), meshRelayReq{
			To: "member-a", From: "relay-e", TTL: meshTTL - 1, Method: meshMethodArtifactsBus, Params: busParams,
		}); err == nil {
			t.Fatal("expected member endpoint to reject multi-hop center callback artifacts.bus")
		}
		if _, err := m.peers["member-a"].meshRelay(t.Context(), m.peers["member-a"].Link("relay-b"), meshRelayReq{
			To: "member-a", From: "relay-e", TTL: meshTTL - 1, Method: meshMethodArtifactsDraftSettled, Params: draftParams,
		}); err == nil {
			t.Fatal("expected member endpoint to reject multi-hop settlement from non-center relay-e")
		}
		if _, err := m.peers["center-c"].meshRelay(t.Context(), m.peers["center-c"].Link("relay-e"), meshRelayReq{
			To: "center-c", From: "member-a", TTL: meshTTL - 2, Method: meshMethodArtifactsDraftSettled, Params: draftParams,
		}); err == nil {
			t.Fatal("expected center endpoint to reject multi-hop member settlement callback")
		}
	})

	t.Run("nil topology view and unconfirmed self-direct edge rejected", func(t *testing.T) {
		// Nil TopologyView rejects multi-hop on center, member, and intermediate relay.
		nilCenterHost := newArtifactMeshNodeHost("center-c", "center-c")
		nilCenterPeer := &peer{Host: nilCenterHost}
		nilCenterPeer.SetRunningGroup(true, Group{Center: "center-c", Term: 1})
		if _, err := nilCenterPeer.meshRelay(t.Context(), &peerLink{HubID: "relay-b"}, meshRelayReq{
			To: "center-c", From: "member-a", TTL: meshTTL - 1, Method: meshMethodArtifactsBus, Params: busParams,
		}); err == nil {
			t.Fatal("expected nil TopologyView to reject multi-hop artifacts.bus")
		}

		// Unconfirmed edge between self and directFrom (center lists relay-b, relay-b does not list center).
		asymRecs := map[string]*Record{
			"center-c": {HubID: "center-c", Center: "center-c", Neighbors: []Neighbor{{HubID: "relay-b", RTTMS: 5}}},
			"relay-b":  {HubID: "relay-b", Center: "center-c", Neighbors: []Neighbor{{HubID: "member-a", RTTMS: 5}}},
			"member-a": {HubID: "member-a", Center: "center-c", Neighbors: []Neighbor{{HubID: "relay-b", RTTMS: 5}}},
		}
		nilCenterHost.setRecords(asymRecs)
		nilCenterHost.view.Store(ComputeView(asymRecs["center-c"], asymRecs))
		if _, err := nilCenterPeer.meshRelay(t.Context(), &peerLink{HubID: "relay-b"}, meshRelayReq{
			To: "center-c", From: "member-a", TTL: meshTTL - 1, Method: meshMethodArtifactsBus, Params: busParams,
		}); err == nil {
			t.Fatal("expected asymmetric self-directFrom edge to reject multi-hop artifacts.bus")
		}
	})
}

func TestRapidMeshRelayArtifactsSymmetricRPF(t *testing.T) {
	centerMethods := []string{
		meshMethodArtifactsBus,
		meshMethodArtifactsCardRaise,
		meshMethodArtifactsCardResolve,
	}
	memberMethods := []string{
		meshMethodArtifactsDraftSettled,
		meshMethodArtifactsStateSettled,
	}
	allArtifactMethods := append(append([]string{}, centerMethods...), memberMethods...)
	allMethods := append(append([]string{}, allArtifactMethods...), "creds.revoked")
	oracleCenterMethod := func(m string) bool {
		return m == meshMethodArtifactsBus || m == meshMethodArtifactsCardRaise || m == meshMethodArtifactsCardResolve
	}
	oracleMemberMethod := func(m string) bool {
		return m == meshMethodArtifactsDraftSettled || m == meshMethodArtifactsStateSettled
	}
	oracleArtifactMethod := func(m string) bool {
		return oracleCenterMethod(m) || oracleMemberMethod(m)
	}

	hubPool := []string{"center-a", "m1", "m2", "m3", "m4", "outsider-x"}
	hubCenters := map[string]string{
		"center-a":   "center-a",
		"m1":         "center-a",
		"m2":         "center-a",
		"m3":         "center-a",
		"m4":         "center-a",
		"outsider-x": "other-center",
	}

	// Ground-truth oracle for same-group symmetric shortest-path distance excluding self.
	symDist := func(adj map[string]map[string]bool, expectedCenter, self, start, target string) int {
		inGrp := func(id string) bool {
			c, ok := hubCenters[id]
			return ok && (id == expectedCenter || c == expectedCenter)
		}
		if !inGrp(self) || !inGrp(start) || !inGrp(target) {
			return -1
		}
		if !adj[self][start] || !adj[start][self] {
			return -1
		}
		type item struct {
			id   string
			dist int
		}
		visited := map[string]bool{self: true, start: true}
		q := []item{{id: start, dist: 0}}
		for len(q) > 0 {
			cur := q[0]
			q = q[1:]
			for _, next := range hubPool {
				if visited[next] || !inGrp(next) {
					continue
				}
				if !adj[cur.id][next] || !adj[next][cur.id] {
					continue
				}
				if next == target {
					return cur.dist + 1
				}
				visited[next] = true
				q = append(q, item{id: next, dist: cur.dist + 1})
			}
		}
		return -1
	}

	var (
		validDirectOK       int
		validTwoHopOK       int
		validThreePlusHopOK int
		blockedDisconnected int
		blockedUnilateral   int
		blockedCrossGroup   int
		blockedTTLBudget    int
		blockedRelaySpoof   int
		validRelayForwardOK int
	)
	validMultiByMethod := make(map[string]int, len(allArtifactMethods))
	blockedMultiByMethod := make(map[string]int, len(allArtifactMethods))

	stepsPerCheck := 80
	if testing.Short() {
		stepsPerCheck = 140
	}

	rapid.Check(t, func(rt *rapid.T) {
		for range stepsPerCheck {
			// Generate a random directed neighbor table so graphs contain symmetric links,
			// unilateral lies, disconnected stars, chains, and cross-group bridges.
			adj := make(map[string]map[string]bool, len(hubPool))
			for _, u := range hubPool {
				adj[u] = make(map[string]bool, len(hubPool))
			}
			for i, u := range hubPool {
				for j := i + 1; j < len(hubPool); j++ {
					v := hubPool[j]
					mode := rapid.IntRange(0, 4).Draw(rt, "edgeMode")
					switch mode {
					case 0, 1: // symmetric edge (~40%)
						adj[u][v] = true
						adj[v][u] = true
					case 2: // unilateral u -> v
						adj[u][v] = true
					case 3: // unilateral v -> u
						adj[v][u] = true
					}
				}
			}

			recs := make(map[string]*Record, len(hubPool))
			for _, u := range hubPool {
				var nbs []Neighbor
				for _, v := range hubPool {
					if adj[u][v] {
						nbs = append(nbs, Neighbor{HubID: v, RTTMS: 5})
					}
				}
				recs[u] = &Record{HubID: u, Center: hubCenters[u], Neighbors: nbs}
			}

			method := rapid.SampledFrom(allMethods).Draw(rt, "method")
			role := rapid.IntRange(0, 2).Draw(rt, "role") // 0: center endpoint, 1: member endpoint, 2: intermediate relay
			var selfID string
			switch role {
			case 0:
				selfID = "center-a"
			case 1:
				selfID = rapid.SampledFrom([]string{"m1", "m2"}).Draw(rt, "memberSelf")
			default:
				selfID = rapid.SampledFrom([]string{"m1", "m2", "center-a"}).Draw(rt, "relaySelf")
			}

			var directFrom, claimedFrom string
			membersOnly := []string{"m1", "m2", "m3", "m4"}
			allHubsOrEmpty := append([]string{""}, hubPool...)
			switch {
			case role == 0 && oracleCenterMethod(method) && rapid.Bool().Draw(rt, "biasCenterMembers"):
				directFrom = rapid.SampledFrom(membersOnly).Draw(rt, "directMember")
				claimedFrom = rapid.SampledFrom(membersOnly).Draw(rt, "claimedMember")
			case role == 1 && oracleMemberMethod(method) && rapid.Bool().Draw(rt, "biasMemberSettlement"):
				directFrom = rapid.SampledFrom(append([]string{"center-a"}, membersOnly...)).Draw(rt, "directSettlement")
				claimedFrom = "center-a"
			default:
				directFrom = rapid.SampledFrom(allHubsOrEmpty).Draw(rt, "directFrom")
				claimedFrom = rapid.SampledFrom(allHubsOrEmpty).Draw(rt, "claimedFrom")
			}
			var ttl int
			if rapid.Bool().Draw(rt, "tightTTL") {
				ttl = rapid.SampledFrom([]int{meshTTL - 2, meshTTL - 1, meshTTL}).Draw(rt, "ttlEdge")
			} else {
				ttl = rapid.IntRange(0, meshTTL+1).Draw(rt, "ttl")
			}

			host := newArtifactMeshNodeHost(selfID, hubCenters[selfID])
			host.setRecords(recs)
			host.view.Store(ComputeView(recs[selfID], recs))
			host.busState["mesh:m1:assistant"] = map[string]string{"k1": "orig-m1"}
			host.cards["ix-m1"] = "mesh:m1:assistant"

			p := &peer{Host: host}
			p.SetRunningGroup(true, Group{Center: hubCenters[selfID], Term: 1})

			var link *peerLink
			if directFrom != "" {
				link = &peerLink{HubID: directFrom}
			}

			var params json.RawMessage
			switch method {
			case meshMethodArtifactsBus:
				params = json.RawMessage(`{"method":"set","manager_id":"assistant","key":"k1","value":"mutated"}`)
			case meshMethodArtifactsCardRaise:
				params = json.RawMessage(`{"manager_id":"assistant","id":"ix-new"}`)
			case meshMethodArtifactsCardResolve:
				params = json.RawMessage(`{"manager_id":"assistant","id":"ix-m1"}`)
			case "creds.revoked":
				params = json.RawMessage(`{"tokens":[]}`)
			default:
				params = json.RawMessage(`{"manager_id":"assistant","event_id":"ev-1"}`)
			}

			if role == 2 {
				// Intermediate forwarding test: pick a reachable target != self and != directFrom.
				target := ""
				for _, cand := range hubPool {
					if cand == selfID || cand == directFrom {
						continue
					}
					if next := host.View().Next(cand); next != "" && next != directFrom {
						target = cand
						break
					}
				}
				if target == "" || !oracleArtifactMethod(method) {
					continue
				}
				nextHop := host.View().Next(target)
				c1, c2 := net.Pipe()
				r1 := rpc.New("sender", c1)
				r2 := rpc.New("next", c2)
				var forwarded atomic.Int32
				r2.OnRequest = func(_ context.Context, m string, _ json.RawMessage) (any, error) {
					forwarded.Add(1)
					return map[string]any{"ok": true}, nil
				}
				pipeCtx, pipeCancel := context.WithCancel(t.Context())
				go func() { _ = r1.Serve(pipeCtx, c1) }()
				go func() { _ = r2.Serve(pipeCtx, c2) }()
				p.SetLink(nextHop, &peerLink{HubID: nextHop, Ctx: pipeCtx, RPC: r1})

				_, err := p.meshRelay(t.Context(), link, meshRelayReq{
					To: target, From: claimedFrom, TTL: ttl, Method: method, Params: params,
				})

				pipeCancel()
				_ = c1.Close()
				_ = c2.Close()
				r1.Close(nil)
				r2.Close(nil)

				validEnv := ttl >= 2 && ttl <= meshTTL && claimedFrom != "" && claimedFrom != selfID && directFrom != "" && directFrom != selfID &&
					(ttl != meshTTL || claimedFrom == directFrom)
				wantForward := false
				if validEnv {
					if directFrom == claimedFrom {
						wantForward = true
					} else {
						expectedCenter := hubCenters[selfID]
						roleSenderOK := (oracleCenterMethod(method) && claimedFrom != expectedCenter) ||
							(oracleMemberMethod(method) && claimedFrom == expectedCenter)
						dist := symDist(adj, expectedCenter, selfID, directFrom, claimedFrom)
						wantForward = roleSenderOK && dist >= 1 && dist <= meshTTL-ttl
					}
				}
				if (err == nil) != wantForward || (forwarded.Load() > 0) != wantForward {
					rt.Fatalf("relay self=%s target=%s method=%s direct=%q claimed=%q ttl=%d: err=%v forwarded=%d wantForward=%t",
						selfID, target, method, directFrom, claimedFrom, ttl, err, forwarded.Load(), wantForward)
				}
				if wantForward && directFrom != claimedFrom {
					validRelayForwardOK++
				}
				if validEnv && directFrom != claimedFrom && !wantForward {
					blockedRelaySpoof++
				}
				continue
			}

			// Endpoint test (center or member).
			_, err := p.meshRelay(t.Context(), link, meshRelayReq{
				To: selfID, From: claimedFrom, TTL: ttl, Method: method, Params: params,
			})

			validTTL := ttl >= 1 && ttl <= meshTTL
			validCaller := claimedFrom != "" && claimedFrom != selfID
			firstHopOK := ttl != meshTTL || (directFrom != "" && claimedFrom == directFrom)
			passesEnv := validTTL && validCaller && firstHopOK

			if method == "creds.revoked" {
				if (err == nil) != passesEnv {
					rt.Fatalf("endpoint creds.revoked self=%s direct=%q claimed=%q ttl=%d: err=%v wantOK=%t",
						selfID, directFrom, claimedFrom, ttl, err, passesEnv)
				}
				continue
			}

			isCenter := selfID == hubCenters[selfID]
			expectedCenter := hubCenters[selfID]
			wantReachHost := false
			dist := -1
			if passesEnv && directFrom != "" && directFrom != selfID {
				if directFrom == claimedFrom {
					wantReachHost = true
				} else {
					roleMatch := (oracleCenterMethod(method) && isCenter && claimedFrom != expectedCenter) ||
						(oracleMemberMethod(method) && !isCenter && claimedFrom == expectedCenter)
					dist = symDist(adj, expectedCenter, selfID, directFrom, claimedFrom)
					wantReachHost = roleMatch && dist >= 1 && dist <= meshTTL-ttl
				}
			}

			wantSuccess := false
			if wantReachHost {
				if oracleCenterMethod(method) {
					wantSuccess = isCenter && hubCenters[claimedFrom] == selfID && claimedFrom != selfID
				} else {
					wantSuccess = !isCenter && claimedFrom == expectedCenter
				}
			}

			gotCalls := host.busCalls + host.cardRaiseCalls + host.cardResolveCalls + host.draftSettledCalls + host.stateSettledCalls
			if wantReachHost {
				if gotCalls != 1 {
					rt.Fatalf("endpoint self=%s method=%s direct=%q claimed=%q ttl=%d: calls=%d want 1 (err=%v)",
						selfID, method, directFrom, claimedFrom, ttl, gotCalls, err)
				}
				if host.lastFrom != claimedFrom {
					rt.Fatalf("endpoint self=%s method=%s saw from=%q, want claimedFrom=%q (direct=%q)",
						selfID, method, host.lastFrom, claimedFrom, directFrom)
				}
			} else if gotCalls != 0 {
				rt.Fatalf("endpoint self=%s method=%s direct=%q claimed=%q ttl=%d: blocked call reached host (%d)",
					selfID, method, directFrom, claimedFrom, ttl, gotCalls)
			}

			if (err == nil) != wantSuccess {
				rt.Fatalf("endpoint self=%s method=%s direct=%q claimed=%q ttl=%d dist=%d: err=%v wantSuccess=%t",
					selfID, method, directFrom, claimedFrom, ttl, dist, err, wantSuccess)
			}

			if isCenter && claimedFrom != "m1" {
				if host.busState["mesh:m1:assistant"]["k1"] != "orig-m1" || host.cards["ix-m1"] != "mesh:m1:assistant" {
					rt.Fatalf("m1 namespace mutated by claimed=%q direct=%q method=%s", claimedFrom, directFrom, method)
				}
			}

			if wantSuccess {
				if directFrom == claimedFrom {
					validDirectOK++
				} else {
					validMultiByMethod[method]++
					if dist == 1 {
						validTwoHopOK++
					} else if dist >= 2 {
						validThreePlusHopOK++
					}
				}
			} else if passesEnv && directFrom != "" && directFrom != selfID && directFrom != claimedFrom {
				blockedMultiByMethod[method]++
				if directFrom == "outsider-x" || claimedFrom == "outsider-x" {
					blockedCrossGroup++
				} else if dist > meshTTL-ttl && dist >= 1 {
					blockedTTLBudget++
				} else if dist < 0 {
					blockedDisconnected++
					if adj[directFrom][claimedFrom] != adj[claimedFrom][directFrom] {
						blockedUnilateral++
					}
				}
			}
		}
	})

	minBound := 3
	if testing.Short() {
		minBound = 1
	}
	if validDirectOK < minBound || validTwoHopOK < minBound || validThreePlusHopOK < minBound ||
		blockedDisconnected < minBound || blockedUnilateral < minBound || blockedCrossGroup < minBound ||
		blockedTTLBudget < minBound || blockedRelaySpoof < minBound || validRelayForwardOK < minBound {
		t.Fatalf("insufficient RPF property coverage (min=%d): direct=%d hop2=%d hop3+=%d disc=%d unilat=%d xgrp=%d ttl=%d relaySpoof=%d relayFwd=%d",
			minBound, validDirectOK, validTwoHopOK, validThreePlusHopOK,
			blockedDisconnected, blockedUnilateral, blockedCrossGroup,
			blockedTTLBudget, blockedRelaySpoof, validRelayForwardOK)
	}
	for _, m := range allArtifactMethods {
		if validMultiByMethod[m] < minBound || blockedMultiByMethod[m] < minBound {
			t.Fatalf("insufficient per-method RPF coverage for %s (min=%d): validMulti=%d blockedMulti=%d",
				m, minBound, validMultiByMethod[m], blockedMultiByMethod[m])
		}
	}
}
