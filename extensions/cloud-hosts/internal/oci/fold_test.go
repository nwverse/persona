package oci

import (
	"strings"
	"testing"
)

// A one-line text field drops the line breaks of what is pasted into it (a browser) or makes them spaces (a phone).
func TestCredentialsFromOneLineFields(t *testing.T) {
	k1, _ := keys(t)
	config := "[DEFAULT]\nuser=" + user1 + "\nfingerprint=" + fp1 + "\ntenancy=" + tenancy1 + "\nregion=us-sanjose-1\nkey_file=<path to your private keyfile> # TODO\n"
	for name, sep := range map[string]string{"as it is": "\n", "windows": "\r\n", "joined": "", "spaces": " "} {
		for form, key := range map[string]string{"pkcs1": pemPKCS1(k1), "labelled": pemPKCS1(k1) + "OCI_API_KEY\n"} {
			fold := func(s string) string { return strings.ReplaceAll(s, "\n", sep) }
			ad, err := New(Config{ConfigFile: fold(config), PrivateKey: fold(key)})
			if err != nil {
				t.Errorf("%s, %s: %v", name, form, err)
				continue
			}
			p := ad.(*adapter).profiles
			if len(p) != 1 || p[0].tenancy != tenancy1 || p[0].region != "us-sanjose-1" || p[0].signer.keyID != tenancy1+"/"+user1+"/"+fp1 || !p[0].signer.key.Equal(k1) {
				t.Errorf("%s, %s: profile %+v", name, form, p)
			}
		}
	}
	// Several profiles on one line are not guessed apart.
	two := "[DEFAULT]user=a region=b [OTHER]user=c region=d"
	if unfoldConfig(two) != two {
		t.Error("two profiles were split")
	}
}
