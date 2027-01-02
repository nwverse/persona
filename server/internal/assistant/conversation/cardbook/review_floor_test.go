package cardbook

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func reviewPermission(id string, created time.Time, requiresReview bool) proto.Interaction {
	return proto.Interaction{
		ID:             id,
		MachineID:      "mac",
		SessionID:      "sess-1",
		Kind:           proto.IxPermission,
		ToolName:       "Lark",
		OutwardWrite:   true,
		Resumable:      true,
		RequiresReview: requiresReview,
		CreatedAt:      created,
		ExpiresAt:      created.Add(10 * time.Minute),
	}
}

// floorStore is the rows review floors are kept in; down fails every read and write.
type floorStore struct {
	rows map[string]db.InteractionRecord
	down bool
}

var errFloorStoreDown = errors.New("store down")

func (s *floorStore) InteractionRecord(_ context.Context, id string) (*db.InteractionRecord, error) {
	if s.down {
		return nil, errFloorStoreDown
	}
	if rec, ok := s.rows[id]; ok {
		return &rec, nil
	}
	return nil, nil
}

func (s *floorStore) InsertInteraction(_ context.Context, ix proto.Interaction) error {
	if s.down {
		return errFloorStoreDown
	}
	s.rows[ix.ID] = db.InteractionRecord{Interaction: ix, Status: "pending"}
	return nil
}

func (s *floorStore) SetInteractionRequiresReview(_ context.Context, ix proto.Interaction) error {
	if s.down {
		return errFloorStoreDown
	}
	rec, ok := s.rows[ix.ID]
	if !ok || rec.Status != "pending" || !rec.Interaction.CreatedAt.Equal(ix.CreatedAt) {
		return codexq.ErrReviewFloorNotRecorded
	}
	rec.Interaction.RequiresReview = true
	s.rows[ix.ID] = rec
	return nil
}

func (s *floorStore) list(b *Book, at time.Time, cards ...proto.Interaction) Listed {
	listed := map[string]proto.Interaction{}
	for _, ix := range cards {
		listed[ix.ID] = ix
	}
	return b.SyncListed(NodeList{
		Machine: "mac",
		Cards:   listed,
		Record:  func(id string) (*db.InteractionRecord, error) { return s.InteractionRecord(context.Background(), id) },
		Intent:  func(*db.InteractionRecord, proto.Interaction) (*db.CodexQuestionIntent, bool) { return nil, false },
	}, at)
}

// settle runs one pass and returns the cards it showed again and those it published for the first time.
func settle(b *Book, updater codexq.ReviewFloorUpdater) (shown, published []proto.Interaction) {
	b.SettleReviews(context.Background(), time.Second, "", updater, time.Hour, time.Minute,
		func(ix proto.Interaction) { shown = append(shown, ix) },
		func(added []proto.Interaction, _ map[string]bool) { published = append(published, added...) },
		func(string, ...any) {})
	return shown, published
}

func TestSettleReviewsPublishesACardTheStoreCouldNotReadWithoutAnotherList(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	for _, tc := range []struct {
		name   string
		stored string // the status of its row, "" for none
	}{{"new card", ""}, {"row without the floor", "pending"}, {"row that ended", "cancelled"}} {
		t.Run(tc.name, func(t *testing.T) {
			var b Book
			ix := reviewPermission("ix_unread", created, false)
			st := &floorStore{rows: map[string]db.InteractionRecord{}, down: true}
			if tc.stored != "" {
				st.rows[ix.ID] = db.InteractionRecord{Interaction: ix, Status: tc.stored}
			}
			if got := st.list(&b, created, ix); len(got.Added) != 0 {
				t.Fatalf("published before its floor is known: %+v", got.Added)
			}
			if shown, published := settle(&b, st); len(shown)+len(published) != 0 {
				t.Fatalf("published while the store is down: %+v %+v", shown, published)
			}
			if v, ok := b.View(ix.ID); !ok || !v.Unpublished() || !v.Display().RequiresReview {
				t.Fatalf("the card must wait, held to a review: ok=%v %+v", ok, v)
			}

			st.down = false // the node does not list it again
			shown, published := settle(&b, st)
			if len(shown) != 0 || len(published) != 1 || !published[0].RequiresReview {
				t.Fatalf("shown=%+v published=%+v, want the card published once with its review", shown, published)
			}
			if v, _ := b.View(ix.ID); v.Unpublished() {
				t.Fatal("a published card is still marked unpublished")
			}
			if rec := st.rows[ix.ID]; tc.stored != "cancelled" && !rec.Interaction.RequiresReview {
				t.Fatalf("its row lacks the floor: %+v", rec)
			}
			if shown, published := settle(&b, st); len(shown)+len(published) != 0 {
				t.Fatalf("settled twice: %+v %+v", shown, published)
			}
		})
	}
}

