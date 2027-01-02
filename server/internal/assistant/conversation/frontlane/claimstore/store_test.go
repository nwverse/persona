package claimstore

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func open(t *testing.T) *Store {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(context.Background(), url, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	return New(d)
}

// One message has one claim, whoever asks for it and however often; what was answered is told once, and again only to a
// retry of the message that told it or after that message did not go in.
func TestFrontLaneClaims(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	at := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	claim := func(id, who, said, answer string, at time.Time) db.FrontLaneClaim {
		t.Helper()
		c, err := d.ClaimFrontLane(ctx, db.FrontLaneClaim{Conversation: "main", ClientMsgID: id, Claim: who, Said: said, Answer: answer, At: at})
		if err != nil || len(c) != 1 {
			t.Fatal(c, err)
		}
		return c[0]
	}
	if _, ok, err := oneFrontLaneClaim(t, d, "main", "m1"); ok || err != nil {
		t.Fatalf("a message nobody took has a claim (%v)", err)
	}
	claim("m1", db.FrontLaneFront, "q1", "a1", at)
	if c := claim("m1", db.FrontLaneMain, "", "", at.Add(time.Second)); c.Claim != db.FrontLaneFront || c.Answer != "a1" {
		t.Errorf("a second claim replaced the first: %+v", c)
	}
	claim("m2", db.FrontLaneMain, "", "", at.Add(time.Second))
	if c := claim("m2", db.FrontLaneFront, "q2", "a2", at.Add(2*time.Second)); c.Claim != db.FrontLaneMain {
		t.Errorf("a second claim replaced the first: %+v", c)
	}
	claim("m3", db.FrontLaneFront, "q3", "a3", at.Add(3*time.Second))
	ids := func(rows []db.FrontLaneClaim, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range rows {
			out = append(out, c.ClientMsgID)
		}
		return out
	}
	if got := ids(d.FrontLaneTaken(ctx, "main", at.Add(time.Second), 5)); !slices.Equal(got, []string{"m3"}) {
		t.Errorf("answers since = %v", got)
	}
	if got := ids(d.FrontLaneTaken(ctx, "main", at, 1)); !slices.Equal(got, []string{"m3"}) {
		t.Errorf("the latest answer = %v", got)
	}
	for _, step := range []struct {
		by   string
		want []string
	}{{"m4", []string{"m1", "m3"}}, {"m4", []string{"m1", "m3"}}, {"m5", nil}} {
		if got := ids(d.TellFrontLane(ctx, "main", step.by)); !slices.Equal(got, step.want) {
			t.Errorf("told with %s: %v, want %v", step.by, got, step.want)
		}
	}
	if err := d.FrontLaneNotTold(ctx, "main", "m4"); err != nil {
		t.Fatal(err)
	}
	if got := ids(d.TellFrontLane(ctx, "main", "m5")); !slices.Equal(got, []string{"m1", "m3"}) {
		t.Errorf("told after a send that failed: %v", got)
	}
	claim("m6", db.FrontLaneMain, "", "", at.Add(frontLaneKeep+time.Second))
	if _, ok, _ := oneFrontLaneClaim(t, d, "main", "m1"); ok {
		t.Error("an old claim was kept")
	}
	if _, ok, _ := oneFrontLaneClaim(t, d, "main", "m3"); !ok {
		t.Error("a claim within its time was dropped")
	}
	if _, err := d.ClaimFrontLane(ctx, db.FrontLaneClaim{Conversation: "main", ClientMsgID: "m7", Claim: db.FrontLaneFront, At: at}); err == nil {
		t.Error("an answer with no words was claimed")
	}
}

// A message that was handed to a lead is one the conversation did not get. It can go back to it once, and only from a lead.
func TestFrontLaneLeadClaims(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	at := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	for _, c := range []db.FrontLaneClaim{
		{ClientMsgID: "m1", Claim: db.FrontLaneLead, Said: "Move the button", Lead: "lead-1"},
		{ClientMsgID: "m2", Claim: db.FrontLaneFront, Said: "How many?", Answer: "Two."},
	} {
		c.Conversation, c.At = "main", at
		if _, err := d.ClaimFrontLane(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.ClaimFrontLane(ctx, db.FrontLaneClaim{Conversation: "main", ClientMsgID: "m3", Claim: db.FrontLaneLead, Said: "x", At: at}); err == nil {
		t.Error("a message was handed to no lead")
	}
	if c, ok, err := oneFrontLaneClaim(t, d, "main", "m1"); err != nil || !ok || c.Lead != "lead-1" || c.Said != "Move the button" {
		t.Errorf("the claim = %+v, %v, %v", c, ok, err)
	}
	if rows, err := d.FrontLaneTaken(ctx, "main", at, 5); err != nil || len(rows) != 2 {
		t.Errorf("the conversation did not get %+v (%v), want both", rows, err)
	}
	if rows, err := d.TellFrontLane(ctx, "main", "m4"); err != nil || len(rows) != 2 {
		t.Errorf("the conversation is told of %+v (%v), want both", rows, err)
	}
	for _, step := range []struct {
		id, by string
		want   bool
	}{{"m1", "m5", true}, {"m1", "m5", true}, {"m1", "m6", false}, {"m2", "m5", false}, {"m9", "m5", false}, {"", "m5", false}, {"m1", "m6", true}} {
		if step.id == "" { // that message did not go in
			if err := d.FrontLaneNotTold(ctx, "main", step.by); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := d.ReturnFrontLane(ctx, "main", step.id, 0, step.by); err != nil || got != step.want {
			t.Errorf("giving %s back as %s = %v, %v, want %v", step.id, step.by, got, err, step.want)
		}
	}
	if c, _, _ := oneFrontLaneClaim(t, d, "main", "m1"); c.Claim != db.FrontLaneMain || c.Lead != "" || c.Said != "" || c.ToldBy != "m6" {
		t.Errorf("the claim given back = %+v", c)
	}
}

// The requests in one message are claimed together, and each goes its own way after that.
func TestFrontLaneSplitClaims(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	at := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	split := func(id string, second db.FrontLaneClaim) []db.FrontLaneClaim {
		first := db.FrontLaneClaim{Claim: db.FrontLaneMain, Said: "book the dentist"}
		second.Part = 1
		for _, c := range []*db.FrontLaneClaim{&first, &second} {
			c.Conversation, c.ClientMsgID, c.At = "main", id, at
		}
		return []db.FrontLaneClaim{first, second}
	}
	lead := db.FrontLaneClaim{Claim: db.FrontLaneLead, Said: "Move the button", Lead: "lead-1"}
	parts := split("m1", lead)
	if got, err := d.ClaimFrontLane(ctx, parts...); err != nil || !slices.Equal(got, parts) {
		t.Fatalf("claimed %+v, %v", got, err)
	}
	// A try that decided otherwise finds both, and adds nothing.
	whole := db.FrontLaneClaim{Conversation: "main", ClientMsgID: "m1", Claim: db.FrontLaneMain, At: at.Add(time.Second)}
	for _, again := range [][]db.FrontLaneClaim{{whole}, split("m1", db.FrontLaneClaim{Claim: db.FrontLaneLead, Said: "x", Lead: "lead-2"})} {
		if got, err := d.ClaimFrontLane(ctx, again...); err != nil || len(got) != 2 || got[0].Said != "book the dentist" || got[1].Lead != "lead-1" {
			t.Errorf("a second try finds %+v, %v", got, err)
		}
	}
	whole.ClientMsgID = "m2"
	if _, err := d.ClaimFrontLane(ctx, whole); err != nil {
		t.Fatal(err)
	}
	if got, err := d.ClaimFrontLane(ctx, split("m2", lead)...); err != nil || len(got) != 1 {
		t.Errorf("a message that was whole is now %+v, %v", got, err)
	}
	// Both or none: the second one cannot be written.
	if _, err := d.ClaimFrontLane(ctx, split("m3", db.FrontLaneClaim{Claim: db.FrontLaneFront, Said: "no answer"})...); err == nil {
		t.Error("half a message was claimed")
	}
	if got, err := d.FrontLaneClaims(ctx, "main", "m3"); err != nil || len(got) != 0 {
		t.Errorf("half a message has %+v, %v", got, err)
	}
	if rows, err := d.TellFrontLane(ctx, "main", "m1"); err != nil || len(rows) != 1 || rows[0].Part != 1 {
		t.Errorf("the conversation is told of %+v, %v", rows, err)
	}
	if ok, err := d.ReturnFrontLane(ctx, "main", "m1", 0, "m4"); ok || err != nil {
		t.Errorf("the conversation's own request was given to it again (%v)", err)
	}
	if ok, err := d.ReturnFrontLane(ctx, "main", "m1", 1, "m4"); !ok || err != nil {
		t.Errorf("the lead's request was not given back (%v)", err)
	}
	if got, _ := d.FrontLaneClaims(ctx, "main", "m1"); got[0].Said != "book the dentist" || got[0].ToldBy != "" || got[1].Claim != db.FrontLaneMain || got[1].ToldBy != "m4" {
		t.Errorf("the claims are now %+v", got)
	}
}

func oneFrontLaneClaim(t *testing.T, d *Store, conversation, id string) (db.FrontLaneClaim, bool, error) {
	t.Helper()
	parts, err := d.FrontLaneClaims(t.Context(), conversation, id)
	if err != nil || len(parts) == 0 {
		return db.FrontLaneClaim{}, false, err
	}
	return parts[0], true, nil
}
