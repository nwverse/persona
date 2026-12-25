package node

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// Antigravity CLI (agy) settings in ~/.gemini/antigravity-cli/settings.json, and Oh My Pi (omp) settings in
// ~/.omp/agent/config.yml. Both follow ClaudeSetting's shape so AgentSettings in the web / app renders them.
// agy's modelProvider is not among them: the provider belongs to a launcher's channel (a managed launcher with a Gemini
// key runs on gemini) and is passed to each process it starts (agyLauncherProvider), never set machine-wide.

var agySettings = []ClaudeSetting{
	{Key: "model", Title: "默认模型", Detail: "没有指定模型时使用 Antigravity 自己的默认模型", Type: "string", Default: ""},
	{Key: "orchestrator.planner", Title: "Orchestrator Planner", Detail: "Model used for planning when an Orchestrator model is selected", Type: "string", Default: ""},
	{Key: "orchestrator.executor", Title: "Orchestrator Executor", Detail: "Model used for execution when an Orchestrator model is selected", Type: "string", Default: ""},
	{Key: "agentMode", Title: "执行模式", Detail: "改文件、跑命令时的默认模式；auto 自动放行安全操作，需要时仍会询问", Type: "enum", Options: []string{"default", "accept-edits", "auto", "plan"}, Default: "default"},
	{Key: "toolPermission", Title: "工具权限", Detail: "调用工具或跑命令前要不要问你；选 always-proceed 会自动放行所有权限检查（全部放行）", Type: "enum", Options: []string{"ask", "always-proceed"}, Default: "ask"},
	{Key: "showFeedbackSurvey", Title: "显示反馈问卷", Detail: "在终端里偶尔弹出反馈调查", Type: "bool", Default: true},
}

func (n *Node) agyDataRoot() string { return agyDataRootIn(n.home) }

// agyDataRootIn is the agy CLI data directory (its sign-in and conversations) for home: $ANTIGRAVITY_CLI_CONFIG_DIR,
// else ~/.gemini/antigravity-cli, as the companion resolves its own.
func agyDataRootIn(home string) string { return usagemeterlocal.AgyDataRoot(home) }

