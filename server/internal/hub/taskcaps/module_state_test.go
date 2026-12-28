package taskcaps

import "testing"

// A fictional feature declaration must pass through the same ModuleState gate as Health: the Hub's wiring calls
// Allowed without naming the feature, so a new family takes effect from its declaration alone.
func TestModuleStateAllowedGenericDeclaration(t *testing.T) {
	fictional := PhoneToolPolicy{Module: "fictional", SwitchCapability: "fictional_switch"}
	for _, tc := range []struct {
		name  string
		state ModuleState
		want  bool
	}{
		{"offline", ModuleState{Connected: false}, false},
		{"capability on", ModuleState{Connected: true, Capabilities: []string{"fictional_switch"}}, true},
		{"module flag on", ModuleState{Connected: true, ModuleFeatures: []string{"module.fictional"}}, true},
		{"off", ModuleState{Connected: true}, false},
		{"no gate declared", ModuleState{Connected: false}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := fictional
			if tc.name == "no gate declared" {
				policy = PhoneToolPolicy{SkipIPad: true}
			}
			if got := tc.state.Allowed(policy); got != tc.want {
				t.Fatalf("Allowed = %v, want %v", got, tc.want)
			}
		})
	}
}
