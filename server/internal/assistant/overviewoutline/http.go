package overviewoutline

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

const maxRequestBytes = 256 * 1024

// DirectionIdentities maps caller-visible direction ids to stable storage ids and back through the lead conversation.
type DirectionIdentities interface {
	Of(id string) string
	Lead(id string) (string, bool)
}

// host is what the assistant root lends the routes: its store, clock, the owner's language for model-facing output and
// the display names of directions ("" is the main conversation).
type host struct {
	store          func() any
	now            func() time.Time
	lang           func(context.Context) string
	labels         func(context.Context) map[string]string
	readIdentities func(context.Context) (DirectionIdentities, error)
}

func (h host) OutlineStore() Store {
	if h.store == nil {
		return nil
	}
	st, _ := h.store().(Store)
	return st
}
func (h host) OutlineNow() time.Time                      { return h.now() }
func (h host) OutlineLanguage(ctx context.Context) string { return h.lang(ctx) }
func (h host) OutlineDirectionLabels(ctx context.Context) map[string]string {
	return h.labels(ctx)
}

// identities loads the mapping once for a request. A nil reader keeps the legacy id-for-id behavior (component tests).
func (h host) identities(ctx context.Context) (DirectionIdentities, error) {
	if h.readIdentities == nil {
		return nil, nil
	}
	return h.readIdentities(ctx)
}

// of converts a caller direction id to the stable storage id. Empty is the main conversation.
func (h host) of(ctx context.Context, raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	ids, err := h.identities(ctx)
	if err != nil {
		return "", err
	}
	if ids == nil {
		return raw, nil
	}
	return ids.Of(raw), nil
}

// scopeOf converts a prompt scope: "global" is not a direction and stays.
func (h host) scopeOf(ctx context.Context, scope string) (string, error) {
	scope = normalizeScope(scope)
	if scope == assistantwire.OutlinePromptScopeGlobal {
		return scope, nil
	}
	return h.of(ctx, scope)
}

// promptScopes converts a request scope to its stored scope and the conversation scope used for labels/output.
func (h host) promptScopes(ctx context.Context, raw string) (fixed, display string, err error) {
	fixed, err = h.scopeOf(ctx, raw)
	if err != nil || fixed == assistantwire.OutlinePromptScopeGlobal {
		return fixed, fixed, err
	}
	display, err = h.scopeLead(ctx, fixed)
	if err != nil {
		return "", "", err
	}
	return fixed, display, nil
}

// scopeLead converts a stored scope back for output; global stays.
func (h host) scopeLead(ctx context.Context, scope string) (string, error) {
	if scope == assistantwire.OutlinePromptScopeGlobal {
		return scope, nil
	}
	return h.leadID(ctx, scope)
}

// leadID maps one stored direction id to its output conversation id.
func (h host) leadID(ctx context.Context, stored string) (string, error) {
	ids, err := h.identities(ctx)
	if err != nil {
		return "", err
	}
	if ids == nil {
		return stored, nil
	}
	lead, ok := ids.Lead(stored)
	if !ok {
		return "", nil
	}
	return lead, nil
}

// leadNodes rewrites every node direction id in an answer tree to the output conversation id.
func (h host) leadNodes(ctx context.Context, ans *assistantwire.OutlineAnswer) error {
	if ans == nil {
		return nil
	}
	keys := map[string]struct{}{}
	var collect func([]assistantwire.OutlineNode)
	collect = func(nodes []assistantwire.OutlineNode) {
		for i := range nodes {
			keys[string(nodes[i].DirectionID)] = struct{}{}
			collect(nodes[i].Children)
		}
	}
	for _, sec := range ans.Sections {
		collect(sec.Nodes)
	}
	stored := make([]string, 0, len(keys))
	for key := range keys {
		stored = append(stored, key)
	}
	leads, err := h.leadMap(ctx, stored)
	if err != nil {
		return err
	}
	var rewrite func([]assistantwire.OutlineNode)
	rewrite = func(nodes []assistantwire.OutlineNode) {
		for i := range nodes {
			nodes[i].DirectionID = wireids.ConversationID(leads[string(nodes[i].DirectionID)])
			rewrite(nodes[i].Children)
		}
	}
	for i := range ans.Sections {
		rewrite(ans.Sections[i].Nodes)
	}
	return nil
}

