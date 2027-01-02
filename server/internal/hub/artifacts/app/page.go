package artifactapp

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/hub/artifacts/rules"
	"github.com/nwverse/persona/server/internal/hub/artifacts/statestore"
)

// PageStore is the owner-page and preview state persistence used by the public __state routes.
type PageStore interface {
	GetArtifactState(ctx context.Context, issuer, ownerSubject, artifactID, scope, key string) (statestore.ArtifactStateItem, bool, error)
	GetArtifactStateMany(ctx context.Context, issuer, ownerSubject, artifactID, scope string, keys []string) (map[string]statestore.ArtifactStateItem, error)
	ListArtifactState(ctx context.Context, issuer, ownerSubject, artifactID, scope string, opts statestore.ArtifactStateListOptions) (statestore.ArtifactStateListPage, error)
	GetArtifactPreviewState(ctx context.Context, previewTokenHash, scope, key string, now time.Time) (statestore.ArtifactStateItem, bool, error)
	GetArtifactPreviewStateMany(ctx context.Context, previewTokenHash, scope string, keys []string, now time.Time) (map[string]statestore.ArtifactStateItem, error)
	ListArtifactPreviewState(ctx context.Context, previewTokenHash, scope string, opts statestore.ArtifactStateListOptions, now time.Time) (statestore.ArtifactStateListPage, error)
	SetArtifactState(ctx context.Context, issuer, ownerSubject, artifactID string, in statestore.ArtifactStateWrite) (statestore.ArtifactStateItem, error)
	SetArtifactPreviewState(ctx context.Context, previewTokenHash string, in statestore.ArtifactStateWrite) (statestore.ArtifactStateItem, error)
	DeleteArtifactState(ctx context.Context, issuer, ownerSubject, artifactID string, in statestore.ArtifactStateDelete) (bool, error)
	DeleteArtifactPreviewState(ctx context.Context, previewTokenHash string, in statestore.ArtifactStateDelete) (bool, error)
	ArtifactStateUsageFor(ctx context.Context, issuer, ownerSubject, artifactID string) (statestore.ArtifactStateUsage, error)
	ArtifactPreviewStateUsage(ctx context.Context, previewTokenHash string, now time.Time) (statestore.ArtifactStateUsage, error)
}

var _ PageStore = (*statestore.Store)(nil)

// Page commands implement the page-runtime reads and owner-page writes. The Hub performs route parsing, caller
// admission, CSRF and response framing.
type Page struct{ store PageStore }

func NewPage(store PageStore) *Page { return &Page{store: store} }

func preview(caller artifactrules.Caller) bool { return caller.Mode() == artifactrules.ModePreview }

func (p *Page) List(ctx context.Context, caller artifactrules.Caller, scope string, opts statestore.ArtifactStateListOptions, now time.Time) (statestore.ArtifactStateListPage, error) {
	if preview(caller) {
		return p.store.ListArtifactPreviewState(ctx, caller.PreviewHash(), scope, opts, now)
	}
	a := caller.Art()
	return p.store.ListArtifactState(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID, scope, opts)
}

func (p *Page) Many(ctx context.Context, caller artifactrules.Caller, scope string, keys []string, now time.Time) (map[string]statestore.ArtifactStateItem, error) {
	if preview(caller) {
		return p.store.GetArtifactPreviewStateMany(ctx, caller.PreviewHash(), scope, keys, now)
	}
	a := caller.Art()
	return p.store.GetArtifactStateMany(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID, scope, keys)
}

func (p *Page) Get(ctx context.Context, caller artifactrules.Caller, scope, key string, now time.Time) (statestore.ArtifactStateItem, bool, error) {
	if preview(caller) {
		return p.store.GetArtifactPreviewState(ctx, caller.PreviewHash(), scope, key, now)
	}
	a := caller.Art()
	return p.store.GetArtifactState(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID, scope, key)
}

func (p *Page) Put(ctx context.Context, caller artifactrules.Caller, scope, key string, value json.RawMessage, ifMatch *int64, limits statestore.ArtifactStateLimits, now time.Time) (statestore.ArtifactStateItem, error) {
	write := statestore.ArtifactStateWrite{Scope: scope, Key: key, Value: value, IfMatch: ifMatch, By: statestore.ArtifactStateByOwnerPage, Now: now}
	if preview(caller) {
		write.Limits = limits
		return p.store.SetArtifactPreviewState(ctx, caller.PreviewHash(), write)
	}
	a := caller.Art()
	write.Limits = limits
	return p.store.SetArtifactState(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID, write)
}

func (p *Page) Delete(ctx context.Context, caller artifactrules.Caller, scope, key string, ifMatch *int64, now time.Time) (bool, error) {
	del := statestore.ArtifactStateDelete{Scope: scope, Key: key, IfMatch: ifMatch, By: statestore.ArtifactStateByOwnerPage, Now: now}
	if preview(caller) {
		return p.store.DeleteArtifactPreviewState(ctx, caller.PreviewHash(), del)
	}
	a := caller.Art()
	return p.store.DeleteArtifactState(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID, del)
}

func (p *Page) Usage(ctx context.Context, caller artifactrules.Caller, now time.Time) (statestore.ArtifactStateUsage, error) {
	if preview(caller) {
		return p.store.ArtifactPreviewStateUsage(ctx, caller.PreviewHash(), now)
	}
	a := caller.Art()
	return p.store.ArtifactStateUsageFor(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID)
}