func TestReadFailureHoldsOnlyCardsThatCarryAReviewFloor(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	card := func(id string, with func(*proto.Interaction)) proto.Interaction {
		ix := proto.Interaction{ID: id, MachineID: "mac", SessionID: "sess-1", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: created}
		with(&ix)
		return ix
	}
	ordinary := card("ix_ordinary", func(*proto.Interaction) {})
	held := []proto.Interaction{
		card("ix_outward", func(ix *proto.Interaction) { ix.OutwardWrite = true }),
		card("ix_gated", func(ix *proto.Interaction) { ix.GatedCommand = &proto.GatedCommandSummary{} }),
		card("ix_preview", func(ix *proto.Interaction) { ix.MessagePreview = &proto.ApprovalMessagePreview{} }),
	}
	var b Book
	st := &floorStore{down: true}
	got := st.list(&b, created, append(held, ordinary)...)
	if len(got.Added) != 1 || got.Added[0].ID != ordinary.ID || got.Added[0].RequiresReview {
		t.Fatalf("added = %+v, want only the ordinary card, without a review", got.Added)
	}
	if v, _ := b.View(ordinary.ID); v.Unpublished() {
		t.Fatal("the ordinary card is held back")
	}
	for _, ix := range held {
		if v, ok := b.View(ix.ID); !ok || !v.Unpublished() || !v.Display().RequiresReview {
			t.Fatalf("%s must wait, held to a review: ok=%v %+v", ix.ID, ok, v)
		}
	}
}

func TestSettleReviewsKeepsAShownCardPublishedAndSavesItsMissingRow(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	var b Book
	ix := reviewPermission("ix_no_row", created, false)
	b.Register(NewDraft(ix, created), nil) // its first save failed: the store has no row
	st := &floorStore{rows: map[string]db.InteractionRecord{}}
	tight := ix
	tight.RequiresReview = true
	if got := st.list(&b, created, tight); len(got.Added) != 0 {
		t.Fatalf("the card the apps have was added again: %+v", got.Added)
	}
	if v, _ := b.View(ix.ID); v.Unpublished() {
		t.Fatal("a card the apps have must stay published while its floor is not durable: the hub takes a missing one as resolved")
	}
	shown, published := settle(&b, st)
	if len(shown) != 1 || !shown[0].RequiresReview || len(published) != 0 {
		t.Fatalf("shown=%+v published=%+v", shown, published)
	}
	if rec := st.rows[ix.ID]; rec.Status != "pending" || !rec.Interaction.RequiresReview {
		t.Fatalf("row = %+v", rec)
	}
}

