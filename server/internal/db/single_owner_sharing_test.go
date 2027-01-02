package db

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSingleOwnerSelfClaimDBAndConcurrency(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	issuer := "issuer-selfclaim-" + rand.Text()

	// 0 owners: IsSoleOwnerSubject is false.
	if ok, err := d.IsSoleOwnerSubject(ctx, issuer, "10000000-0000-4000-8000-000000000001"); err != nil || ok {
		t.Fatalf("0-owner IsSoleOwnerSubject = (%v, %v), want (false, nil)", ok, err)
	}

	subA, err := d.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "create sole owner")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := d.IsSoleOwnerSubject(ctx, issuer, subA.Subject); err != nil || !ok {
		t.Fatalf("1-owner matching IsSoleOwnerSubject = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := d.IsSoleOwnerSubject(ctx, issuer, "10000000-0000-4000-8000-000000000099"); err != nil || ok {
		t.Fatalf("1-owner mismatch IsSoleOwnerSubject = (%v, %v), want (false, nil)", ok, err)
	}

	credEnrolled := "dev-enrolled-" + rand.Text()
	hashEnrolled := "hash-enrolled-" + rand.Text()
	if err := d.CreateDeviceToken(ctx, DeviceToken{ID: credEnrolled, Name: "Owner Laptop", Kind: "web", Role: "full"}, hashEnrolled); err != nil {
		t.Fatal(err)
	}
	if _, err := d.EnrollOwner(ctx, issuer, credEnrolled, subA.Subject, "admin-1", "enroll laptop", 0); err != nil {
		t.Fatal(err)
	}
	credUnenrolled := "dev-unenrolled-" + rand.Text()
	hashUnenrolled := "hash-unenrolled-" + rand.Text()
	if err := d.CreateDeviceToken(ctx, DeviceToken{ID: credUnenrolled, Name: "Unenrolled Browser", Kind: "web", Role: "full"}, hashUnenrolled); err != nil {
		t.Fatal(err)
	}
	credWatch := "dev-watch-" + rand.Text()
	hashWatch := "hash-watch-" + rand.Text()
	if err := d.CreateDeviceToken(ctx, DeviceToken{ID: credWatch, Name: "Watch", Kind: "watch", Role: "answer"}, hashWatch); err != nil {
		t.Fatal(err)
	}

	// Unenrolled and non-ordinary credentials are refused by AdmitOwnerWithSingleOwnerFence.
	if _, _, _, err := d.AdmitOwnerWithSingleOwnerFence(ctx, issuer, hashUnenrolled); !errors.Is(err, ErrOwnerAdmission) {
		t.Fatalf("unenrolled fence err = %v, want ErrOwnerAdmission", err)
	}
	if _, _, _, err := d.AdmitOwnerWithSingleOwnerFence(ctx, issuer, hashWatch); !errors.Is(err, ErrOwnerAdmission) {
		t.Fatalf("watch fence err = %v, want ErrOwnerAdmission", err)
	}

	// Single-owner fence grants soleOwner=true and blocks concurrent CreateOwnerSubject until release.
	binding, sole, release, err := d.AdmitOwnerWithSingleOwnerFence(ctx, issuer, hashEnrolled)
	if err != nil {
		t.Fatalf("AdmitOwnerWithSingleOwnerFence: %v", err)
	}
	if !sole || binding.Subject == nil || *binding.Subject != subA.Subject || binding.CredentialID != credEnrolled {
		release()
		t.Fatalf("unexpected fence result: binding=%+v sole=%v", binding, sole)
	}

	// Concurrent CreateOwnerSubject must block while the single-owner SHARE fence is held.
	createdCh := make(chan error, 1)
	go func() {
		_, cerr := d.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "add second owner concurrently")
		createdCh <- cerr
	}()
	select {
	case err := <-createdCh:
		release()
		t.Fatalf("CreateOwnerSubject completed while single-owner SHARE fence was still held (err=%v)", err)
	case <-time.After(150 * time.Millisecond):
		// Expected: blocked on LOCK TABLE owner_subjects IN SHARE MODE.
	}
	release()
	select {
	case err := <-createdCh:
		if err != nil {
			t.Fatalf("CreateOwnerSubject after release failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("CreateOwnerSubject did not unblock after fence release")
	}

	// Now that 2 owners exist, IsSoleOwnerSubject is false and fence returns soleOwner=false.
	if ok, err := d.IsSoleOwnerSubject(ctx, issuer, subA.Subject); err != nil || ok {
		t.Fatalf("2-owner IsSoleOwnerSubject = (%v, %v), want (false, nil)", ok, err)
	}
	b2, sole2, rel2, err := d.AdmitOwnerWithSingleOwnerFence(ctx, issuer, hashEnrolled)
	if err != nil {
		t.Fatalf("2-owner fence err: %v", err)
	}
	rel2()
	if sole2 || b2.Subject == nil || *b2.Subject != subA.Subject {
		t.Fatalf("2-owner fence = (%+v, %v), want soleOwner=false", b2, sole2)
	}
}

func TestAutoEnrollSingleOwnerBrowserDeviceAndRaces(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	issuer := "issuer-qr-" + rand.Text()

	newToken := func(id, name, kind, role string) string {
		if err := d.CreateDeviceToken(ctx, DeviceToken{ID: id, Name: name, Kind: kind, Role: role}, "hash-"+id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	// 0 owners: auto-enroll returns (nil, nil).
	phone0 := newToken("dev-phone0-"+rand.Text(), "Phone Zero", "phone", "full")
	web0 := newToken("dev-web0-"+rand.Text(), "Browser Zero", "web", "full")
	if b, err := d.AutoEnrollSingleOwnerBrowserDevice(ctx, issuer, web0, phone0); err != nil || b != nil {
		t.Fatalf("0-owner auto-enroll = (%+v, %v), want (nil, nil)", b, err)
	}

	// Create sole owner and enroll phone.
	subA, err := d.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "sole owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.EnrollOwner(ctx, issuer, phone0, subA.Subject, "admin-1", "enroll phone", 0); err != nil {
		t.Fatal(err)
	}

	// Single owner + enrolled full phone -> new web credential auto-enrolled with audit entry naming approver.
	enrolled, err := d.AutoEnrollSingleOwnerBrowserDevice(ctx, issuer, web0, phone0)
	if err != nil || enrolled == nil || enrolled.Subject == nil || *enrolled.Subject != subA.Subject || enrolled.Revision != 1 {
		t.Fatalf("single-owner auto-enroll = (%+v, %v)", enrolled, err)
	}

	// Idempotent: second call returns (nil, nil) and writes no duplicate audit row.
	if dup, err := d.AutoEnrollSingleOwnerBrowserDevice(ctx, issuer, web0, phone0); err != nil || dup != nil {
		t.Fatalf("duplicate auto-enroll = (%+v, %v), want (nil, nil)", dup, err)
	}

	audits, err := d.OwnerEnrollmentAudits(ctx, issuer)
	if err != nil {
		t.Fatal(err)
	}
	var autoCount int
	for _, a := range audits {
		if a.Action == OwnerEnrollmentActionAutoEnrolled && a.CredentialID == web0 {
			autoCount++
			if a.Administrator != OwnerEnrollmentActorAuto || a.ApprovingCredentialID != phone0 ||
				!strings.Contains(a.Reason, "Phone Zero") || !strings.Contains(a.Reason, phone0) {
				t.Fatalf("unexpected auto_enrolled audit: %+v", a)
			}
		}
	}
	if autoCount != 1 {
		t.Fatalf("auto_enrolled audit count for %s = %d, want 1", web0, autoCount)
	}
	autoProvenance, err := d.OwnerAutoEnrollments(ctx, issuer)
	if err != nil || len(autoProvenance) != 1 || autoProvenance[0].CredentialID != web0 || autoProvenance[0].ApprovingCredentialID != phone0 {
		t.Fatalf("OwnerAutoEnrollments = %+v, err=%v", autoProvenance, err)
	}

	// Refusals: unenrolled approver, revoked approver, non-web target, non-full target, self-approval.
	unenrolledPhone := newToken("dev-unphone-"+rand.Text(), "Unenrolled Phone", "phone", "full")
	webUnenrolled := newToken("dev-webun-"+rand.Text(), "Browser Unenrolled", "web", "full")
	if b, err := d.AutoEnrollSingleOwnerBrowserDevice(ctx, issuer, webUnenrolled, unenrolledPhone); err != nil || b != nil {
		t.Fatalf("unenrolled approver = (%+v, %v), want (nil, nil)", b, err)
	}
	nonWebTarget := newToken("dev-phone2-"+rand.Text(), "Phone Two", "phone", "full")
	if b, err := d.AutoEnrollSingleOwnerBrowserDevice(ctx, issuer, nonWebTarget, phone0); err != nil || b != nil {
		t.Fatalf("non-web target = (%+v, %v), want (nil, nil)", b, err)
	}
	answerWeb := newToken("dev-answeb-"+rand.Text(), "Answer Web", "web", "answer")
	if b, err := d.AutoEnrollSingleOwnerBrowserDevice(ctx, issuer, answerWeb, phone0); err != nil || b != nil {
		t.Fatalf("answer-role target = (%+v, %v), want (nil, nil)", b, err)
	}
	if b, err := d.AutoEnrollSingleOwnerBrowserDevice(ctx, issuer, phone0, phone0); err != nil || b != nil {
		t.Fatalf("self-approval = (%+v, %v), want (nil, nil)", b, err)
	}

	// Concurrent race: AutoEnrollSingleOwnerBrowserDevice vs WithdrawOwner(approver).
	revokingPhone := newToken("dev-revphone-"+rand.Text(), "Revoking Phone", "phone", "full")
	if _, err := d.EnrollOwner(ctx, issuer, revokingPhone, subA.Subject, "admin-1", "enroll", 0); err != nil {
		t.Fatal(err)
	}
	webRevRace := newToken("dev-webrev-"+rand.Text(), "Browser Rev Race", "web", "full")
	var wg sync.WaitGroup
	var enrollRes *OwnerBinding
	var enrollErr, withdrawErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		enrollRes, enrollErr = d.AutoEnrollSingleOwnerBrowserDevice(ctx, issuer, webRevRace, revokingPhone)
	}()
	go func() {
		defer wg.Done()
		_, withdrawErr = d.WithdrawOwner(ctx, issuer, revokingPhone, "admin-1", "withdraw", 1)
	}()
	wg.Wait()
	if enrollErr != nil || withdrawErr != nil {
		t.Fatalf("withdraw race errors: enroll=%v withdraw=%v", enrollErr, withdrawErr)
	}
	// After revocation, revokingPhone can never auto-enroll another browser.
	webAfterRev := newToken("dev-webafterrev-"+rand.Text(), "Browser After Rev", "web", "full")
	if b, err := d.AutoEnrollSingleOwnerBrowserDevice(ctx, issuer, webAfterRev, revokingPhone); err != nil || b != nil {
		t.Fatalf("revoked approver = (%+v, %v), want (nil, nil) (prior race res=%+v)", b, err, enrollRes)
	}

	// Concurrent race: AutoEnrollSingleOwnerBrowserDevice vs CreateOwnerSubject (second owner).
	issuerRace := "issuer-qrrace-" + rand.Text()
	sub1, err := d.CreateOwnerSubject(ctx, issuerRace, "Owner 1", "admin-1", "first")
	if err != nil {
		t.Fatal(err)
	}
	raceApprover := newToken("dev-raceapp-"+rand.Text(), "Race Phone", "phone", "full")
	if _, err := d.EnrollOwner(ctx, issuerRace, raceApprover, sub1.Subject, "admin-1", "enroll", 0); err != nil {
		t.Fatal(err)
	}
	// Create two web devices whose IDs sort on both sides of raceApprover to exercise deterministic lock order.
	webLow := newToken("aaa-web-"+rand.Text(), "Browser Low", "web", "full")
	webHigh := newToken("zzz-web-"+rand.Text(), "Browser High", "web", "full")
	var createErr error
	wg.Add(3)
	go func() {
		defer wg.Done()
		if _, err := d.AutoEnrollSingleOwnerBrowserDevice(ctx, issuerRace, webLow, raceApprover); err != nil {
			t.Errorf("auto-enroll webLow: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		if _, err := d.AutoEnrollSingleOwnerBrowserDevice(ctx, issuerRace, webHigh, raceApprover); err != nil {
			t.Errorf("auto-enroll webHigh: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		_, createErr = d.CreateOwnerSubject(ctx, issuerRace, "Owner 2", "admin-1", "second owner")
	}()
	wg.Wait()
	if createErr != nil {
		t.Fatalf("CreateOwnerSubject during race: %v", createErr)
	}

	// Once 2 owners exist, AutoEnrollSingleOwnerBrowserDevice ALWAYS returns (nil, nil).
	webMulti := newToken("dev-webmulti-"+rand.Text(), "Browser Multi", "web", "full")
	if b, err := d.AutoEnrollSingleOwnerBrowserDevice(ctx, issuerRace, webMulti, raceApprover); err != nil || b != nil {
		t.Fatalf("multi-owner auto-enroll = (%+v, %v), want (nil, nil)", b, err)
	}
	if b, err := d.OwnerBinding(ctx, issuerRace, webMulti); err != nil || b.Subject != nil {
		t.Fatalf("multi-owner browser unexpectedly bound: %+v, err=%v", b, err)
	}
}
