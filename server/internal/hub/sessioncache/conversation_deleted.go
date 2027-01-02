package sessioncache

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func DeletedCall(method string, params any, kept func() []proto.Session, deleted func(string) bool) error {
	if method == "session.unwatch" {
		return nil
	}
	marked := false
	for _, row := range kept() {
		if row.IsDeleted() {
			marked = true
			break
		}
	}
	if !marked {
		return nil
	}
	raw, _ := json.Marshal(params)
	var p struct {
		SessionID string `json:"session_id"`
		Resume    string `json:"resume_session_id"`
		New       string `json:"new_session_id"`
	}
	_ = json.Unmarshal(raw, &p)
	for _, id := range [...]string{p.SessionID, p.Resume, p.New} {
		if id != "" && deleted(id) {
			return &rpc.Error{Code: "conversation_deleted", Message: i18n.T("en", "assistant-conversation_delete.deleted")}
		}
	}
	return nil
}

func DeletedConversationEvent(machine, id string) proto.ConversationDeletedEvent {
	return proto.NewConversationDeletedEvent(wireids.MachineID(machine), wireids.SessionID(id))
}

// LockNew holds exactly the incoming first deletions, in the same order as a multi-session read.
func (c *Conversations) LockNew(list []proto.Session, deleted func(string) bool) func() {
	var ids []string
	for i := range list {
		if row := &list[i]; row.IsDeleted() && !deleted(row.SessionID) {
			ids = append(ids, row.SessionID)
		}
	}
	if len(ids) == 0 {
		return func() {}
	}
	slices.Sort(ids)
	var unlock []func()
	for _, id := range slices.Compact(ids) {
		unlock = append(unlock, c.LockResponse(id))
	}
	return func() {
		for i := len(unlock) - 1; i >= 0; i-- {
			unlock[i]()
		}
	}
}

// Observe records the manager's inventory under the machine list lock.
func (c *Conversations) Observe(list []proto.Session) {
	for i := range list {
		if list[i].IsDeleted() {
			c.remember(list[i])
		}
	}
}

func (c *Conversations) remember(row proto.Session) {
	if c.rows == nil {
		c.rows = make(map[string]proto.Session)
	}
	c.rows[row.SessionID] = row
}

// Acknowledge installs a scrubbed row before the HTTP success can be sent.
// The local list update cannot outlive the lock or the session's fence.
func (c *Conversations) Acknowledge(mu sync.Locker, row proto.Session, sessions *[]proto.Session, invalidate func()) {
	defer c.LockResponse(row.SessionID)()
	mu.Lock()
	defer mu.Unlock()
	c.remember(row)
	*sessions = c.overlay(*sessions)
	invalidate()
}

func (c *Conversations) overlay(list []proto.Session) []proto.Session {
	if len(c.rows) == 0 {
		return list
	}
	return OverlayDeleted(list, c.rows)
}

// Inventory overlays even a delayed snapshot. Retain bytes only for live rows.
func (c *Conversations) Inventory(list []proto.Session, raws []string) ([]proto.Session, map[string]string) {
	live := LiveRawsByID(list, raws, c.rows)
	return c.overlay(list), live
}

// Contains is read under the machine list lock.
func (c *Conversations) Contains(id string) bool { _, ok := c.rows[id]; return ok }

// DeletionReply validates a manager acknowledgement before the hub can return 200.
func DeletionReply(manager string, r *http.Request, requestBody []byte, res assistantwire.HTTPResponse,
	owner func(string) (string, string), lang func(*http.Request) i18n.Lang) (proto.Session, bool, error) {
	id, ok := strings.CutPrefix(r.URL.Path, "/api/v1/assistant/conversations/")
	if !ok || id == "" || strings.Contains(id, "/") || r.Method != http.MethodDelete || res.Status != http.StatusOK {
		return proto.Session{}, false, nil
	}
	var request struct {
		Machine string `json:"machine_id"`
	}
	var result struct {
		OK      bool `json:"ok"`
		Deleted bool `json:"deleted"`
	}
	if json.Unmarshal(requestBody, &request) != nil || json.Unmarshal(res.Body, &result) != nil || !result.OK || !result.Deleted {
		return proto.Session{}, false, errors.New("invalid conversation deletion acknowledgement")
	}
	mid, actual := owner(request.Machine)
	if mid == "" || actual != manager {
		return proto.Session{}, false, errors.New("conversation deletion acknowledgement belongs to another manager")
	}
	row := proto.Session{MachineID: mid, SessionID: id, Assistant: true, Status: proto.StatusOffline, Title: i18n.T(lang(r), "assistant-conversation_delete.deleted")}
	row.SetDeleted(true)
	return row, true, nil
}
