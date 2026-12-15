package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// extensionTrustStore keeps the trusts and grants (assistant_extension_trust, assistant_extension_grants).
type extensionTrustStore interface {
	ExtensionTrustOf(ctx context.Context, extension string) (string, error)
	ExtensionTrusts(ctx context.Context) (map[string]db.ExtensionTrust, error)
	ReplaceExtensionTrust(ctx context.Context, extension, trust string, cats []string, by string, expected *string) (db.ExtensionTrust, error)
	SetExtensionGrant(ctx context.Context, extension, category string, granted bool, by string) (db.ExtensionTrust, error)
	ForgetExtensionTrust(ctx context.Context, extension string) error
}

var _ extensionTrustStore = (*db.DB)(nil)

// extensionIsOwner checks the current trust row for a token authenticated by this Assistant's extension manager.
func (s *Service) extensionIsOwner(ctx context.Context, extension string) bool {
	st, ok := s.store().(extensionTrustStore)
	if !ok {
		return false
	}
	trust, err := st.ExtensionTrustOf(ctx, extension)
	if err != nil {
		s.logf("extension trust: read: %v", err)
		return false
	}
	return trust == assistantwire.ExtensionTrustOwner
}

// extensionOwnerCache keeps extensionOwners between writes: the profile is built on every publish, and the owners
// change only when the user sets trust or an extension is forgotten (extensionOwnersChanged).
type extensionOwnerCache struct {
	mu     sync.Mutex
	loaded bool
	gen    uint64 // bumped by each change, so a load that raced a write is not kept
	ids    []string
}

// extensionOwners are the extensions the user marked as their own, sorted (Profile.ExtensionOwners): none when the
// store cannot tell, so the hub keeps hiding every track from every extension. A failed read is not kept: the next
// publish reads again.
func (s *Service) extensionOwners(ctx context.Context) []string {
	st, ok := s.store().(extensionTrustStore)
	if !ok {
		return nil
	}
	c := &s.extOwners
	c.mu.Lock()
	if c.loaded {
		out := slices.Clone(c.ids)
		c.mu.Unlock()
		return out
	}
	gen := c.gen
	c.mu.Unlock()
	all, err := st.ExtensionTrusts(ctx)
	if err != nil {
		s.logf("extension trust: read: %v", err)
		return nil
	}
	var out []string
	for id, t := range all {
		if t.Trust == assistantwire.ExtensionTrustOwner {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	c.mu.Lock()
	if c.gen == gen {
		c.ids, c.loaded = slices.Clone(out), true
	}
	c.mu.Unlock()
	return out
}

// extensionOwnersChanged: a trust was written or forgotten; the next profile reads the owners again.
func (s *Service) extensionOwnersChanged() {
	c := &s.extOwners
	c.mu.Lock()
	c.loaded = false
	c.gen++
	c.mu.Unlock()
}

// forgetExtensionTrust drops what the user let extension ext read: it was removed (assistant.extension_trust_forget),
// and the hub learns the owners again.
func (s *Service) forgetExtensionTrust(ctx context.Context, ext string) error {
	st, ok := s.store().(extensionTrustStore)
	if !ok || ext == "" {
		return nil
	}
	err := st.ForgetExtensionTrust(ctx, ext)
	s.extensionOwnersChanged() // a failed write may still have changed rows: read again
	if err != nil {
		return err
	}
	s.publish(context.WithoutCancel(ctx))
	return nil
}

func (s *Service) infoAccessRoutes() {
	s.handle("GET /api/v1/assistant/extension-trust", s.extensionTrustList)
	s.handle("PUT /api/v1/assistant/extension-trust/{id}", s.extensionTrustSet)
	s.handle("PATCH /api/v1/assistant/extension-trust/{id}", s.extensionTrustSet)
	s.handle("GET /api/v1/assistant/conversations/{id}/categories", s.conversationCategoriesGet)
	s.handle("PUT /api/v1/assistant/conversations/{id}/categories", s.conversationCategoriesSet)
}

func (s *Service) extensionTrustList(w http.ResponseWriter, r *http.Request) {
	if !userOnly(w, r) {
		return
	}
	st, ok := s.store().(extensionTrustStore)
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("extension trust store unavailable"))
		return
	}
	all, err := st.ExtensionTrusts(r.Context())
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	out := []assistantwire.ExtensionTrust{}
	for _, t := range all {
		out = append(out, extensionTrustView(t))
	}
	slices.SortFunc(out, func(a, b assistantwire.ExtensionTrust) int { return cmp.Compare(a.Extension, b.Extension) })
	apierr.WriteJSON(w, map[string]any{"items": out, "default_revision": db.DefaultExtensionTrustRevision, "supports_grant_patch": true})
}

func extensionTrustView(t db.ExtensionTrust) assistantwire.ExtensionTrust {
	trust := t.Trust
	if trust != assistantwire.ExtensionTrustOwner {
		trust = assistantwire.ExtensionTrustThirdParty
	}
	cats, _ := normalCategories(t.Categories)
	if cats == nil {
		cats = []string{}
	}
	return assistantwire.ExtensionTrust{Extension: t.Extension, Trust: trust, Categories: cats, Revision: t.Revision}
}