func TestConfirmJoinReviewPersistedAndJoinSettledRaces(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)

	seedJoinedTightened := func(t *testing.T, id string) (*Book, *Card, proto.Interaction) {
		t.Helper()
		var b Book
		base := reviewPermission(id, created, false)
		card := b.Register(NewDraft(base, created), nil).Card()
		tight := base
		tight.RequiresReview = true
		joined, err := b.Join(context.Background(), tight, nil, false)
		if err != nil || joined.Joining() != JoinWaits || !joined.ReviewRaised() {
			t.Fatalf("Join = (%v, %v), err=%v", joined.Joining(), joined.ReviewRaised(), err)
		}
		if v, ok := b.View(id); !ok || v.Unpublished() || len(b.unsettledReviews("")) != 1 {
			t.Fatalf("expected a published, unsettled card after Join tightening: ok=%v %+v", ok, v)
		}
		return &b, card, tight
	}

	t.Run("write_that_failed_for_the_hook_is_retried_by_a_later_pass", func(t *testing.T) {
		b, _, tight := seedJoinedTightened(t, "ix_cb_retry")
		st := &floorStore{rows: map[string]db.InteractionRecord{}, down: true}
		if shown, published := settle(b, st); len(shown)+len(published) != 0 {
			t.Fatalf("shown while the store is down: %+v %+v", shown, published)
		}
		st.down = false
		if shown, published := settle(b, st); len(shown) != 1 || !shown[0].RequiresReview || len(published) != 0 {
			t.Fatalf("shown=%+v published=%+v, want the card shown once with its review", shown, published)
		}
		if rec := st.rows[tight.ID]; !rec.Interaction.RequiresReview {
			t.Fatalf("row = %+v", rec)
		}
	})

	t.Run("end_session_claimed_before_confirm_returns_ending_without_show", func(t *testing.T) {
		b, card, tight := seedJoinedTightened(t, "ix_cb_end_session")
		ended := b.EndSession(tight.SessionID, func(string) bool { return true }, []string{tight.ID})
		if len(ended) != 1 {
			t.Fatalf("EndSession claimed %d cards, want 1", len(ended))
		}
		_, show, pending, ending, expired, restart := b.ConfirmJoinReviewPersisted(card, context.Background(), tight, nil)
		if show || pending || !ending || expired || restart {
			t.Fatalf("ConfirmJoinReviewPersisted after EndSession = (show=%v pending=%v ending=%v expired=%v restart=%v)", show, pending, ending, expired, restart)
		}
		if shown, published := settle(b, nil); len(shown)+len(published) != 0 {
			t.Fatalf("an EndSession-claimed card was shown again: %+v %+v", shown, published)
		}
		answered, settledEnding, _ := b.JoinSettled(card)
		if answered || !settledEnding {
			t.Fatalf("JoinSettled after EndSession = (answered=%v ending=%v), want (false, true)", answered, settledEnding)
		}
	})

	t.Run("answered_before_confirm_keeps_pending_without_show_or_restart", func(t *testing.T) {
		b, card, tight := seedJoinedTightened(t, "ix_cb_answered")
		yes := true
		ans := answer(b, tight.ID, proto.Resolution{Allow: &yes})
		if ans.Outcome() != AnswerTaken {
			t.Fatalf("Answer outcome = %v, want AnswerTaken", ans.Outcome())
		}
		_, show, pending, ending, expired, restart := b.ConfirmJoinReviewPersisted(card, context.Background(), tight, nil)
		if show || !pending || ending || expired || restart {
			t.Fatalf("ConfirmJoinReviewPersisted after Answer = (show=%v pending=%v ending=%v expired=%v restart=%v)", show, pending, ending, expired, restart)
		}
		answered, settledEnding, _ := b.JoinSettled(card)
		if !answered || settledEnding {
			t.Fatalf("JoinSettled after Answer = (answered=%v ending=%v), want (true, false)", answered, settledEnding)
		}
	})

	t.Run("removed_before_confirm_returns_not_pending", func(t *testing.T) {
		b, card, tight := seedJoinedTightened(t, "ix_cb_removed")
		if b.TakeID(tight.ID) == nil {
			t.Fatal("TakeID returned nil")
		}
		_, show, pending, ending, expired, restart := b.ConfirmJoinReviewPersisted(card, context.Background(), tight, nil)
		if show || pending || ending || expired || restart {
			t.Fatalf("ConfirmJoinReviewPersisted after TakeID = (show=%v pending=%v ending=%v expired=%v restart=%v)", show, pending, ending, expired, restart)
		}
	})

	t.Run("grace_timer_preserved_until_confirm_and_fires_if_unconfirmed", func(t *testing.T) {
		var b Book
		base := reviewPermission("ix_cb_grace", created, false)
		base.ExpiresAt = time.Now().UTC().Add(120 * time.Millisecond)
		fired := make(chan struct{}, 1)
		card := b.Register(NewDraft(base, created), nil).Card()
		if left := b.Leave(card, false, NewGrace(time.Minute, func(c *Card, _ proto.Interaction) {
			b.Take(c)
			select {
			case fired <- struct{}{}:
			default:
			}
		})); left.Left() != LeftOrphaned {
			t.Fatalf("Leave = %v, want LeftOrphaned", left.Left())
		}

		tight := base
		tight.RequiresReview = true
		joined, err := b.Join(context.Background(), tight, nil, false)
		if err != nil || !joined.ReviewRaised() {
			t.Fatalf("Join = (%v, %v), err=%v", joined.Joining(), joined.ReviewRaised(), err)
		}
		select {
		case <-fired:
		case <-time.After(3 * time.Second):
			t.Fatal("preserved orphan grace timer did not fire after unconfirmed Join")
		}
		_, show, pending, ending, _, _ := b.ConfirmJoinReviewPersisted(card, context.Background(), tight, nil)
		if show || pending || !ending {
			t.Fatalf("ConfirmJoinReviewPersisted after grace fired = (show=%v pending=%v ending=%v)", show, pending, ending)
		}
	})
}

