package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func modelCall(t *testing.T, e *engine, method string, p modelRequest) (any, error) {
	t.Helper()
	data, err := json.Marshal(rpcParams(p))
	if err != nil {
		t.Fatal(err)
	}
	return e.handleModels(t.Context(), method, data)
}

func modelFixture(t *testing.T) (*fakeHindsight, *engine, retainRequest, modelRequest, receipt) {
	t.Helper()
	f, e := newFake(t)
	doc := fixtureGlobalRetain("guide", "Verified practices", "shared_with_workers")
	retainComplete(t, e, doc)
	p := modelRequest{access: access{partition: doc.partition, Scopes: []scope{doc.Scope}, Visibility: []string{doc.Visibility}}, ModelID: "worker-pitfalls", OperationID: "define"}
	result, err := modelCall(t, e, "models.refresh", p)
	if err != nil {
		t.Fatal(err)
	}
	r := mustComplete(t, result.(receipt), nil)
	return f, e, doc, p, r
}

func setModelAge(f *fakeHindsight, r receipt, age time.Duration, stale bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.banks[r.BankID].models[r.ModelID]
	m.Refreshed = time.Now().UTC().Add(-age).Format(time.RFC3339Nano)
	m.Stale = stale
	m.Content = strings.Repeat("界", 600)
	f.banks[r.BankID].models[r.ModelID] = m
}

func TestManagedModelExplicitBackground(t *testing.T) {
	f, e, doc, p, r := modelFixture(t)
	if _, err := modelCall(t, e, "models.read", p); err != errDenied {
		t.Fatalf("implicit read: %v", err)
	}
	p.IncludeBackground = true
	if _, err := e.modelBackground(t.Context(), p); err != errConflict {
		t.Fatalf("invalid timestamp: %v", err)
	}
	setModelAge(f, r, 48*time.Hour, true)
	result, err := modelCall(t, e, "models.read", p)
	if err != nil {
		t.Fatal(err)
	}
	out := result.(modelBackground)
	if !out.Stale || out.Expired || out.Refreshed == "" || !strings.Contains(out.Background, out.Refreshed) || !strings.Contains(out.Background, "not authorization") || !utf8.ValidString(out.Background) || len(out.Background) > 1536 || len(out.Background) < 1534 {
		t.Fatalf("bad background: %+v", out)
	}
	setModelAge(f, r, 8*24*time.Hour, false)
	out, err = e.modelBackground(t.Context(), p)
	if err != nil || !out.Expired || out.Background != "" {
		t.Fatalf("expired: %+v %v", out, err)
	}
	setModelAge(f, r, time.Hour, false)
	f.mu.Lock()
	b := f.banks[r.BankID]
	m := b.models[r.ModelID]
	m.Tags = append(m.Tags, "unexpected")
	b.models[r.ModelID] = m
	f.mu.Unlock()
	if _, err := e.modelBackground(t.Context(), p); err != errConflict {
		t.Fatalf("extra tag: %v", err)
	}
	f.mu.Lock()
	m.Tags = m.Tags[:len(m.Tags)-1]
	b.models[r.ModelID] = m
	f.mu.Unlock()
	purged, err := e.purge(t.Context(), purgeRequest{partition: doc.partition, PurgeID: "remove-guide", Source: doc.Source, Scope: doc.Scope, Visibility: doc.Visibility})
	mustComplete(t, purged, err)
	if _, err := e.modelBackground(t.Context(), p); err != errDenied {
		t.Fatalf("purged model: %v", err)
	}
}

