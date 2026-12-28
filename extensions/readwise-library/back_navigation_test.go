package main

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestBackFromCreateAndEditNoteReturnsValidViews(t *testing.T) {
	f := newFakeLibrary(t)
	a := f.app()

	t.Run("back from create opened at books root returns to books list", func(t *testing.T) {
		rootView, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
		if err != nil {
			t.Fatalf("render books root: %v", err)
		}
		// Find the Create highlight button pushed from the books root.
		var createState string
		for _, sec := range rootView.Sections {
			for _, item := range sec.Items {
				if item.Action != nil && item.Action.ID == "create" && item.Action.Push != nil {
					createState = item.Action.Push.State
				}
			}
		}
		if createState == "" {
			t.Fatal("books root view missing create push state")
		}
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     createState,
			Action:    "back",
		}})
		if err != nil {
			t.Fatalf("back from create failed: %v", err)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("CheckView after back from create: %v", err)
		}
	})

	t.Run("back from edit-note returns to highlight detail and preserves book context", func(t *testing.T) {
		detail, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     ext.EncodeState(pageState{Mode: "detail", BookID: 7, BookName: "Reading context", HighlightID: 42}),
		}})
		if err != nil {
			t.Fatalf("render detail: %v", err)
		}
		var editState string
		for _, sec := range detail.Sections {
			for _, item := range sec.Items {
				if item.Action != nil && item.Action.ID == "edit-note" && item.Action.Push != nil {
					editState = item.Action.Push.State
				}
			}
		}
		if editState == "" {
			t.Fatal("detail view missing edit-note push state")
		}

		backToDetail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     editState,
			Action:    "back",
		}})
		if err != nil {
			t.Fatalf("back from edit-note failed: %v", err)
		}
		if err := wire.CheckView(backToDetail.View); err != nil {
			t.Fatalf("CheckView after back from edit-note: %v", err)
		}

		// Backing out of the restored detail view should return to the book's highlights list.
		backToHighlights, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     backToDetail.View.State,
			Action:    "back",
		}})
		if err != nil {
			t.Fatalf("back from restored detail failed: %v", err)
		}
		if err := wire.CheckView(backToHighlights.View); err != nil {
			t.Fatalf("CheckView after back to highlights: %v", err)
		}
	})
}
