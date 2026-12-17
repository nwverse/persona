package spacestore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	doc "github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
)

func refusal(why string) (int, error) {
	switch why {
	case w.SpaceMDProvisional:
		return http.StatusConflict, i18n.Err("assistant-health.space_md_provisional")
	case w.SpaceMDStale:
		return http.StatusConflict, i18n.Err("assistant-health.space_md_stale")
	case w.SpaceMDManaged:
		return http.StatusBadRequest, i18n.Err("assistant-health.space_md_managed")
	case w.SpaceMDTooLarge:
		return http.StatusRequestEntityTooLarge, i18n.Err("assistant-health.space_md_large")
	case w.SpaceMDNoState:
		return http.StatusConflict, i18n.Err("assistant-health.space_md_no_state")
	case w.SpaceMDMissing:
		return http.StatusNotFound, i18n.Err("assistant-health.space_md_missing")
	}
	return http.StatusBadGateway, errUnavailable
}

func (s *Store) PutState(ctx context.Context, slug, text string) error {
	_, why, err := s.change(ctx, slug, w.SpaceMDPut{}, &text)
	if err == nil && why != "" {
		_, err = refusal(why)
	}
	return err
}

func (s *Store) change(ctx context.Context, slug string, in w.SpaceMDPut, state *string) (db.SpaceDoc, string, error) {
	for attempt := 0; attempt < 3; attempt++ {
		if dir := s.fleet.Directory(ctx, slug); dir == "" {
			return db.SpaceDoc{}, w.SpaceMDMissing, nil
		}
		v, err := s.db.SpaceDoc(ctx, slug)
		var why string
		if err == nil && v.Revision == 0 {
			v, why, err = s.ensure(ctx, slug)
		}
		if err != nil || why != "" {
			return v, why, err
		}
		next := v
		var edit doc.Record
		actor := "human"
		if state == nil {
			if v.Provisional {
				return v, w.SpaceMDProvisional, nil
			}
			if in.BaseDigest != v.Digest || in.BaseRevision > 0 && in.BaseRevision != v.Revision {
				return v, w.SpaceMDStale, nil
			}
			edit = doc.ApplyHumanEdit(v.Content, in.Content)
			next.Source = "human_edit"
		} else {
			edit = doc.ApplyStateUpdate(v.Content, *state)
			next.Source, actor = "state_update", "state"
		}
		if edit.Refused != "" {
			return v, edit.Refused, nil
		}
		next.Content, next.Digest = edit.Content, edit.Digest
		saved, err := s.db.ChangeSpaceDoc(ctx, v, next, actor, "")
		if errors.Is(err, db.ErrSpaceDocChanged) {
			if state != nil {
				continue
			}
			return saved, w.SpaceMDStale, nil
		}
		if errors.Is(err, db.ErrSpaceDocProvisional) {
			return saved, w.SpaceMDProvisional, nil
		}
		if err == nil && saved.Revision != v.Revision {
			s.Signal(slug, true)
		}
		return saved, "", err
	}
	return db.SpaceDoc{}, w.SpaceMDStale, nil
}

func (s *Store) adopt(ctx context.Context, slug string) (db.SpaceDoc, string, error) {
	l := s.lane(slug)
	l.serial.Lock()
	defer l.serial.Unlock()
	if dir := s.fleet.Directory(ctx, slug); dir == "" {
		return db.SpaceDoc{}, w.SpaceMDMissing, nil
	}
	v, err := s.db.SpaceDoc(ctx, slug)
	if err != nil {
		return v, "", err
	}
	if v.Revision == 0 {
		return v, w.SpaceMDMissing, nil
	}
	if v.Provisional {
		v, err = s.db.ChangeSpaceDoc(ctx, v, v, "adopt", "")
		if err == nil {
			s.Signal(slug, true)
		}
	}
	return v, "", err
}

func (s *Store) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	ctx, slug := r.Context(), r.PathValue("slug")
	var v db.SpaceDoc
	var why string
	var err error
	if dir := s.fleet.Directory(ctx, slug); dir == "" {
		why = w.SpaceMDMissing
	} else {
		switch r.Method {
		case http.MethodGet:
			v, why, err = s.ensure(ctx, slug)
		case http.MethodPost:
			v, why, err = s.adopt(ctx, slug)
		case http.MethodPut:
			var in w.SpaceMDPut
			// The JSON decoder replaces malformed UTF-8. Reject it before decoding to keep edits byte-exact.
			raw, readErr := io.ReadAll(http.MaxBytesReader(out, r.Body, 512<<10))
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if readErr != nil || !utf8.Valid(raw) || dec.Decode(&in) != nil || dec.Decode(new(json.RawMessage)) != io.EOF || strings.TrimSpace(in.BaseDigest) == "" || strings.ContainsRune(in.Content, 0) {
				apierr.Write(out, http.StatusBadRequest, i18n.Err("assistant-health.space_md_invalid"))
				return
			}
			v, why, err = s.change(ctx, slug, in, nil)
		default:
			out.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
	}
	if err != nil {
		apierr.Write(out, http.StatusInternalServerError, errUnavailable)
		return
	}
	result := w.SpaceMD{Content: v.Content, Digest: v.Digest, Revision: v.Revision, Provisional: v.Provisional, State: doc.Read(v.Content).State}
	if why != "" {
		status, e := refusal(why)
		body := apierr.CodeBody(out, status, why, e)
		if why == w.SpaceMDStale {
			body["current"] = result
		}
		if why == w.SpaceMDProvisional {
			body["adopt"] = i18n.T(i18n.FromRequest(r), "assistant-health.space_md_adopt")
		}
		apierr.WriteBody(out, status, body)
		return
	}
	apierr.WriteJSON(out, result)
}
