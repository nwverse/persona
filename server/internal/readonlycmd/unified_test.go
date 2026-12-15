package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestUnifiedDispatch(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, ".claude", "worktrees", "demo", "src")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	for want, lines := range map[bool][]string{
		true: {"git status",
			"git diff -- source.go",
			"git -h",
			"git status -h",
			"git ls-remote origin",
			"git config --list",
			"git config --get user.name",
			"LC_ALL=C grep -n foo source.go | sed -n '1,10p'",
			"rg foo | awk '{print $1}'",
			"cat source.go",
			"find . -name '*.go'",
			"tree -L 2 .",
			"yq '.a' data.yaml",
			"jq '.items[] | .name' data.json",
			"which git",
			"type git",
			"command -V git",
			"docker logs --tail 5 app",
			"docker compose ps",
			"kubectl get pods -A",
			"lsof -nP -iTCP:80 -sTCP:LISTEN",
			"personad version",
			"personad node doctor",
			"gh api /repos/o/r/issues",
			"gh api -X GET repos/o/r",
			"gh api --method=HEAD https://api.github.com/repos/o/r",
		},
		false: {"git status --help",
			"git help checkout",
			"git -c core.pager=x --version",
			"git config --file ../outside --list",
			"git config --file .env --list",
			"git -C ~/.ssh status",
			"git -C ~/.persona log",
			"cat .env",
			"cat .claude/config",
			"cat ../other",
			"cat ../../other/file",
			"cat ~/.claude/credentials.json",
			"tool --help && rm -rf /",
			"sed -i s/a/b/ f",
			"sed -n '1w out' f",
			"sed -n '1e sh'",
			"awk 'BEGIN{system(1)}'",
			"awk '{print > out}'",
			"awk '{getline}'",
			"jq --rawfile k .env .",
			"jq env",
			"yq -i '.a=1' f",
			"yq 'load(x)'",
			"ps auxe",
			"docker rm app",
			"docker exec app id",
			"docker run app",
			"docker cp app x",
			"docker build .",
			"docker logs --follow app",
			"kubectl get pods,sec",
			"kubectl get secrets",
			"kubectl get pods --kubeconfig .kube/config",
			"lsof -r",
			"tree -R",
			"tree --output out",
			"git status | tool --help",
			"cat data | jq . other",
			"gh api /x --field a=b",
			"gh api /x --raw-field a=b",
			"gh api /x --method POST",
			"awk -f script",
			"sed -n 1r",
			"yq env",
			"docker logs -f app",
			"kubectl get secret -o yaml",
			"kubectl get pods,secrets",
			"kubectl get sec/a",
			"kubectl get --raw /api",
			"kubectl logs -f pod",
			"kubectl --kubeconfig ~/.kube/prod get pods",
			"tree -l",
			"tree -o out",
			"lsof -r",
			"personad node doctor --fix",
			"gh api /repos/o/r -f title=x",
			"gh api /x -F body=@file",
			"gh api /x --input data",
			"gh api -X DELETE /x",
			"gh api https://example.com/x",
		},
	} {
		for _, line := range lines {
			raw, _ := json.Marshal(map[string]string{"command": line})
			v := EvaluateForDispatch(raw, root, nil)
			if v.Allowed != want {
				t.Errorf("%s: %+v", line, v)
			}
		}
	}
}

func TestExternalScanBudget(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	for i := 0; i < 5001; i++ {
		if err := os.WriteFile(filepath.Join(other, strconv.Itoa(i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(map[string]string{"command": "rg needle '" + other + "'"})
	if !SafeForDispatch(raw, root) {
		t.Fatal("rejected ordinary external tree")
	}
	if err := os.WriteFile(filepath.Join(other, ".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if SafeForDispatch(raw, root) {
		t.Fatal("accepted tree with credentials")
	}
}

func TestWorktreeRootBoundary(t *testing.T) {
	parent := filepath.Join(t.TempDir(), ".claude", "worktrees")
	root := filepath.Join(parent, "one")
	other := filepath.Join(parent, "two")
	for _, dir := range []string{root, other} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, arg := range []string{root + "/source.go", other + "/source.go", root + "/.claude/config", root + "/.env"} {
		raw, _ := json.Marshal(map[string]string{"command": "cat '" + arg + "'"})
		want := arg == root+"/source.go"
		if SafeForDispatch(raw, root) != want || Safe(raw, root) != want {
			t.Errorf("boundary for %s", arg)
		}
	}
}
