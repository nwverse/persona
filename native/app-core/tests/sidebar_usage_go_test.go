// Loaded into the real devices package by go test -overlay. This file does not add a server route or package.
package devices

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/assistant/navprefs"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNativeSidebarUsageReaders(t *testing.T) {
	var inputs struct {
		Navigation []struct{ Record navprefs.Record }
		Usage      []struct {
			Now      time.Time
			Accounts []proto.UsageAccount
		}
		Agents []struct{ Kind string }
	}
	raw, err := os.ReadFile(os.Getenv("PERSONA_PROJECTION_INPUTS"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &inputs); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Records []navprefs.Record
		Stale   [][]bool
		Policy  []bool
		Names   []string
	}
	for _, input := range inputs.Navigation {
		r := input.Record
		// A fresh GET can be empty; Check validates nonempty writes.
		if r.HasLegacyFields() || r.SidebarOmitted != nil || r.SidebarEnabled != nil {
			if err := r.Check(); err != nil {
				t.Fatal(err)
			}
		}
		var stored navprefs.Record
		stored.Apply(r)
		out.Records = append(out.Records, stored)
	}
	for i, input := range inputs.Usage {
		var stale []bool
		for _, account := range input.Accounts {
			stale = append(stale, usageAccountReading(account, input.Now).stale)
		}
		out.Stale = append(out.Stale, stale)
		if i == 0 {
			// Only the original fixture carries the manager's providers. Synthetic rows
			// deliberately vary the policy without changing provider identity.
			for _, account := range publicUsageAccounts(input.Accounts) {
				out.Policy = append(out.Policy, account.HideStaleWindows)
			}
		}
	}
	for _, a := range inputs.Agents {
		// Only a subset of the product catalog has a built-in driver descriptor.
		d, _ := agentdesc.DescriptorForFamily(a.Kind)
		out.Names = append(out.Names, d.Presentation.DisplayName)
	}
	data, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("PERSONA_PROJECTION_RESULTS"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
