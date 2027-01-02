package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/phonewrite/phonewritestore"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type phoneWriteStore interface {
	FindQueuedPhoneWrite(ctx context.Context, tool string, args json.RawMessage) (*phonewritestore.PhoneWrite, error)
	EnqueuePhoneWrite(ctx context.Context, id, tool string, args json.RawMessage) (*phonewritestore.PhoneWrite, error)
	PhoneWrites(ctx context.Context) ([]phonewritestore.PhoneWrite, error)
	QueuedPhoneWrites(ctx context.Context) ([]phonewritestore.PhoneWrite, error)
	ClaimPhoneWrite(ctx context.Context, id string) (bool, error)
	FinishPhoneWrite(ctx context.Context, id, state string, result json.RawMessage) error
	CancelPhoneWrite(ctx context.Context, id string) (*phonewritestore.PhoneWrite, error)
	RecoverPhoneWrites(ctx context.Context) error
}

func (h *Hub) phoneWriteStore() phoneWriteStore {
	s, _ := phonewritestore.Resolve[phoneWriteStore](h.store)
	return s
}

type phoneWriteQueue struct {
	mu         sync.Mutex
	wake, done chan struct{}
}

func (h *Hub) startPhoneWrites(ctx context.Context) error {
	h.phoneWrites.mu.Lock()
	defer h.phoneWrites.mu.Unlock()
	if h.phoneWrites.wake != nil {
		return nil
	}
	if st := h.phoneWriteStore(); !h.admin.dr.Quarantined() && st != nil {
		recoverCtx, cancel := context.WithTimeout(ctx, phoneToolsTimeout)
		err := st.RecoverPhoneWrites(recoverCtx)
		cancel()
		if err != nil {
			return err
		}
	}
	h.phoneWrites.wake = make(chan struct{}, 1)
	h.phoneWrites.done = make(chan struct{})
	h.nodeWorkers.Add(1)
	go func() {
		defer h.nodeWorkers.Done()
		defer close(h.phoneWrites.done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			// A snapshot pauses the hub's writers; what is due is delivered after resume (quiesce.go).
			if !h.admin.dr.Quarantined() && h.quiesce.begin() {
				h.deliverPhoneWrites(ctx)
				h.quiesce.end()
			}
			select {
			case <-ctx.Done():
				return
			case <-h.phoneWrites.wake:
			case <-ticker.C:
			}
		}
	}()
	return nil
}

// Registration never waits for the delivery loop or its database reads.
func (h *Hub) wakePhoneWrites() {
	h.phoneWrites.mu.Lock()
	defer h.phoneWrites.mu.Unlock()
	select {
	case h.phoneWrites.wake <- struct{}{}:
	default:
	}
}

func (h *Hub) enqueuePhoneWrite(ctx context.Context, name string, args json.RawMessage) proto.ToolResult {
	if h.admin.dr.Quarantined() {
		return proto.TextResult("Phone write queue unavailable during DR quarantine safe mode.", true)
	}
	if st := h.phoneWriteStore(); st == nil {
		return proto.TextResult("Phone write queue unavailable: no database.", true)
	} else {
		hints := h.phoneDeviceHints()
		skipIPad := taskcaps.PhoneToolSkipsIPad(name)
		h.mu.Lock()
		known := false
		for _, reg := range h.phoneTools {
			if skipIPad && h.isRegIPadLocked(reg, hints) {
				continue
			}
			for _, tool := range reg.Tools {
				known = known || tool.Name == name
			}
		}
		h.mu.Unlock()
		if !known {
			return proto.TextResult("This phone write tool has no registered provider. Open the Persona app to register it first.", true)
		}
		ctx, cancel := context.WithTimeout(ctx, phoneToolsTimeout)
		defer cancel()
		write, err := st.EnqueuePhoneWrite(ctx, randomHex(16), name, args)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		h.wakePhoneWrites()
		go h.requestPhoneWake(name)
		return phoneWriteResult(write)
	}
}

