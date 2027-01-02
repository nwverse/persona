// Package navbadge keeps the badges of the extensions' navigation pages, and whether each extension's badges count in the
// apps' navigation (docs/extensions/extensions.md "Badges", #53043). Whether they count is the owner's choice, yes until
// they turn it off, and only navigation follows it: a badge is kept and told as before, so turning it on again shows what
// it says now.
//
//persona:layer application
package navbadge

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/extension"
)

// settingKey is where the manager's store keeps settings.
const settingKey = "extensions.nav_badges"

type settings struct {
	// Off are the extensions, by Record.StorageKey(), whose badges navigation leaves out.
	Off map[string]bool `json:"off,omitempty"`
}

var (
	// ErrNoPage is a choice for an extension without a navigation page.
	ErrNoPage = errors.New("the extension has no navigation page")
	// ErrGone is a choice for an extension that was uninstalled before it was stored.
	ErrGone = errors.New("the extension is not installed any more")
)

// Store is the manager's settings.
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

// Badges is what the extensions of one manager say on their pages' entries and what its owner has navigation count. The
// zero value has no badges, takes none and counts them all; Serve connects it.
type Badges struct {
	installed func(id string) *extension.Extension
	store     func() Store
	tell      func(extension string, event map[string]any)
	logf      func(string, ...any)

	said   sync.Map // "<extension>/<page>" → extension.Badge
	unsure sync.Map // the pages that Of was asked for while off was nil

	saving sync.Mutex                      // one choice at a time is stored, applied and told
	off    atomic.Pointer[map[string]bool] // settings.Off, never changed in place; nil until the store has said
	// telling is held from a change of a badge or a choice until its event is sent, so that the apps hear them in the
	// order they happened.
	telling sync.Mutex
}

// Serve connects b to its manager, before anything else uses b. installed is the registry's snapshot of an extension,
// which stays as it is while that extension is reloaded; store may answer nil; tell sends the apps an extension_ui
// event.
func (b *Badges) Serve(installed func(id string) *extension.Extension, store func() Store, tell func(extension string, event map[string]any), logf func(string, ...any)) {
	b.installed, b.store, b.tell, b.logf = installed, store, tell, logf
}

// pages are the ids of p's pages whose entry can carry a badge.
func pages(p *extension.Extension) []string {
	if p == nil || p.Manifest == nil {
		return nil
	}
	var ids []string
	for _, u := range p.Manifest.UIs() {
		if slot, _ := extension.Slot(u.Placement); slot.Badge {
			ids = append(ids, u.ID)
		}
	}
	return ids
}

// Say takes an extension's ui.badge: the badge on one of its nav_pages' entries, told to the apps.
func (b *Badges) Say(id string, params json.RawMessage) {
	if b.installed == nil {
		return
	}
	p := b.installed(id)
	var ev extension.BadgeEvent
	if p == nil || json.Unmarshal(params, &ev) != nil {
		return
	}
	matches := func(u extension.UIItem) bool { return u.ID == ev.Contribution }
	i := slices.IndexFunc(p.Manifest.UIs(), matches)
	if i < 0 {
		if p.Full == nil || !slices.ContainsFunc(p.Full.UIs(), matches) {
			b.logf("plugin %s: ui.badge for %q, which it does not have: dropped", id, ev.Contribution)
		}
		return
	}
	if slot, _ := extension.Slot(p.Manifest.UIs()[i].Placement); !slot.Badge {
		b.logf("plugin %s: ui.badge for %s, which has no entry to badge: dropped", id, ev.Contribution)
		return
	}
	if err := extension.CheckBadge(ev.Text, ev.Tone); err != nil {
		b.logf("plugin %s: ui.badge for %s: %v: dropped", id, ev.Contribution, err)
		return
	}
	b.telling.Lock()
	defer b.telling.Unlock()
	key := p.Record.ID + "/" + ev.Contribution
	if ev.Text == "" {
		if _, had := b.said.LoadAndDelete(key); !had {
			return
		}
	} else {
		badge := extension.Badge{Text: ev.Text, Tone: ev.Tone}
		if old, had := b.said.Swap(key, badge); had {
			ob := old.(extension.Badge)
			if ob.Text == badge.Text && ob.Tone == badge.Tone && ob.Color == badge.Color {
				return
			}
		}
	}
	b.tellPage(p, ev.Contribution)
}

// tellPage tells the apps the badge of p's page, and whether p's badges count. Every event says both: of the events it
// has not sent yet, the hub keeps only a page's newest (bus.BroadcastCoalesceKey), so a choice said once would be lost to
// the badge after it. Called with telling held.
func (b *Badges) tellPage(p *extension.Extension, page string) {
	badge, off, known := b.Of(p, page)
	event := map[string]any{"id": page, "badge": badge}
	if known {
		event["badge_off"] = off
	}
	b.tell(p.Record.ID, event)
}