// leadMap gives the output conversation id for each distinct stored direction id; unleadable ids map to "".
func (h host) leadMap(ctx context.Context, stored []string) (map[string]string, error) {
	ids, err := h.identities(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if ids == nil {
		for _, id := range stored {
			out[id] = id
		}
		return out, nil
	}
	for _, id := range stored {
		lead, ok := ids.Lead(id)
		if !ok {
			out[id] = ""
			continue
		}
		out[id] = lead
	}
	return out, nil
}

// Register installs every outline route through the root's routing seam and returns the automatic extraction, a
// kernel module the root registers (trigger.go). base is the assistant's platform (its store, log and time zone, and
// the computers a turn is read through), lang the owner's language, labels the directions' display names, isMain and
// isLeader whether a conversation is the main conversation or a direction's leader conversation, and model the
// purpose's model (assistantwire.PurposeOverviewOutline).
func Register(handle func(string, http.HandlerFunc), base platform.Base, now func() time.Time,
	lang func(context.Context) string, labels func(context.Context) map[string]string,
	isMain, isLeader func(ctx context.Context, id string) bool,
	identities func(context.Context) (DirectionIdentities, error), model func(purpose string) *ai.Client) *Trigger {
	h := host{store: func() any { return base.Store() }, now: now, lang: lang, labels: labels, readIdentities: identities}
	handle(assistantwire.RouteOverviewOutline, listHandler(h))
	handle(assistantwire.RouteOverviewOutlineNodeAdd, func(w http.ResponseWriter, r *http.Request) {
		var in assistantwire.OutlineNodeAdd
		if !decode(w, r, &in) {
			return
		}
		fixed, err := h.of(r.Context(), strings.TrimSpace(string(in.DirectionID)))
		if err != nil {
			reply(w, nil, err)
			return
		}
		in.DirectionID = wireids.ConversationID(fixed)
		out, err := Add(r.Context(), h.OutlineStore(), in, h.OutlineNow(), zoneOf(r))
		if err != nil {
			reply(w, nil, err)
			return
		}
		if lead, lerr := h.leadID(r.Context(), string(out.DirectionID)); lerr == nil {
			out.DirectionID = wireids.ConversationID(lead)
		}
		reply(w, out, nil)
	})
	handle(assistantwire.RouteOverviewOutlineNodeEdit, func(w http.ResponseWriter, r *http.Request) {
		var in assistantwire.OutlineNodeEdit
		if !decode(w, r, &in) {
			return
		}
		out, err := Edit(r.Context(), h.OutlineStore(), r.PathValue("id"), in, h.OutlineNow())
		if err != nil {
			reply(w, nil, err)
			return
		}
		if lead, lerr := h.leadID(r.Context(), string(out.DirectionID)); lerr == nil {
			out.DirectionID = wireids.ConversationID(lead)
		}
		reply(w, out, nil)
	})
	ack := func(on bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			out, err := Ack(r.Context(), h.OutlineStore(), r.PathValue("id"), on, h.OutlineNow())
			reply(w, out, err)
		}
	}
	handle(assistantwire.RouteOverviewOutlineNodeAck, ack(true))
	handle(assistantwire.RouteOverviewOutlineNodeUnack, ack(false))
	clear := func(on bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			n, err := SetCleared(r.Context(), h.OutlineStore(), r.PathValue("id"), on, h.OutlineNow())
			reply(w, map[string]int64{"changed": n}, err)
		}
	}
	handle(assistantwire.RouteOverviewOutlineNodeClear, clear(true))
	handle(assistantwire.RouteOverviewOutlineNodeRestore, clear(false))
	handle(assistantwire.RouteOverviewOutlineClearRead, func(w http.ResponseWriter, r *http.Request) {
		var in assistantwire.OutlineClearRead
		if !decode(w, r, &in) {
			return
		}
		var direction *string
		if in.DirectionID != nil {
			raw := strings.TrimSpace(string(*in.DirectionID))
			fixed, err := h.of(r.Context(), raw)
			if err != nil {
				reply(w, nil, err)
				return
			}
			direction = &fixed
		}
		n, err := ClearRead(r.Context(), h.OutlineStore(), direction, h.OutlineNow())
		reply(w, map[string]int64{"cleared": n}, err)
	})
	handle(assistantwire.RouteOverviewOutlineIngest, func(w http.ResponseWriter, r *http.Request) {
		var in assistantwire.OutlineIngest
		if !decode(w, r, &in) {
			return
		}
		fixed, err := h.of(r.Context(), strings.TrimSpace(string(in.DirectionID)))
		if err != nil {
			reply(w, nil, err)
			return
		}
		in.DirectionID = wireids.ConversationID(fixed)
		out, err := Ingest(r.Context(), h.OutlineStore(), in, h.OutlineNow(), zoneOf(r))
		reply(w, out, err)
	})
	handle(assistantwire.RouteOverviewOutlinePromptGet, func(w http.ResponseWriter, r *http.Request) {
		fixed, display, err := h.promptScopes(r.Context(), r.URL.Query().Get("scope"))
		if err != nil {
			reply(w, nil, err)
			return
		}
		out, err := PromptConfig(r.Context(), h.OutlineStore(), fixed, h.OutlineLanguage(r.Context()), labelOf(r.Context(), h, display))
		if err != nil {
			reply(w, nil, err)
			return
		}
		out.Scope = display
		reply(w, out, nil)
	})
	handle(assistantwire.RouteOverviewOutlinePromptPut, func(w http.ResponseWriter, r *http.Request) {
		var in assistantwire.OutlinePromptConfig
		if !decode(w, r, &in) {
			return
		}
		fixed, display, err := h.promptScopes(r.Context(), in.Scope)
		if err != nil {
			reply(w, nil, err)
			return
		}
		in.Scope = fixed
		if err := PutPromptConfig(r.Context(), h.OutlineStore(), in, h.OutlineNow()); err != nil {
			reply(w, nil, err)
			return
		}
		out, err := PromptConfig(r.Context(), h.OutlineStore(), fixed, h.OutlineLanguage(r.Context()), labelOf(r.Context(), h, display))
		if err != nil {
			reply(w, nil, err)
			return
		}
		out.Scope = display
		reply(w, out, nil)
	})
	handle(assistantwire.RouteOverviewOutlinePromptDelete, func(w http.ResponseWriter, r *http.Request) {
		fixed, display, err := h.promptScopes(r.Context(), r.URL.Query().Get("scope"))
		if err != nil {
			reply(w, nil, err)
			return
		}
		if err := ResetPromptConfig(r.Context(), h.OutlineStore(), fixed); err != nil {
			reply(w, nil, err)
			return
		}
		out, err := PromptConfig(r.Context(), h.OutlineStore(), fixed, h.OutlineLanguage(r.Context()), labelOf(r.Context(), h, display))
		if err != nil {
			reply(w, nil, err)
			return
		}
		out.Scope = display
		reply(w, out, nil)
	})
	return newTrigger(base, now, lang, labels, isMain, isLeader, identities, func() JSONModel {
		if model == nil {
			return nil
		}
		return model(assistantwire.PurposeOverviewOutline)
	})
}

