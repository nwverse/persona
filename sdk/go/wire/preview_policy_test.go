package wire

import "testing"

func TestConnectorWritePolicyPreview(t *testing.T) {
	for raw, valid := range map[string]bool{
		`{"action":"sample_change","dry_run_arg":"preview","internal_only":true}`:                                        true,
		`{"action":"sample_change","dry_run_arg":"preview","resource_arg":"book","ledger":"rulebook","reversible":true}`: true,
		`{"action":"sample_change","dry_run_arg":"preview"}`:                                                             false,
		`{"action":"sample_change","dry_run_arg":"*","internal_only":true}`:                                              false,
		`{"action":"sample_send","dry_run_arg":"preview","internal_only":true}`:                                          false,
		`{"action":"sample_change","internal_only":"true"}`:                                                              false,
		`{"action":"sample_change"}`:                                                                                     true,
	} {
		if err := ValidateJSON("ConnectorWritePolicy", []byte(raw)); (err == nil) != valid {
			t.Errorf("%s, valid=%t, error=%v", raw, valid, err)
		}
	}
}
