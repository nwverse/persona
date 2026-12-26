package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/navprefs"
	"github.com/nwverse/persona/server/internal/assistant/navprefs/navprefshttp"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementshttp"
	"github.com/nwverse/persona/server/internal/extmgr"
)

const navigationKey = navprefshttp.Key

type navigationChangedEvent struct {
	Type string `json:"type"`
	navprefs.Record
}

func (s *Service) navigationRoutes() {
	navprefshttp.Routes(s.handle, func() navprefshttp.Store { return s.store() }, &s.navMu, func(ctx context.Context, changed navprefs.Record) {
		s.broadcastEvent(ctx, navigationChangedEvent{Type: "navigation", Record: changed})
	})
}

func legacyUIPlacementFeed(places []extmgr.UIPlace) []extmgr.UIPlace {
	return slices.DeleteFunc(places, func(place extmgr.UIPlace) bool {
		return place.DefaultHidden && (place.Placement == "overview_card" || place.Placement == "nav_page")
	})
}

func (s *Service) showInSidebar(ctx context.Context, keys []string) error {
	st := s.store()
	if st == nil {
		return errors.New("the sidebar's arrangement needs a database")
	}
	s.navMu.Lock()
	defer s.navMu.Unlock()
	var n navprefs.Record
	if _, err := st.Setting(ctx, navigationKey, &n); err != nil {
		return err
	}
	pages := navprefs.Pages{Order: []string{}, Shown: []string{}, Hidden: []string{}}
	if n.Pages != nil {
		pages = *n.Pages
	}
	shown := slices.Clone(pages.Shown)
	for _, k := range keys {
		if !slices.Contains(shown, k) {
			shown = append(shown, k)
		}
	}
	hidden := slices.DeleteFunc(slices.Clone(pages.Hidden), func(k string) bool { return slices.Contains(keys, k) })
	if len(shown) == len(pages.Shown) && len(hidden) == len(pages.Hidden) {
		return nil
	}
	pages.Shown, pages.Hidden = shown, hidden
	if pages.Order == nil {
		pages.Order = []string{}
	}
	if pages.Hidden == nil {
		pages.Hidden = []string{}
	}
	if err := pages.Check(); err != nil {
		return err
	}
	n.Pages = &pages
	if err := st.PutSetting(ctx, navigationKey, n); err != nil {
		return err
	}
	s.broadcastEvent(ctx, navigationChangedEvent{Type: "navigation", Record: navprefs.Record{Pages: n.Pages}})
	return nil
}

func (s *Service) resolvedMainBackgroundFolded(ctx context.Context, profileFold bool) bool {
	if _, key, ok := uiplacementshttp.PublicOwner(s.hello(ctx), s.managerIdentity()); ok {
		return uiplacementshttp.ResolveLegacyFold(ctx, s.uiPlacementsStore(), key, profileFold)
	}
	return profileFold
}

func (s *Service) applyLegacyBackgroundFold(ctx context.Context, v *Settings, write settings.ProfileEdit, target *bool) (func(context.Context), error) {
	var read func(context.Context, string, any) error
	if write.Store() != nil {
		read = write.ReadGuarded
	}
	return uiplacementshttp.ApplyProfileLegacyFold(ctx, s.hello(ctx), s.managerIdentity(), read, write.Stage, s.publishPlacements, &v.MainBackgroundFolded, target)
}

func (s *Service) setMainBackgroundFolded(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	saved := s.settings(ctx)
	auto := s.reversibleSettingsEnabled(ctx) || s.hello(ctx).Assistant.InternalFleetAutonomy
	prep, stage, adopted, err := settings.PrepareBackgroundFoldSetting[Settings, storedSettings](ctx, raw, auto, s.mainBackgroundFolded, reversibleSettingJSON(saved.MainBackgroundFolded),
		func(v Settings) json.RawMessage { return reversibleSettingJSON(v.MainBackgroundFolded) }, func(v *Settings) **bool { return &v.MainBackgroundFolded }, func() bool { return s.store() != nil },
		func(ctx context.Context, snap func(string) json.RawMessage) (settings.AdoptedFoldInput, error) {
			t, key, err := uiplacementshttp.LoadAndPrepareLegacyFoldTool(ctx, s.hello(ctx), s.managerIdentity(), s.uiPlacementsStore(), snap, quietOn(saved.MainBackgroundFolded), raw, auto)
			return settings.AdoptedFoldInput{Adopted: t.Adopted, Unchanged: t.Unchanged, Before: t.Before, After: t.After, Changed: t.Layout.Changed, LayoutKey: key, LayoutRaw: t.LayoutRaw, Stored: t.Layout.Stored, Publish: func(ctx context.Context) { s.publishPlacements(ctx, t.Layout.Invalidation) }}, err
		},
		func(ctx context.Context, fn func(*Settings, settings.ProfileEdit) error) error { _, err := s.updateProfile(ctx, fn, profileEditOptions{}); return err },
		s.applyLegacyBackgroundFold, s.updatePreparedSetting, s.settingsChanged)
	if err != nil {
		return nil, err
	}
	ch := s.preparedOwnChange(ctx, prep)
	if adopted && ch.apply != nil && ch.reversible != nil {
		ch.reversible.customSave = ch.apply
	}
	ch.stage = stage
	return ch, nil
}
