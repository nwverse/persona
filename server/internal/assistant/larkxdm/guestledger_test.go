package larkxdm

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/meetingsessionwire"
)

type fakeGuestLedger struct {
	put      meetingsessionwire.GuestRecord
	putID    string
	target   string
	targetOK bool
	rec      meetingsessionwire.GuestRecord
	recOK    bool
}

func (f *fakeGuestLedger) PutGuest(_ context.Context, id string, rec meetingsessionwire.GuestRecord) error {
	f.putID, f.put = id, rec
	return nil
}
func (f *fakeGuestLedger) GuestTargetOf(_ context.Context, _, _ string, _ meetingsessionwire.GuestKind) (string, bool, error) {
	return f.target, f.targetOK, nil
}
func (f *fakeGuestLedger) GuestRecord(_ context.Context, _ string) (meetingsessionwire.GuestRecord, bool, error) {
	return f.rec, f.recOK, nil
}

func TestRegisterGuestDefaultsReplyToolAndRecordsKey(t *testing.T) {
	l := &fakeGuestLedger{}
	tools, err := RegisterGuest(context.Background(), l, "mac", "sid", "u/oc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0] != ReplyTool {
		t.Fatalf("normalized tools=%v want [%s]", tools, ReplyTool)
	}
	if l.putID != "sid" || l.put.Kind != meetingsessionwire.GuestKindLarkXDM || l.put.LarkxDM != "u/oc" {
		t.Fatalf("recorded wrong: id=%s rec=%+v", l.putID, l.put)
	}
	if l.put.MachineID != "mac" {
		t.Fatalf("machine=%q want mac", l.put.MachineID)
	}
}

func TestRegisterGuestKeepsGivenTools(t *testing.T) {
	l := &fakeGuestLedger{}
	tools, err := RegisterGuest(context.Background(), l, "mac", "sid", "k", []string{"read", "write"})
	if err != nil || len(tools) != 2 {
		t.Fatalf("tools=%v err=%v", tools, err)
	}
	if len(l.put.Tools) != 2 || l.put.Tools[0] != "read" {
		t.Fatalf("recorded tools=%v", l.put.Tools)
	}
}

func TestGuestKeyDelegatesToLedgerKind(t *testing.T) {
	l := &fakeGuestLedger{target: "u/oc", targetOK: true}
	k, ok, err := GuestKey(context.Background(), l, "mac", "sid")
	if err != nil || !ok || k != "u/oc" {
		t.Fatalf("key=%q ok=%v err=%v", k, ok, err)
	}
}

func TestKnowsSessionSameIDAlways(t *testing.T) {
	if !KnowsSession(context.Background(), &fakeGuestLedger{}, "k", "sid", "sid") {
		t.Fatal("same session must match without a ledger read")
	}
}

func TestKnowsSessionAdoptedRuntime(t *testing.T) {
	l := &fakeGuestLedger{recOK: true, rec: meetingsessionwire.GuestRecord{
		Kind: meetingsessionwire.GuestKindLarkXDM, LarkxDM: "u/oc", RuntimeSession: "rt-1"}}
	if !KnowsSession(context.Background(), l, "u/oc", "sid", "rt-1") {
		t.Fatal("adopted runtime session must match")
	}
}

func TestKnowsSessionMissingAndErrorFailClosed(t *testing.T) {
	if KnowsSession(context.Background(), &fakeGuestLedger{}, "k", "sid", "other") {
		t.Fatal("missing record must not match")
	}
	errLedger := &errGuestLedger{}
	if KnowsSession(context.Background(), errLedger, "k", "sid", "other") {
		t.Fatal("ledger error must fail closed")
	}
}

type errGuestLedger struct{}

func (errGuestLedger) PutGuest(context.Context, string, meetingsessionwire.GuestRecord) error {
	return errors.New("x")
}
func (errGuestLedger) GuestTargetOf(context.Context, string, string, meetingsessionwire.GuestKind) (string, bool, error) {
	return "", false, errors.New("x")
}
func (errGuestLedger) GuestRecord(context.Context, string) (meetingsessionwire.GuestRecord, bool, error) {
	return meetingsessionwire.GuestRecord{}, false, errors.New("x")
}
