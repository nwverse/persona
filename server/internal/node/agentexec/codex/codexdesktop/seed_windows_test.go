package codexdesktop

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit/codexdriver"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

func init() { codexdriver.RunDesktopSeedChild(ClientName) }
func TestWindowsCodexMetadataSession(t *testing.T) {
	cli, seen := codexdriver.WindowsDesktopSeedCLI(t, "codex")
	dir, home := t.TempDir(), t.TempDir()
	t.Setenv("Codex_Home", `C:\old-profile`)
	title := `Fix "CSV" & export 中文`
	thread, err := StartChat(context.Background(), cli, home, dir, title)
	if err != nil || thread != codexdriver.DesktopSeedThread {
		t.Fatalf("seed = %s, %v", thread, err)
	}
	record := codexdriver.ReadWindowsDesktopSeed(t, seen)
	if !reflect.DeepEqual(record.Args, []string{"app-server"}) || record.Env["CODEX_HOME"] != home || !strings.EqualFold(record.Cwd, dir) {
		t.Fatalf("server environment or arguments changed: %+v", record)
	}
	var methods []string
	for _, call := range record.Calls {
		method := call["method"].(string)
		methods = append(methods, method)
		params, _ := call["params"].(map[string]any)
		switch method {
		case "initialize":
			if params["clientInfo"].(map[string]any)["name"] != ClientName {
				t.Fatal("seed did not identify the desktop client")
			}
			if capabilities, _ := params["capabilities"].(map[string]any); capabilities["experimentalApi"] != true {
				t.Fatal("native project APIs require the experimental capability")
			}
		case "thread/start":
			if params["cwd"] != dir || params["projectId"] != "project-test" {
				t.Fatalf("new chat is not in the picked native project: %v", params)
			}
		case "thread/name/set":
			if params["name"] != title || params["threadId"] != codexdriver.DesktopSeedThread {
				t.Fatalf("name params = %v", params)
			}
		}
	}
	if !reflect.DeepEqual(methods, []string{"initialize", "initialized", "project/list", "thread/start", "thread/name/set"}) {
		t.Fatalf("unexpected metadata requests: %v", methods)
	}
}

func TestWindowsCodexMetadataUsesExactSelectedProject(t *testing.T) {
	for _, chosen := range []string{"project-chosen", "project-missing"} {
		t.Run(chosen, func(t *testing.T) {
			cli, seen := codexdriver.WindowsDesktopSeedCLI(t, "codex")
			thread, err := startProjectChat(context.Background(), cli, t.TempDir(), t.TempDir(), "title", chosen)
			record := codexdriver.ReadWindowsDesktopSeed(t, seen)
			if chosen == "project-missing" {
				if err == nil || thread != "" {
					t.Fatalf("missing project accepted: %s, %v", thread, err)
				}
				for _, call := range record.Calls {
					if call["method"] == "thread/start" {
						t.Fatal("created a thread before rejecting the selected project")
					}
				}
				return
			}
			if err != nil || thread != codexdriver.DesktopSeedThread {
				t.Fatalf("explicit project creation: %s, %v", thread, err)
			}
			for _, call := range record.Calls {
				if call["method"] == "thread/start" && call["params"].(map[string]any)["projectId"] != chosen {
					t.Fatal("a different project with the same root replaced the explicit selection")
				}
			}
		})
	}
}

func TestWindowsCodexCreationResponseLossIsUncertain(t *testing.T) {
	cli, _ := codexdriver.WindowsDesktopSeedCLI(t, "codex-lost")
	thread, err := StartChat(context.Background(), cli, t.TempDir(), t.TempDir(), "title")
	if thread != "" || !sessionexec.MaybeDelivered(err) {
		t.Fatalf("lost creation response allowed an automatic retry: %s, %v", thread, err)
	}
}

// The native Windows child exercises the same real stdio client as the Unix shell fixture, including pagination.
func TestWindowsReadCodexAppModelsAsksTheAppsCodex(t *testing.T) {
	cli, seen := codexdriver.WindowsDesktopSeedCLI(t, "codex-models")
	find := func() (string, error) { return cli, nil }
	home := t.TempDir()
	t.Setenv("Codex_Home", `C:\old-profile`)
	models, err := ReadAppModels(context.Background(), home, find)
	if err != nil {
		t.Fatal(err)
	}
	if m := models["gpt-x"]; !reflect.DeepEqual(m.Levels, []string{"low", "ultra"}) || m.Def != "low" {
		t.Fatalf("hidden model's efforts = %+v", models)
	}
	if m, found := models["gpt-plain"]; !found || len(m.Levels) != 0 || m.Def != "" || len(models) != 2 {
		t.Fatalf("the second model page was not read: %+v", models)
	}
	record := codexdriver.ReadWindowsDesktopSeed(t, seen)
	if !reflect.DeepEqual(record.Args, []string{"app-server"}) || record.Env["CODEX_HOME"] != home || !strings.EqualFold(record.Cwd, os.TempDir()) {
		t.Fatalf("model client environment or arguments changed: %+v", record)
	}
	var methods []string
	pages := 0
	for _, call := range record.Calls {
		method := call["method"].(string)
		methods = append(methods, method)
		params, _ := call["params"].(map[string]any)
		switch method {
		case "initialize":
			client, _ := params["clientInfo"].(map[string]any)
			capabilities, _ := params["capabilities"].(map[string]any)
			if client["name"] != ClientName || capabilities["experimentalApi"] != true {
				t.Fatalf("model client initialization changed: %v", params)
			}
		case "model/list":
			want := map[string]any{"includeHidden": true}
			if pages > 0 {
				want["cursor"] = "models-next"
			}
			if !reflect.DeepEqual(params, want) {
				t.Fatalf("model page %d params = %v, want %v", pages, params, want)
			}
			pages++
		}
	}
	if !reflect.DeepEqual(methods, []string{"initialize", "initialized", "model/list", "model/list"}) {
		t.Fatalf("unexpected model requests: %v", methods)
	}
}

func TestWindowsSeedRejectsUnsupportedEffortBeforeStart(t *testing.T) {
	cli, seen := codexdriver.WindowsDesktopSeedCLI(t, "codex-models")
	for _, model := range []string{"gpt-x", "gpt-plain", "missing"} {
		thread, err := seedWithSettings(t.Context(), cli, t.TempDir(), t.TempDir(), "test", "", model, "high")
		if err == nil || thread != "" {
			t.Fatalf("%s: created %q with unsupported effort: %v", model, thread, err)
		}
		var pages int
		for _, call := range codexdriver.ReadWindowsDesktopSeed(t, seen).Calls {
			switch call["method"] {
			case "model/list":
				pages++
			case "thread/start", "thread/settings/update", "thread/queue/add":
				t.Fatalf("%s: unexpected %v", model, call)
			}
		}
		if pages != 2 {
			t.Fatalf("%s: read %d model pages", model, pages)
		}
	}
}