func (n *Node) agyDesktopDataRoot() string {
	if dir := os.Getenv("ANTIGRAVITY_APP_DATA_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(n.home, ".gemini", "antigravity")
}

func (n *Node) agyConfigPath() string {
	p := filepath.Join(n.agyDataRoot(), "settings.json")
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}

func (n *Node) getAgySettings() ([]ClaudeSetting, error) {
	raw, err := readSettingsFile(n.agyConfigPath())
	if err != nil {
		return nil, err
	}
	catalog, hasCatalog := n.agyRuntimeModels()
	out := make([]ClaudeSetting, len(agySettings))
	for i, s := range agySettings {
		if obj, leaf, nested := strings.Cut(s.Key, "."); nested {
			if m, ok := raw[obj].(map[string]any); ok {
				s.Value = m[leaf]
			}
		} else {
			s.Value = raw[s.Key]
		}
		isOrchRole := s.Key == "orchestrator.planner" || s.Key == "orchestrator.executor"
		if (s.Key == "model" || isOrchRole) && hasCatalog && len(catalog.Models) > 0 {
			s.Type = "enum"
			for _, model := range catalog.Models {
				if isOrchRole && panebind.AgyCatalogIsOrchestrator(model.ID, catalog.Models) {
					continue
				}
				s.Options = append(s.Options, cmp.Or(model.Name, model.ID))
			}
			if value, ok := s.Value.(string); ok && strings.TrimSpace(value) != "" && !slices.Contains(s.Options, value) {
				s.Options = append(s.Options, value)
			}
		}
		out[i] = s
	}
	return out, nil
}

func (n *Node) setAgySetting(key string, value any) error {
	if key == "agentMode" && value == "bypassPermissions" {
		value = "auto" // older clients used Persona's permission name in the native settings field
	}
	var def *ClaudeSetting
	for i := range agySettings {
		if agySettings[i].Key == key {
			def = &agySettings[i]
		}
	}
	if def == nil {
		return fmt.Errorf("setting %q is not editable from the app", key)
	}
	isOrchRole := key == "orchestrator.planner" || key == "orchestrator.executor"
	clearing := value == nil
	if isOrchRole {
		if s, ok := value.(string); ok {
			s = strings.TrimSpace(s)
			if s == "" {
				value = ""
				clearing = true
			} else {
				catalog, _ := n.agyRuntimeModels()
				if panebind.AgyCatalogIsOrchestrator(s, catalog.Models) {
					return fmt.Errorf("%s cannot be an Orchestrator model (%q)", key, s)
				}
				value = panebind.AgyResolveRoleName(s, catalog.Models)
			}
		}
	}
	if err := checkSettingValue(*def, value); err != nil {
		return err
	}
	if err := writeSetting(n.agyConfigPath(), key, value); err != nil {
		return err
	}
	if isOrchRole && clearing {
		return cleanupEmptySettingObject(n.agyConfigPath(), "orchestrator")
	}
	return nil
}

func cleanupEmptySettingObject(path, obj string) error {
	agentConfigMu.Lock()
	defer agentConfigMu.Unlock()
	raw, err := readSettingsFile(path)
	if err != nil {
		return err
	}
	m, ok := raw[obj].(map[string]any)
	if !ok || len(m) != 0 {
		return nil
	}
	delete(raw, obj)
	b, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	return writeConfigFile(path, append(b, '\n'), 0o644)
}

var ompSettings = []ClaudeSetting{
	{Key: "modelRoles.default", Title: "默认模型", Detail: "omp 默认使用的模型，如 google-antigravity/gemini-4-argon:high", Type: "string", Default: ""},
	{Key: "defaultThinkingLevel", Title: "思考强度", Detail: "默认思考等级；auto 由模型自己决定", Type: "enum", Options: []string{"auto", "off", "minimal", "low", "medium", "high", "xhigh", "max"}, Default: "auto"},
	{Key: "steeringMode", Title: "插话模式", Detail: "模型正在工作时发消息怎么排队", Type: "enum", Options: []string{"one-at-a-time", "immediate", "after-turn"}, Default: "one-at-a-time"},
	{Key: "hideThinkingBlock", Title: "隐藏思考过程", Detail: "在终端里折叠思考块（不影响模型思考）", Type: "bool", Default: false},
	{Key: "computer.enabled", Title: "操控电脑 (Computer Use)", Detail: "允许 omp 在 eval 中使用桌面自动化工具", Type: "bool", Default: true},
	{Key: "github.enabled", Title: "GitHub 工具", Detail: "启用内置 GitHub issue / PR / 代码工具", Type: "bool", Default: true},
	{Key: "astGrep.enabled", Title: "AST Grep 工具", Detail: "启用语法树结构搜索与重构工具", Type: "bool", Default: true},
	{Key: "autolearn.enabled", Title: "自动学习 (Autolearn)", Detail: "会话结束后自动提炼记忆", Type: "bool", Default: false},
}

func (n *Node) ompConfigPath() string {
	p := filepath.Join(n.home, ".omp", "agent", "config.yml")
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}

func (n *Node) getOmpSettings() ([]ClaudeSetting, error) {
	b, err := os.ReadFile(n.ompConfigPath())
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	vals := yamlSimpleParse(string(b))
	out := make([]ClaudeSetting, len(ompSettings))
	for i, s := range ompSettings {
		if v, ok := vals[s.Key]; ok {
			s.Value = v
		}
		out[i] = s
	}
	return out, nil
}

func (n *Node) setOmpSetting(key string, value any) error {
	var def *ClaudeSetting
	for i := range ompSettings {
		if ompSettings[i].Key == key {
			def = &ompSettings[i]
		}
	}
	if def == nil {
		return fmt.Errorf("setting %q is not editable from the app", key)
	}
	if err := checkSettingValue(*def, value); err != nil {
		return err
	}
	path := n.ompConfigPath()
	agentConfigMu.Lock()
	defer agentConfigMu.Unlock()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	text := yamlSimpleSet(string(b), key, value)
	return writeConfigFile(path, []byte(text), 0o600)
}

func yamlSimpleParse(text string) map[string]any {
	out := map[string]any{}
	var section string
	childIndent := 0 // the indent of the current section's keys: its first key's (2, 4, …)
	for _, line := range strings.Split(text, "\n") {
		indent, k, v, ok := agentutil.YAMLLine(line)
		if !ok {
			continue
		}
		if indent == 0 {
			section, childIndent = "", 0
			if v == "" {
				section = k
				continue
			}
			if v == "{}" {
				continue
			}
			if parsed, ok := agentutil.YAMLScalar(v); ok {
				out[k] = parsed
			}
			continue
		}
		if section == "" {
			continue
		}
		if childIndent == 0 {
			childIndent = indent
		}
		if indent == childIndent && v != "" {
			if parsed, ok := agentutil.YAMLScalar(v); ok {
				out[section+"."+k] = parsed
			}
		}
	}
	return out
}

func yamlSimpleSet(text, key string, value any) string {
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	joinLines := func(ls []string) string {
		return strings.Join(ls, eol) + eol
	}
	remove := value == nil || value == ""
	parent, child, nested := strings.Cut(key, ".")
	if !nested {
		for i, line := range lines {
			if indent, k, _, ok := agentutil.YAMLLine(line); ok && indent == 0 && k == key {
				if remove {
					lines = append(lines[:i], lines[i+1:]...)
				} else {
					lines[i] = key + ": " + agentutil.YAMLFormatScalar(value)
				}
				return joinLines(lines)
			}
		}
		if !remove {
			lines = append(lines, key+": "+agentutil.YAMLFormatScalar(value))
		}
		return joinLines(lines)
	}

	secIdx := -1
	secFlowEmpty := false
	for i, line := range lines {
		if indent, k, v, ok := agentutil.YAMLLine(line); ok && indent == 0 && k == parent && (v == "" || v == "{}") {
			secIdx = i
			secFlowEmpty = v == "{}"
			break
		}
	}
	if secIdx >= 0 {
		if secFlowEmpty {
			if remove {
				return joinLines(lines)
			}
			lines[secIdx] = parent + ":"
			next := append([]string{}, lines[:secIdx+1]...)
			next = append(next, "  "+child+": "+agentutil.YAMLFormatScalar(value))
			next = append(next, lines[secIdx+1:]...)
			return joinLines(next)
		}
		endIdx := len(lines)
		childIndent := 0 // the section's own indent, so a 4-space block stays 4-space
		for j := secIdx + 1; j < len(lines); j++ {
			indent, k, _, ok := agentutil.YAMLLine(lines[j])
			if !ok {
				continue
			}
			if indent == 0 {
				endIdx = j
				break
			}
			if childIndent == 0 {
				childIndent = indent
			}
			if indent == childIndent && k == child {
				if remove {
					lines = append(lines[:j], lines[j+1:]...)
				} else {
					lines[j] = strings.Repeat(" ", indent) + child + ": " + agentutil.YAMLFormatScalar(value)
				}
				return joinLines(lines)
			}
		}
		if childIndent == 0 {
			childIndent = 2
		}
		if !remove {
			next := append([]string{}, lines[:endIdx]...)
			next = append(next, strings.Repeat(" ", childIndent)+child+": "+agentutil.YAMLFormatScalar(value))
			next = append(next, lines[endIdx:]...)
			lines = next
		}
		return joinLines(lines)
	}
	if !remove {
		lines = append(lines, parent+":", "  "+child+": "+agentutil.YAMLFormatScalar(value))
	}
	return joinLines(lines)
}