func phoneQueueOption(name string, args json.RawMessage) (json.RawMessage, bool, error) {
	var object map[string]json.RawMessage
	// Preserve the original call for tools that have no queue option, including its validation on the phone.
	if json.Unmarshal(args, &object) != nil || object == nil {
		return args, false, nil
	}
	option, exists := object["queue_if_offline"]
	if !exists {
		return args, false, nil
	}
	var enabled bool
	if string(option) == "null" || json.Unmarshal(option, &enabled) != nil {
		return nil, false, errors.New("queue_if_offline must be a boolean")
	}
	if enabled && !phoneConfirmedTools[name] {
		return nil, false, errors.New("Only phone writes that require confirmation can be queued")
	}
	delete(object, "queue_if_offline")
	args, err := json.Marshal(object)
	return args, enabled, err
}

func (h *Hub) withPhoneWriteTools(tools []proto.Tool) []proto.Tool {
	for i, tool := range tools {
		if !phoneConfirmedTools[tool.Name] {
			continue
		}
		var schema map[string]json.RawMessage
		if json.Unmarshal(tool.InputSchema, &schema) != nil || schema == nil {
			continue
		}
		var properties map[string]json.RawMessage
		_ = json.Unmarshal(schema["properties"], &properties)
		if properties == nil {
			properties = map[string]json.RawMessage{}
		}
		properties["queue_if_offline"], _ = json.Marshal(struct {
			Default     bool   `json:"default"`
			Description string `json:"description"`
			JSONType    string `json:"type"`
		}{JSONType: "boolean", Description: prompts.RenderPhoneQueueOption()})
		schema["properties"], _ = json.Marshal(properties)
		tools[i].InputSchema, _ = json.Marshal(schema)
		tools[i].Description = prompts.RenderPhoneQueuedWrite(tool.Description)
	}
	if h.store != nil {
		for _, name := range []string{"phone_write_queue_list", "phone_write_queue_cancel"} {
			tool := prompts.Tool(name)
			tools = append(tools, proto.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
		}
	}
	return tools
}

func (h *Hub) deliverPhoneWrites(ctx context.Context) {
	st := h.phoneWriteStore()
	if h.admin.dr.Quarantined() || st == nil {
		return
	}
	for ctx.Err() == nil {
		readCtx, cancel := context.WithTimeout(ctx, phoneToolsTimeout)
		writes, err := st.QueuedPhoneWrites(readCtx)
		cancel()
		if err != nil {
			h.logf("read phone write queue: %v", err)
			return
		}
		access := h.defaultModuleState()
		var next *phonewritestore.PhoneWrite
		var phone *client
		for i := range writes {
			if policy, declared := taskcaps.PhoneToolPolicyFor(writes[i].Tool); declared && !access.Allowed(policy) {
				continue
			}
			if phone = h.queuedWriteClient(writes[i].Tool); phone != nil { // the primary device only, when it offers the tool
				next = &writes[i]
				break
			}
		}
		if next == nil {
			return
		}
		claimCtx, cancel := context.WithTimeout(ctx, phoneToolsTimeout)
		claimed, err := st.ClaimPhoneWrite(claimCtx, next.ID)
		cancel()
		if err != nil {
			h.logf("claim phone write: %v", err)
			return
		}
		if !claimed {
			continue
		} // Cancel won the race; nothing was sent.
		result, state := h.deliverPhoneWrite(ctx, phone, next)
		raw, _ := json.Marshal(result)
		if len(raw) > phonewritestore.PhoneWriteResultLimit {
			raw, _ = json.Marshal(proto.TextResult("The phone result exceeded the retained result limit (64 KiB). Check the receipt state and verify on the phone before repeating a write.", result.IsError))
		}
		// A disconnected caller or a stopping hub must not erase the outcome of an accepted write.
		finishCtx, cancel := context.WithTimeout(context.Background(), phoneToolsTimeout)
		err = st.FinishPhoneWrite(finishCtx, next.ID, state, raw)
		cancel()
		if err != nil {
			h.logf("record phone write result: %v", err)
			return
		}
	}
}

func (h *Hub) deliverPhoneWrite(ctx context.Context, phone *client, write *phonewritestore.PhoneWrite) (proto.ToolResult, string) {
	id := randomHex(16)
	ch, finish := h.phoneReplies.Begin(id)
	defer finish()
	ctx, cancel := context.WithTimeout(ctx, phoneConfirmWait)
	defer cancel()
	select {
	case <-ctx.Done():
		return phoneWriteUncertain(), "uncertain"
	case <-phone.done:
		return phoneWriteUncertain(), "uncertain"
	default:
	}
	phone.sendJSON(map[string]any{"type": "tool_call", "call_id": id, "name": write.Tool, "args": write.Args})
	select {
	case result := <-ch:
		if !result.IsError {
			return result, "succeeded"
		}
		for _, c := range result.Content {
			if c.Type == "text" && strings.TrimSpace(c.Text) == "The user declined on the phone." {
				return result, "declined"
			}
		}
		return result, "failed"
	case <-ctx.Done():
		return phoneWriteUncertain(), "uncertain"
	case <-phone.done:
		return phoneWriteUncertain(), "uncertain"
	}
}

func phoneWriteUncertain() proto.ToolResult {
	return proto.TextResult("The phone disconnected or the confirmation wait ended. The change may already be saved or its approval may still be open. This write will not be sent again; check on the phone before creating another write.", true)
}

type phoneWriteList = httpauth.PhoneWriteList

func (h *Hub) listPhoneWrites(ctx context.Context, id string) (phoneWriteList, error) {
	list := phoneWriteList{Items: []phonewritestore.PhoneWrite{}}
	st := h.phoneWriteStore()
	if st == nil {
		return list, httpauth.ErrPhoneWriteUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, phoneToolsTimeout)
	defer cancel()
	writes, err := st.PhoneWrites(ctx)
	for _, w := range writes {
		if w.State == "queued" || w.State == "delivering" {
			list.PendingCount++
		}
		if id == "" || w.ID == id {
			list.Items = append(list.Items, w)
		}
	}
	return list, err
}

func (h *Hub) cancelPhoneWrite(ctx context.Context, id string) (*phonewritestore.PhoneWrite, error) {
	if id == "" {
		return nil, httpauth.ErrPhoneWriteIDRequired
	}
	st := h.phoneWriteStore()
	if st == nil {
		return nil, httpauth.ErrPhoneWriteUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, phoneToolsTimeout)
	defer cancel()
	write, err := st.CancelPhoneWrite(ctx, id)
	if err != nil {
		return nil, err
	}
	if write == nil {
		return nil, httpauth.ErrPhoneWriteNotFound
	}
	if write.State != "cancelled" {
		return write, httpauth.ErrPhoneWriteNotQueued
	}
	return write, nil
}

func phoneWriteResult(value any) proto.ToolResult {
	raw, _ := json.Marshal(value)
	return proto.TextResult(string(raw), false)
}

func (h *Hub) phoneWriteTool(ctx context.Context, name string, args json.RawMessage) (proto.ToolResult, bool) {
	if name != "phone_write_queue_list" && name != "phone_write_queue_cancel" {
		return proto.ToolResult{}, false
	}
	var input struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(args, &input) != nil {
		return proto.TextResult("Expected JSON arguments with an optional id.", true), true
	}
	if name == "phone_write_queue_list" {
		list, err := h.listPhoneWrites(ctx, input.ID)
		if err != nil {
			return proto.TextResult(err.Error(), true), true
		}
		return phoneWriteResult(list), true
	}
	write, err := h.cancelPhoneWrite(ctx, input.ID)
	if err != nil {
		return proto.TextResult(err.Error(), true), true
	}
	return phoneWriteResult(write), true
}

func (h *Hub) phoneWriteRoutes(mux *http.ServeMux) {
	httpauth.RegisterPhoneWriteRoutes(mux, httpauth.PhoneWriteDeps{List: h.listPhoneWrites, Cancel: h.cancelPhoneWrite})
}