func (s *Service) extensionTrustSet(w http.ResponseWriter, r *http.Request) {
	if !userOnly(w, r) {
		return
	}
	id := r.PathValue("id")
	if id == "" || len(id) > 200 {
		apierr.Write(w, http.StatusBadRequest, errors.New("invalid extension id"))
		return
	}
	st, ok := s.store().(extensionTrustStore)
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("extension trust store unavailable"))
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	var current db.ExtensionTrust
	var err error
	if r.Method == http.MethodPatch {
		var in assistantwire.ExtensionGrantChange
		if err := decoder.Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		cats, known := normalCategories([]string{in.Category})
		if !known || !in.Action.Valid() {
			apierr.Write(w, http.StatusBadRequest, errors.New("a known category and a grant or revoke action are required"))
			return
		}
		current, err = st.SetExtensionGrant(r.Context(), id, cats[0], in.Action == assistantwire.GrantExtensionCategory, infotag.ByUser)
	} else {
		var in assistantwire.ExtensionTrustChange
		if err := decoder.Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if in.Trust != assistantwire.ExtensionTrustOwner && in.Trust != assistantwire.ExtensionTrustThirdParty {
			apierr.Write(w, http.StatusBadRequest, errors.New("trust must be owner or third_party"))
			return
		}
		cats, known := normalCategories(in.Categories)
		if !known {
			apierr.Write(w, http.StatusBadRequest, errors.New("unknown category"))
			return
		}
		current, err = st.ReplaceExtensionTrust(r.Context(), id, in.Trust, cats, infotag.ByUser, in.ExpectedRevision)
	}
	if errors.Is(err, db.ErrExtensionTrustMoved) {
		body := apierr.CodeBody(w, http.StatusConflict, "extension_trust_moved", errors.New(http.StatusText(http.StatusConflict)))
		body["current"] = extensionTrustView(current)
		apierr.WriteBody(w, http.StatusConflict, body)
		return
	}
	s.extensionOwnersChanged() // a failed write may still have changed rows: read again
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	s.publish(context.WithoutCancel(r.Context())) // publish Profile.ExtensionOwners for older hubs
	apierr.WriteJSON(w, extensionTrustView(current))
}

func (s *Service) conversationCategoriesGet(w http.ResponseWriter, r *http.Request) {
	if !spacesWriter(w, r) {
		return
	}
	id := r.PathValue("id")
	if space, _ := s.conversationSpace(r.Context(), id); space != "" && r.Header.Get(RoleHeader) == roleExtension && s.extensionHides(r.Context(), space) {
		apierr.Write(w, http.StatusNotFound, errors.New("conversation not found"))
		return
	}
	if !validSessionID(id) {
		apierr.Write(w, http.StatusBadRequest, errors.New("invalid conversation id"))
		return
	}
	out, err := s.conversationCategoryView(r.Context(), id)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	apierr.WriteJSON(w, out)
}

func (s *Service) conversationCategoriesSet(w http.ResponseWriter, r *http.Request) {
	if !spacesWriter(w, r) {
		return
	}
	id := r.PathValue("id")
	if space, _ := s.conversationSpace(r.Context(), id); space != "" && r.Header.Get(RoleHeader) == roleExtension && s.extensionHides(r.Context(), space) {
		apierr.Write(w, http.StatusNotFound, errors.New("conversation not found"))
		return
	}
	if !validSessionID(id) {
		apierr.Write(w, http.StatusBadRequest, errors.New("invalid conversation id"))
		return
	}
	var in assistantwire.ConversationCategoriesChange
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	add, okAdd := normalCategories(in.Add)
	remove, okRemove := normalCategories(in.Remove)
	if !okAdd || !okRemove {
		apierr.Write(w, http.StatusBadRequest, errors.New("unknown category"))
		return
	}
	space, _ := s.conversationSpace(r.Context(), id)
	if floor, _ := s.trackFloor(r.Context(), space); slices.ContainsFunc(remove, func(c string) bool { return slices.Contains(floor, c) }) {
		apierr.Write(w, http.StatusConflict, errors.New("a track's own categories cannot be taken away"))
		return
	}
	st, ok := s.store().(infotag.CategoryStore)
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("category store unavailable"))
		return
	}
	if err := st.AddInfoCategories(r.Context(), db.InfoCategoryConversation, id, add, infotag.ByUser, ""); err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	if err := st.RemoveInfoCategories(r.Context(), db.InfoCategoryConversation, id, remove); err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	out, err := s.conversationCategoryView(r.Context(), id)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	apierr.WriteJSON(w, out)
}

// conversationCategoryView is conversation sid's categories as the app shows them.
func (s *Service) conversationCategoryView(ctx context.Context, sid string) (assistantwire.ConversationCategories, error) {
	out := assistantwire.ConversationCategories{Categories: []string{}, Floor: []string{}, Removed: []string{}}
	space, _ := s.conversationSpace(ctx, sid)
	floor, _ := s.trackFloor(ctx, space)
	out.Floor = append(out.Floor, floor...)
	cats := slices.Clone(floor)
	if st, ok := s.store().(infotag.CategoryStore); ok {
		rows, err := st.InfoCategories(ctx, db.InfoCategoryConversation, []string{sid})
		if err != nil {
			return out, err
		}
		for _, r := range rows[sid] {
			if r.RemovedByUser {
				out.Removed = append(out.Removed, r.Category)
			} else {
				cats = append(cats, r.Category)
			}
		}
	}
	cats, _ = normalCategories(cats)
	out.Categories = append(out.Categories, cats...)
	out.Removed, _ = normalCategories(out.Removed)
	if out.Removed == nil {
		out.Removed = []string{}
	}
	return out, nil
}
