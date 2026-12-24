package models

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Launchers that are the computer's own CLI (#4406). Names here are made up: nothing decides by a name, so every rule
// runs under two unrelated ones.
var localNames = []string{"mycc", "alt-wrapper"}

// localFixture is the assistant's computer whose shell has a function of each name in localNames and a runtime's
// launcher of its own.
func localFixture(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.sessions["mac"] = nil
	f.catalogNodes = true
	var list []proto.Launcher
	for _, name := range localNames {
		list = append(list, proto.Launcher{Name: name, Agent: "claude"})
	}
	list = append(list, proto.Launcher{Name: "runtime-one", Source: "dsh"})
	f.zshrc = map[string][]proto.Launcher{"server": list, "mac": list}
	return newTestService(t, f), f
}

func savedLauncherView(t *testing.T, s *Component, method, path, body string) LauncherView {
	t.Helper()
	r := request(s, method, path, body)
	if r.Code != http.StatusOK {
		t.Fatalf("%s %s %s: %d %s", method, path, body, r.Code, r.Body)
	}
	var out struct {
		Launcher LauncherView `json:"launcher"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Launcher
}

func TestLocalLauncherSaveRules(t *testing.T) {
	for _, name := range localNames {
		t.Run(name, func(t *testing.T) {
			s, _ := localFixture(t)
			refused := func(method, path, body string, code int) {
				t.Helper()
				if r := request(s, method, path, body); r.Code != code {
					t.Fatalf("%s %s: %d, want %d: %s", method, body, r.Code, code, r.Body)
				}
			}
			base := `"name":"` + name + `","local":true,"program":"` + name + `"`
			scoped := base + `,"share":"selected","scope_machines":["server"]`
			refused("POST", "/api/v1/launchers", `{`+base+`}`, 400) // the computers are not named
			refused("POST", "/api/v1/launchers", `{`+base+`,"scope_machines":["server"]}`, 400)
			refused("POST", "/api/v1/launchers", `{`+base+`,"share":"selected"}`, 400)
			refused("POST", "/api/v1/launchers", `{`+scoped+`,"own_service":"skip"}`, 400)
			for _, extra := range []string{`"base_url":"https://gw.example.com"`, `"api_key":"sk-test-000000000"`,
				`"api_key_reference":"ref"`, `"machine_keys":{"server":"sk-test-000000000"}`, `"machine_key_references":{"server":"ref"}`,
				`"headers":"X-A: b"`, `"auth":"bearer"`, `"proxy":"http://proxy.example.com"`, `"no_proxy":"example.com"`,
				`"remote_base_url":"https://gw.example.com"`, `"machine_base_urls":{"server":"https://gw.example.com"}`,
				`"via_machine":"server"`, `"preset":"example"`, `"kind":"api"`, `"agent":"codex"`, `"api":"responses"`,
				`"args":["run"]`, `"env":"NOT A LINE"`} {
				refused("POST", "/api/v1/launchers", `{`+scoped+`,`+extra+`}`, 400)
			}
			for _, program := range []string{"bin/tool", "./tool", "tool\\nrm", "a\\u0000b"} {
				refused("POST", "/api/v1/launchers", `{"name":"`+name+`","local":true,"share":"all","program":"`+program+`"}`, 400)
			}
			// A gateway launcher cannot take the shell launcher's name, and names no program.
			gateway := `"base_url":"https://gw.example.com","model":"m1","api_key":"sk-test-000000000"`
			refused("POST", "/api/v1/launchers", `{"name":"`+name+`",`+gateway+`}`, 409)
			refused("POST", "/api/v1/launchers", `{"name":"plain",`+gateway+`,"program":"tool"}`, 400)
			refused("POST", "/api/v1/launchers", `{"name":"runtime-one","local":true,"share":"all"}`, 409)

			v := savedLauncherView(t, s, "POST", "/api/v1/launchers", `{`+scoped+`,"args":["--verbose"],"env":"A=1"}`)
			if !v.Local || v.Program != name || v.OwnService != proto.OwnServiceUse || v.BaseURL != "" || v.Model != "" || v.Pi {
				t.Fatalf("view: %+v", v)
			}
			refused("POST", "/api/v1/launchers", `{`+scoped+`}`, 409) // registered already

			// An app from before the fields edits it with what it sends for every launcher: they stay.
			path := "/api/v1/launchers/" + name
			old := `{"kind":"launcher","api":"messages","auth":"api_key","base_url":"","model":"m2","small_model":"","args":["--verbose"]}`
			v = savedLauncherView(t, s, "PUT", path, old)
			if !v.Local || v.Program != name || v.Model != "m2" || v.Auth != "" || !v.HasEnv || v.Share != ShareSelected {
				t.Fatalf("after an old app's edit: %+v", v)
			}
			refused("PUT", path, `{"local":false,`+gateway+`}`, 400)
			refused("PUT", path, `{"own_service":"skip"}`, 400)
			refused("PUT", path, `{`+gateway+`}`, 400)
			v = savedLauncherView(t, s, "PUT", path, `{"program":"~/bin/other","model":""}`)
			if v.Program != "~/bin/other" || !v.Local {
				t.Fatalf("new program: %+v", v)
			}
			stored := s.StoredLaunchers(t.Context())
			if i := slices.IndexFunc(stored, func(l StoredLauncher) bool { return l.Name == name }); i < 0 || !stored[i].Local || stored[i].BaseURL != "" {
				t.Fatalf("stored: %+v", stored)
			}

			savedLauncherView(t, s, "POST", "/api/v1/launchers", `{"name":"plain",`+gateway+`}`)
			refused("PUT", "/api/v1/launchers/plain", `{"local":true}`, 400)
		})
	}
}

// A channel is a gateway: a local launcher is never folded into one, which would drop that it is one.
func TestLocalLauncherIsNotFoldedIntoAChannel(t *testing.T) {
	c := &StoredChannel{}
	l := StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "mycc", Local: true}}
	if err := c.foldLauncher(l, proto.ChannelReplaceSlot{}, nil, nil); err == nil || !strings.Contains(err.Error(), "mycc") {
		t.Fatalf("folded: %v", err)
	}
}

func TestValidProgram(t *testing.T) {
	for program, want := range map[string]bool{"": true, "claude": true, "my-cc": true, "/opt/tools/cc": true, "~/bin/cc": true,
		`C:\Tools\cc.exe`: true, "../cc": false, "bin/cc": false, `bin\cc`: false, "a\nb": false, "a\x00b": false} {
		if validProgram(program) != want {
			t.Errorf("validProgram(%q) = %v", program, !want)
		}
	}
}