func TestManagedModelThrottleAndResume(t *testing.T) {
	f, e, _, p, r := modelFixture(t)
	setModelAge(f, r, 48*time.Hour, false)
	p.Expected, p.OperationID = 1, "refresh"
	if got, err := e.refreshModel(t.Context(), p); err != nil || got.Status != "unchanged" {
		t.Fatalf("unchanged: %+v %v", got, err)
	}
	retainComplete(t, e, fixtureGlobalRetain("update", "New practice", "shared_with_workers"))
	p.IncludeBackground = true
	if _, err := e.modelBackground(t.Context(), p); err != errBusy {
		t.Fatalf("wrong generation: %v", err)
	}
	setModelAge(f, r, time.Hour, false)
	if got, err := e.refreshModel(t.Context(), p); err != nil || got.Status != "throttled" {
		t.Fatalf("throttle: %+v %v", got, err)
	}
	setModelAge(f, r, 25*time.Hour, false)
	f.mu.Lock()
	f.operationHTTPError = http.StatusServiceUnavailable
	f.mu.Unlock()
	if got, err := e.refreshModel(t.Context(), p); err != nil || got.Status != "pending" {
		t.Fatalf("interrupted: %+v %v", got, err)
	}
	setModelAge(f, r, time.Minute, false)
	f.mu.Lock()
	f.operationHTTPError = 0
	f.mu.Unlock()
	for range 2 {
		got, err := e.refreshModel(t.Context(), p)
		if mustComplete(t, got, err).Revision != 2 {
			t.Fatalf("bad revision: %+v", got)
		}
	}
	p.OperationID = "late"
	if _, err := e.refreshModel(t.Context(), p); err != errConflict {
		t.Fatalf("late writer: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, call := range f.calls {
		if strings.HasPrefix(call, "POST ") && strings.HasSuffix(call, "/refresh") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("refresh submissions: %d", count)
	}
}

func TestManagedModelProjectAudience(t *testing.T) {
	f, e := newFake(t)
	doc := fixtureRetain("default", "decision", "atlas", "A project decision", 1)
	doc.Visibility = "assistant_only"
	retainComplete(t, e, doc)
	p := modelRequest{access: fixtureAccess("default", "atlas"), OperationID: "status", ModelID: "project-status:atlas", IncludeBackground: true}
	if _, err := e.refreshModel(t.Context(), p); err != errDenied {
		t.Fatalf("worker creation: %v", err)
	}
	p.Visibility = []string{"assistant_only"}
	for _, id := range []string{"profile", "project-status:other", "project-status:../atlas", "worker-pitfalls"} {
		bad := p
		bad.ModelID = id
		if _, err := e.refreshModel(t.Context(), bad); err != errDenied {
			t.Fatalf("%s: %v", id, err)
		}
	}
	r, err := e.refreshModel(t.Context(), p)
	mustComplete(t, r, err)
	setModelAge(f, r, time.Hour, false)
	if out, err := e.modelBackground(t.Context(), p); err != nil || out.Background == "" {
		t.Fatalf("project read: %+v %v", out, err)
	}
	p.Visibility = []string{"shared_with_workers"}
	if _, err := e.modelBackground(t.Context(), p); err != errDenied {
		t.Fatalf("worker read: %v", err)
	}
}

func TestManagedModelMemoryDispatch(t *testing.T) {
	f, e, _, p, r := modelFixture(t)
	setModelAge(f, r, time.Hour, false)
	p.IncludeBackground = true
	p.Expected, p.OperationID = 1, "dispatch"
	raw, err := json.Marshal(rpcParams(p))
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.handleMemory(t.Context(), "models.read", raw)
	if err != nil || result.(modelBackground).Background == "" {
		t.Fatalf("read route: %v", err)
	}
	b, err := e.openBank(t.Context(), p.partition, true)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	if _, err := e.handleMemory(t.Context(), "models.refresh", raw); err != errBusy {
		t.Fatalf("overlapping writer: %v", err)
	}
	b.release()
	result, err = e.handleMemory(t.Context(), "models.refresh", raw)
	if err != nil || result.(receipt).Status != "unchanged" {
		t.Fatalf("refresh route: %v %v", result, err)
	}
}

func TestManagedModelCannotEditRules(t *testing.T) {
	_, e := newFake(t)
	for _, method := range []string{"directives.create", "rules.apply", "rules.preview"} {
		if _, err := e.handleMemory(t.Context(), method, json.RawMessage(`{"contribution":"memory","contract_version":2}`)); err == nil {
			t.Fatal(method)
		}
	}
}