func TestRapidCardbookMonotonicReviewFloor(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		steps := rapid.SliceOfN(rapid.Bool(), 2, 6).Draw(rt, "requires_review_steps")
		useJoin := rapid.Bool().Draw(rt, "use_join")
		created := time.Now().UTC().Truncate(time.Millisecond)
		var b Book

		want := false
		for i, req := range steps {
			if req {
				want = true
			}
			ix := reviewPermission("ix_rapid_cb", created, req)
			if i == 0 {
				b.Register(NewDraft(ix, created), nil)
			} else if useJoin {
				joined, err := b.Join(context.Background(), ix, nil, false)
				if err != nil {
					rt.Fatalf("Join: %v", err)
				}
				if joined.ReviewRaised() {
					b.ConfirmJoinReviewPersisted(joined.Card(), context.Background(), ix, nil)
				}
			} else {
				(&floorStore{}).list(&b, created.Add(time.Duration(i)*time.Second), ix)
				settle(&b, nil)
			}
			v, ok := b.View(ix.ID)
			if !ok {
				rt.Fatal("card disappeared")
			}
			if v.Display().RequiresReview != want {
				rt.Fatalf("step %d (useJoin=%v steps=%v): RequiresReview=%v, want %v", i, useJoin, steps, v.Display().RequiresReview, want)
			}
		}
	})
}

