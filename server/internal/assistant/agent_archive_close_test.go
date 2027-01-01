//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	agentarchive "github.com/nwverse/persona/server/internal/assistant/agent/archive"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestArchiveAndCloseHTTP(t *testing.T) {
	ft, row := closeTestService(t, nil)
	post := func(path, role string) (int, map[string]any) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.Header.Set(RoleHeader, role)
		ft.s.ServeHTTP(w, r)
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v %s", path, err, w.Body)
		}
		return w.Code, body
	}
	if code, _ := post("/api/v1/sessions/mac/"+row.SessionID+"/archive?close=1", "answer"); code != http.StatusForbidden {
		t.Fatalf("answer role closed an agent: %d", code)
	}
	ft.f.mu.Lock()
	ft.f.retireErr = &rpc.Error{Code: "not_retirable", Message: "this engine continues sessions itself"}
	ft.f.mu.Unlock()
	code, body := post("/api/v1/sessions/mac/"+row.SessionID+"/archive?close=1", roleFull)
	closeBody, _ := body["close"].(map[string]any)
	if code != http.StatusOK || body["archived"] != true || closeBody["closed"] != false || closeBody["outcome"] != agentarchive.CloseRefused ||
		closeBody["reason"] == "" || closeBody["detail"] != "this engine continues sessions itself" {
		t.Fatalf("refused close: %d %+v", code, body)
	}
	if code, body = post("/api/v1/sessions/mac/"+row.SessionID+"/unarchive", roleFull); code != http.StatusOK {
		t.Fatalf("restore: %d %+v", code, body)
	}
	ft.f.mu.Lock()
	ft.f.retireErr = nil
	ft.f.mu.Unlock()
	code, body = post("/api/v1/sessions/mac/"+row.SessionID+"/archive?close=1", roleFull)
	closeBody, _ = body["close"].(map[string]any)
	if code != http.StatusOK || closeBody["closed"] != true || closeBody["outcome"] != agentarchive.CloseClosed || closeBody["reason"] != nil {
		t.Fatalf("closed: %d %+v", code, body)
	}
	busy := row
	busy.Status, busy.State = proto.StatusWorking, proto.StateWorking
	busy.SessionID = "busy"
	ft.d.setSessions("mac", []proto.Session{row, busy})
	if code, body = post("/api/v1/sessions/mac/busy/archive?close=1", roleFull); code != http.StatusConflict || body["code"] != "agent_busy" {
		t.Fatalf("busy: %d %+v", code, body)
	}
}
