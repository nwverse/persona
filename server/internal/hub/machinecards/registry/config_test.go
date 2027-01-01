package registry

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestNodePackagePullHandoff(test *testing.T) {
	for _, scenario := range []struct {
		input, field string
	}{
		{`{}`, ""},
		{`{"pull_url":" "}`, ""},
		{`{"pull_url":" https://mirror.example.com/dl "}`, `"https://mirror.example.com/dl"`},
		{`{"pull_url":"http://mirror.example.com/dl"}`, `""`},
		{`{"pull_url":"https://mirror.example.com/dl?query"}`, `""`},
		{`{"pull_url":"https://mirror.example.com/dl#fragment"}`, `""`},
	} {
		var settings NodePackagesConfig
		if err := json.Unmarshal([]byte(scenario.input), &settings); err != nil {
			test.Fatal(err)
		}
		payload, err := json.Marshal(devicewire.Config{NodePackagesPullURL: settings.DirectPullURL()})
		if err != nil {
			test.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			test.Fatal(err)
		}
		if got := string(fields["node_packages_pull_url"]); got != scenario.field || strings.Contains(string(payload), "?query") {
			test.Fatalf("pull field for %s = %q, want %q", scenario.input, got, scenario.field)
		}
	}
}