func TestSyncListedSlowDurableLookupDoesNotBlockOtherSessions(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	var b Book

	other := reviewPermission("ix_other_sess", created, false)
	other.SessionID = "sess-other"
	b.Register(NewDraft(other, created), nil)

	slow := reviewPermission("ix_slow_lookup", created, false)
	slow.SessionID = "sess-slow"
	storedSlow := slow
	storedSlow.RequiresReview = true

	entered := make(chan struct{})
	release := make(chan struct{})
	syncDone := make(chan Listed, 1)
	go func() {
		got := b.SyncListed(NodeList{
			Machine: "mac",
			Cards:   map[string]proto.Interaction{slow.ID: slow},
			Record: func(id string) (*db.InteractionRecord, error) {
				if id == slow.ID {
					close(entered)
					<-release
					return &db.InteractionRecord{Interaction: storedSlow, Status: "pending"}, nil
				}
				return nil, nil
			},
			Intent: func(*db.InteractionRecord, proto.Interaction) (*db.CodexQuestionIntent, bool) { return nil, false },
		}, created.Add(time.Second))
		syncDone <- got
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("SyncListed did not start slow durable lookup")
	}

	// While SyncListed is blocked in slow DB lookup, snapshot reads, answers, and registrations on
	// unrelated sessions must complete without waiting on Book's lock.
	opsDone := make(chan error, 1)
	go func() {
		views := b.Views()
		foundOther := false
		for _, v := range views {
			if v.Display().ID == other.ID {
				foundOther = true
			}
		}
		if !foundOther {
			opsDone <- errors.New("snapshot missing other session card")
			return
		}
		yes := true
		if ans := answer(&b, other.ID, proto.Resolution{Allow: &yes}); ans.Outcome() != AnswerTaken {
			opsDone <- errors.New("Answer on other session did not succeed")
			return
		}
		third := reviewPermission("ix_third_sess", created, false)
		third.SessionID = "sess-third"
		b.Register(NewDraft(third, created), nil)
		opsDone <- nil
	}()

	select {
	case err := <-opsDone:
		if err != nil {
			close(release)
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		close(release)
		t.Fatal("slow SyncListed Record lookup blocked unrelated session snapshot/Answer/Register")
	}

	close(release)
	got := <-syncDone
	if len(got.Added) != 1 || got.Added[0].ID != slow.ID || !got.Added[0].RequiresReview {
		t.Fatalf("expected slow card to inherit durable RequiresReview=true after prefetch, got added=%+v", got.Added)
	}
}

func TestSyncListedConcurrentNewCardDuringPrefetchHandledSafely(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	var b Book

	base := reviewPermission("ix_concurrent_prefetch", created, false)
	tight := base
	tight.RequiresReview = true

	entered := make(chan struct{})
	release := make(chan struct{})
	syncDone := make(chan Listed, 1)
	go func() {
		got := b.SyncListed(NodeList{
			Machine: "mac",
			Cards:   map[string]proto.Interaction{tight.ID: tight},
			Record: func(string) (*db.InteractionRecord, error) {
				close(entered)
				<-release
				return nil, nil
			},
			Intent: func(*db.InteractionRecord, proto.Interaction) (*db.CodexQuestionIntent, bool) { return nil, false },
		}, created.Add(time.Second))
		syncDone <- got
	}()

	<-entered
	// Concurrent interaction.create registers the same occurrence with RequiresReview=false while
	// SyncListed is still pre-fetching outside b.mu.
	b.Register(NewDraft(base, created), nil)
	close(release)

	got := <-syncDone
	if left := b.unsettledReviews("mac"); len(got.Added) != 0 || len(left) != 1 || left[0].ix.ID != base.ID {
		t.Fatalf("concurrent live registration must be tightened without duplicating: added=%d unsettled=%d", len(got.Added), len(left))
	}
	v, ok := b.View(base.ID)
	if !ok || !v.Display().RequiresReview || v.Unpublished() {
		t.Fatalf("expected the live card tightened and still published: ok=%v %+v", ok, v)
	}
}

// A card that needed a review from the start, and whose first save failed, has no row, or a row of an earlier moment
// without the floor. Listing it again must save the floor, also when the list itself no longer asks for a review.
func TestSyncListedSavesTheFloorALiveReviewCardLacksInTheStore(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	live := reviewPermission("ix_live_review", created, true)
	loose, older := live, live
	loose.RequiresReview = false
	older.CreatedAt = created.Add(-time.Hour)
	for _, tc := range []struct {
		name   string
		row    *db.InteractionRecord
		listed proto.Interaction
		saves  bool
	}{
		{"no row", nil, live, true},
		{"no row, listed without a review", nil, loose, true},
		{"row without the floor", &db.InteractionRecord{Interaction: loose, Status: "pending"}, live, true},
		{"row without the floor, listed without a review", &db.InteractionRecord{Interaction: loose, Status: "pending"}, loose, true},
		{"only an older occurrence's row", &db.InteractionRecord{Interaction: older, Status: "resolved"}, loose, true},
		{"row with the floor", &db.InteractionRecord{Interaction: live, Status: "pending"}, loose, false},
		{"row that ended", &db.InteractionRecord{Interaction: loose, Status: "resolved"}, loose, false},
	} {
		for _, source := range []string{"asked by its hook", "listed"} {
			t.Run(source+"/"+tc.name, func(t *testing.T) {
				var b Book
				st := &floorStore{rows: map[string]db.InteractionRecord{}}
				if source == "listed" {
					if got := st.list(&b, created, live); len(got.Added) != 1 || len(b.unsettledReviews("mac")) != 0 {
						t.Fatalf("added = %+v, want the live card without a pending floor", got.Added)
					}
				} else {
					b.Register(NewDraft(live, created), nil)
				}
				if tc.row != nil {
					st.rows[live.ID] = *tc.row
				}
				if got := st.list(&b, created, tc.listed); len(got.Added) != 0 {
					t.Fatalf("the live card was added again: %+v", got.Added)
				}
				if n := len(b.unsettledReviews("mac")); (n == 1) != tc.saves {
					t.Fatalf("unsettled = %d, want saves=%v", n, tc.saves)
				}
				if v, _ := b.View(live.ID); v.Unpublished() || !v.Display().RequiresReview {
					t.Fatalf("the live card must stay published with its review: %+v", v)
				}
				if !tc.saves {
					return
				}

				st.down = true
				if shown, published := settle(&b, st); len(shown)+len(published) != 0 || len(b.unsettledReviews("mac")) != 1 {
					t.Fatalf("a failed write must keep the floor pending: shown=%+v published=%+v", shown, published)
				}
				st.down = false
				if shown, published := settle(&b, st); len(shown) != 1 || !shown[0].RequiresReview || len(published) != 0 {
					t.Fatalf("shown=%+v published=%+v", shown, published)
				}
				if rec := st.rows[live.ID]; rec.Status != "pending" || !rec.Interaction.RequiresReview || !rec.Interaction.CreatedAt.Equal(created) {
					t.Fatalf("row = %+v", rec)
				}
				st.list(&b, created, tc.listed)
				if n := len(b.unsettledReviews("mac")); n != 0 {
					t.Fatalf("a saved floor is pending again: %d", n)
				}
			})
		}
	}
}

// A card that is not resumable has its row cancelled when the manager starts. Listed again, its first save reopens that
// row; when the save fails, the next pass must, or it would be retried until the card ends.
func TestSettleReviewsReopensTheRowStartupCancelled(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	ix := reviewPermission("ix_cancelled_at_startup", created, true)
	ix.Resumable = false
	st := &floorStore{rows: map[string]db.InteractionRecord{ix.ID: {Interaction: ix, Status: "cancelled"}}}
	var b Book
	if got := st.list(&b, created, ix); len(got.Added) != 1 {
		t.Fatalf("added = %+v, want the card", got.Added)
	}
	st.down = true
	if err := b.Save(t.Context(), st.InsertInteraction, ix); !errors.Is(err, errFloorStoreDown) {
		t.Fatalf("Save = %v", err)
	}
	st.down = false
	if shown, published := settle(&b, st); len(shown) != 1 || !shown[0].RequiresReview || len(published) != 0 {
		t.Fatalf("shown=%+v published=%+v, want the card shown once with its review", shown, published)
	}
	if rec := st.rows[ix.ID]; rec.Status != "pending" || !rec.Interaction.RequiresReview {
		t.Fatalf("row = %+v", rec)
	}
	if n := len(b.unsettledReviews("")); n != 0 {
		t.Fatalf("still retried: %d", n)
	}
}

func TestFailedSaveHoldsOnlyTheSameCardThatNeedsAReview(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Millisecond)
	later := reviewPermission("ix_hold", created.Add(time.Second), true)
	for _, tc := range []struct {
		name       string
		live, save proto.Interaction
		want       int
	}{
		{"needs a review", reviewPermission("ix_hold", created, true), reviewPermission("ix_hold", created, true), 1},
		{"raised while its first save ran", reviewPermission("ix_hold", created, true), reviewPermission("ix_hold", created, false), 1},
		{"needs none", reviewPermission("ix_hold", created, false), reviewPermission("ix_hold", created, false), 0},
		{"replaced by a later card", later, reviewPermission("ix_hold", created, true), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b Book
			st := &floorStore{rows: map[string]db.InteractionRecord{}}
			save := func(want error) {
				t.Helper()
				if err := b.Save(t.Context(), st.InsertInteraction, tc.save); !errors.Is(err, want) {
					t.Fatalf("Save = %v, want %v", err, want)
				}
			}
			b.Register(NewDraft(tc.live, created), nil)
			save(nil)
			if n := len(b.unsettledReviews("")); n != 0 {
				t.Fatalf("unsettled = %d after a save that worked", n)
			}
			st.down = true
			save(errFloorStoreDown)
			if n := len(b.unsettledReviews("")); n != tc.want {
				t.Fatalf("unsettled = %d, want %d", n, tc.want)
			}
		})
	}
}