func labelOf(ctx context.Context, h host, direction string) string {
	if direction == assistantwire.OutlinePromptScopeGlobal {
		return ""
	}
	if l := h.OutlineDirectionLabels(ctx)[direction]; l != "" {
		return l
	}
	return direction
}

// listHandler answers GET /overview-outline?direction_id=&group_by=direction|day&view=&tz=. direction_id present
// (even empty, the main conversation) narrows to one direction; absent reads every direction.
func listHandler(h host) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		st := h.OutlineStore()
		if st == nil {
			reply(w, nil, ErrStoreUnavailable)
			return
		}
		q := r.URL.Query()
		var direction *string
		if q.Has("direction_id") {
			fixed, err := h.of(r.Context(), strings.TrimSpace(q.Get("direction_id")))
			if err != nil {
				reply(w, nil, err)
				return
			}
			direction = &fixed
		}
		rows, err := st.ListOutlineNodes(r.Context(), direction)
		if err != nil {
			reply(w, nil, err)
			return
		}
		ids, err := h.identities(r.Context())
		if err != nil {
			reply(w, nil, err)
			return
		}
		leadOf := func(stored string) string {
			if ids == nil {
				return stored
			}
			lead, ok := ids.Lead(stored)
			if !ok {
				return ""
			}
			return lead
		}
		labels := h.OutlineDirectionLabels(r.Context())
		ans := build(rows, query{Direction: direction, GroupBy: q.Get("group_by"), View: q.Get("view"), Now: h.OutlineNow(),
			Zone: zoneOf(r), Label: func(id string) string {
				lead := leadOf(id)
				if label := labels[lead]; label != "" {
					return label
				}
				return lead
			}})
		if direction != nil {
			ans.DirectionID = wireids.ConversationID(leadOf(*direction))
		}
		if ans.GroupBy == assistantwire.OutlineGroupByDirection {
			for i := range ans.Sections {
				ans.Sections[i].Key = leadOf(ans.Sections[i].Key)
			}
		}
		if err := h.leadNodes(r.Context(), &ans); err != nil {
			reply(w, nil, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		apierr.WriteJSON(w, ans)
	}
}

// zoneOf reads the caller's IANA time zone (tz query); an unknown or missing zone is UTC.
func zoneOf(r *http.Request) *time.Location {
	if name := strings.TrimSpace(r.URL.Query().Get("tz")); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return time.UTC
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) || dec.Decode(&struct{}{}) != io.EOF {
		apierr.WriteCode(w, http.StatusBadRequest, "overview_outline_invalid", errors.New("invalid outline request body"))
		return false
	}
	return true
}

func reply(w http.ResponseWriter, v any, err error) {
	switch {
	case err == nil:
		apierr.WriteJSON(w, v)
	case errors.Is(err, ErrInvalid), errors.Is(err, db.ErrInvalidOutlineNode):
		apierr.WriteCode(w, http.StatusBadRequest, "overview_outline_invalid", err)
	case errors.Is(err, db.ErrOutlineNodeNotFound):
		apierr.WriteCode(w, http.StatusNotFound, "overview_outline_not_found", err)
	case errors.Is(err, ErrStoreUnavailable):
		apierr.WriteCode(w, http.StatusServiceUnavailable, "overview_outline_store_unavailable", err)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}
