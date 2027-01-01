// Package uiexport is what the assistant does to the extensions Manager's list of UI places before the apps get it: it
// leaves out what older clients would add on their own, and resolves the owner's Overview against the cards in it.
//
//persona:layer application
package uiexport

import (
	"context"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/navprefs"
	"github.com/nwverse/persona/server/internal/assistant/navprefs/navprefshttp"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/uifeed"
	"github.com/nwverse/persona/server/internal/extwire"
)

// New is the Manager's ExportUI over the navigation record in store; mu covers the record as in navprefshttp.Routes.
// Without a database, or when the record can't be read, there is no arrangement: the client then draws Overview as it
// did before.
func New(store func() navprefshttp.Store, mu *sync.Mutex, logf func(string, ...any)) uifeed.Export[extmgr.UIPlace] {
	return func(ctx context.Context, places []extmgr.UIPlace, overview bool) ([]extmgr.UIPlace, *extwire.OverviewLayout) {
		places = legacyFeed(places)
		if !overview {
			return places, nil
		}
		st := store()
		if st == nil {
			return places, nil
		}
		var record navprefs.Record
		mu.Lock()
		_, err := st.Setting(ctx, navprefshttp.Key, &record)
		mu.Unlock()
		if err != nil {
			logf("overview layout: %v", err)
			return places, nil
		}
		layout := record.OverviewLayout(overviewCards(places))
		return places, &layout
	}
}

// legacyFeed: older clients automatically add unrecognized cards and sidebar pages. A declaration marked default-hidden
// belongs only to the placement contract, regardless of which client reads these original feeds.
func legacyFeed(places []extmgr.UIPlace) []extmgr.UIPlace {
	return slices.DeleteFunc(places, func(place extmgr.UIPlace) bool {
		return place.DefaultHidden && (place.Placement == "overview_card" || place.Placement == "nav_page")
	})
}

func overviewCards(places []extmgr.UIPlace) []navprefs.OverviewPlace {
	var cards []navprefs.OverviewPlace
	for _, p := range places {
		if p.Placement == "overview_card" {
			cards = append(cards, navprefs.OverviewPlace{Extension: p.Extension, ID: p.ID})
		}
	}
	return cards
}