// Of is the badge on the entry of p's page (nil: none), and whether navigation leaves it out. Not known is while the
// store cannot say what the owner chose: there is no badge then, as it may be one they turned off, and learn tells it.
func (b *Badges) Of(p *extension.Extension, page string) (badge *extension.Badge, off, known bool) {
	key := p.Record.ID + "/" + page
	if b.off.Load() == nil {
		b.unsure.Store(key, nil) // before the choices are looked at, so that learn finds it if they are missing below
	}
	choices := b.off.Load()
	if choices == nil {
		return nil, false, false
	}
	if said, ok := b.said.Load(key); ok {
		now := said.(extension.Badge)
		badge = &now
	}
	return badge, (*choices)[p.Record.StorageKey()], true
}

// Clear forgets an extension's badges: it (re)starts, and says them again.
func (b *Badges) Clear(id string) {
	b.said.Range(func(k, _ any) bool {
		if strings.HasPrefix(k.(string), id+"/") {
			b.said.Delete(k)
		}
		return true
	})
}

// Load reads the owner's choices once; after a failure, the next caller reads them again.
func (b *Badges) Load(ctx context.Context) error {
	if b.off.Load() != nil {
		return nil
	}
	b.saving.Lock()
	defer b.saving.Unlock()
	return b.loadSaving(ctx)
}

// loadSaving is Load with saving held.
func (b *Badges) loadSaving(ctx context.Context) error {
	if b.off.Load() != nil {
		return nil
	}
	var saved settings
	if b.store != nil {
		if store := b.store(); store != nil {
			if _, err := store.Setting(ctx, settingKey, &saved); err != nil {
				return err
			}
		}
	}
	b.telling.Lock()
	defer b.telling.Unlock()
	b.learn(saved.Off)
	return nil
}

// learn takes the owner's choices. The first ones are told for every page that the apps heard or listed without, before
// the store could be read. Called with saving and telling held.
func (b *Badges) learn(off map[string]bool) {
	if b.off.Swap(&off) != nil {
		return
	}
	b.unsure.Range(func(k, _ any) bool {
		id, page, _ := strings.Cut(k.(string), "/")
		if p := b.installed(id); p != nil {
			b.tellPage(p, page)
		}
		return true
	})
	b.unsure.Clear()
}

// Counted is whether p's badges count in navigation: nil for an extension without a page to badge, and while the store
// cannot say. The apps then offer no choice.
func (b *Badges) Counted(ctx context.Context, p *extension.Extension) *bool {
	if len(pages(p)) == 0 || b.Load(ctx) != nil {
		return nil
	}
	on := !(*b.off.Load())[p.Record.StorageKey()]
	return &on
}

// Choose stores whether p's badges count in navigation, and tells the apps with the badges it has now. p is a registry
// snapshot.
func (b *Badges) Choose(ctx context.Context, p *extension.Extension, on bool) error {
	if len(pages(p)) == 0 {
		return ErrNoPage
	}
	key := p.Record.StorageKey()
	b.saving.Lock()
	defer b.saving.Unlock()
	// Uninstalled while this waited: its choice is forgotten (Forget) and must not come back.
	if now := b.installed(p.Record.ID); now == nil || now.Record.StorageKey() != key {
		return ErrGone
	}
	off, err := b.put(ctx, key, on)
	if err != nil {
		return err
	}
	b.telling.Lock()
	defer b.telling.Unlock()
	b.learn(off)
	// An upgrade meanwhile may have changed its pages. Uninstalled meanwhile, Forget is waiting for saving.
	if now := b.installed(p.Record.ID); now != nil && now.Record.StorageKey() == key {
		for _, page := range pages(now) {
			b.tellPage(now, page)
		}
	}
	return nil
}

// put changes the one choice under key and answers them all. The store does it in one step, so that what another device
// or another process of this manager stored for other extensions meanwhile is kept. Called with saving held.
func (b *Badges) put(ctx context.Context, key string, on bool) (map[string]bool, error) {
	store := b.store()
	if store == nil {
		return nil, errors.New("no settings store")
	}
	var saved settings
	_, err := store.UpdateSetting(ctx, settingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		saved = settings{}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &saved); err != nil {
				return nil, err
			}
		}
		if saved.Off == nil {
			saved.Off = map[string]bool{}
		}
		if on {
			delete(saved.Off, key)
		} else {
			saved.Off[key] = true
		}
		return json.Marshal(saved)
	})
	return saved.Off, err
}

// Forget drops the choice under an uninstalled extension's storage key: installed again, its badges count.
func (b *Badges) Forget(ctx context.Context, key string) {
	b.saving.Lock()
	defer b.saving.Unlock()
	err := b.loadSaving(ctx)
	if err == nil && !(*b.off.Load())[key] {
		return
	}
	if err == nil {
		var off map[string]bool
		if off, err = b.put(ctx, key, true); err == nil {
			b.off.Store(&off)
		}
	}
	if err != nil {
		b.logf("plugin %s: forgetting whether its badges count in navigation: %v", key, err)
	}
}
