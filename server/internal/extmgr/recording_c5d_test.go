package extmgr

import "testing"

func TestRecordingC5dCandidateSelectionKeepsLegacySeal(t *testing.T) {
	if recordingRuntimeEnabled(recordingExtensionID, true) {
		t.Fatal("legacy selection must keep the candidate sealed")
	}
	if !recordingRuntimeEnabledFor(recordingExtensionID, true, true) {
		t.Fatal("explicit candidate selection must allow the stored enabled row")
	}
	if recordingRuntimeEnabledFor(recordingExtensionID, false, true) {
		t.Fatal("candidate selection must not override an owner-disabled extension")
	}
	if !recordingRuntimeEnabledFor("mail", true, false) {
		t.Fatal("the recording seal changed another extension")
	}
}

func TestRecordingC5dTrialCLIRequiresExplicitManagerAndRecording(t *testing.T) {
	if _, err := checkExtensionArgs([]string{"drain", "--recording-writer", "candidate", "--id", "recording", "--manager", "m1"}); err != nil {
		t.Fatalf("valid trial arguments: %v", err)
	}
	if _, err := checkExtensionArgs([]string{"drain", "--recording-writer", "candidate", "--id", "recording"}); err == nil {
		t.Fatal("trial without an explicit Manager was accepted")
	}
	if _, err := checkExtensionArgs([]string{"drain", "--recording-writer", "candidate", "--id", "mail", "--manager", "m1"}); err == nil {
		t.Fatal("trial for a non-recording extension was accepted")
	}
}
