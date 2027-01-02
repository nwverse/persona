package mailhost_test

import (
	"slices"
	"testing"

	sdk "github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/mailwire"
)

// db.SealedSettings lists mail.microsoft_client as a literal so internal/db does not import mailwire.
// Verify the key, shape (object, not list), and sealed field match mailwire and sdk.ClientSetting.
func TestMicrosoftClientSealedSettingMatchesDB(t *testing.T) {
	i := slices.IndexFunc(db.SealedSettings(), func(s db.SealedSetting) bool {
		return s.Key == mailwire.MicrosoftClientSetting
	})
	if i < 0 || db.SealedSettings()[i].List {
		t.Fatalf("%s is not an object in db.SealedSettings", mailwire.MicrosoftClientSetting)
	}
	wantFields := []string{mailwire.MicrosoftClientSealedField}
	if !slices.Equal(db.SealedSettings()[i].Fields, wantFields) {
		t.Fatalf("%s fields in db.SealedSettings = %v, want %v",
			mailwire.MicrosoftClientSetting, db.SealedSettings()[i].Fields, wantFields)
	}
	if sdk.MicrosoftClientSetting != mailwire.MicrosoftClientSetting ||
		sdk.MicrosoftClientSealedField != mailwire.MicrosoftClientSealedField {
		t.Fatalf("sdk/internal mailwire MicrosoftClient constants diverged")
	}
}
