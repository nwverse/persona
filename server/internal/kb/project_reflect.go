package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ProjectMemoryHistory returns the complete retained log, in append order, including retired versions and proposals.
func (e *Engine) ProjectMemoryHistory(slug string) ([]ProjectMemoryRecord, error) {
	s := e.Store
	s.mu.Lock()
	defer s.mu.Unlock()
	all, _, err := s.projectMemoryRecordsLocked(slug)
	return all, err
}

// UpdateProjectReflection plans and appends against one locked version of the existing project log. In particular,
// an owner edit or retirement cannot occur between the reflect plan and its append.
func (e *Engine) UpdateProjectReflection(ctx context.Context, slug string, plan func([]ProjectMemoryRecord) []ProjectMemoryRecord) error {
	s := e.Store
	if s.readOnly {
		return ErrReadOnly
	}
	changed := false
	defer func() {
		if changed {
			s.invalidatePrompt()
			s.notify(KindProject, slug, "memory")
		}
	}()
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if err := s.checkProjectDetailWrite(slug, "project memory"); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all, ids, err := s.projectMemoryRecordsLocked(slug)
	if err != nil {
		return err
	}
	var payload bytes.Buffer
	for _, r := range plan(all) {
		if r.ID == "" || ids[r.ID] {
			return fmt.Errorf("invalid reflect record id %q", r.ID)
		}
		ids[r.ID] = true
		encoded, err := json.Marshal(r)
		if err != nil {
			return err
		}
		payload.Write(encoded)
		payload.WriteByte('\n')
	}
	if payload.Len() == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := appendProjectMemoryFile(s.path(KindProject, slug, "memory.jsonl"), payload.Bytes()); err != nil {
		return err
	}
	changed = true
	return nil
}

// ProjectMemoryExpired evaluates an explicitly recorded deadline without changing the retained record.
func ProjectMemoryExpired(r ProjectMemoryRecord, now time.Time) bool {
	if strings.TrimSpace(r.ExpiresAt) == "" {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, r.ExpiresAt)
	return err == nil && !now.Before(at)
}

// MergeReflectCases combines independent cases only for exactly the same structured procedure. The existing
// procedure and its owner nomination remain intact when a model reports a different procedure.
func MergeReflectCases(old, incoming *assistantwire.MemoryReflectSOP) *assistantwire.MemoryReflectSOP {
	if old == nil {
		return incoming
	}
	if incoming == nil || !reflect.DeepEqual(old.Procedure, incoming.Procedure) {
		return old
	}
	out := *old
	out.OwnerRequested = old.OwnerRequested || incoming.OwnerRequested
	out.Cases = slices.Clone(old.Cases)
	for _, candidate := range incoming.Cases {
		if !slices.ContainsFunc(out.Cases, func(c assistantwire.MemoryReflectCase) bool { return c.TodoID == candidate.TodoID }) {
			out.Cases = append(out.Cases, candidate)
		}
	}
	return &out
}
