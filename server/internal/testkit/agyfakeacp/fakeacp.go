// Package fakeacp is the deterministic agy ACP/cold CLI subprocess used by model-run tests.
//
//persona:layer testkit
package agyfakeacp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agytest"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
)

type TraceEvent struct {
	Mode              string   `json:"mode"`
	PID               int      `json:"pid"`
	Method            string   `json:"method"`
	Args              []string `json:"args,omitempty"`
	Home              string   `json:"home,omitempty"`
	GeminiDir         string   `json:"gemini_dir,omitempty"`
	Cwd               string   `json:"cwd,omitempty"`
	DisableAutoUpdate string   `json:"disable_auto_update,omitempty"`
	ConfigDirEnv      string   `json:"config_dir_env,omitempty"`
	Profile           string   `json:"profile,omitempty"`
	AgentMD           string   `json:"agent_md,omitempty"`
	SettingsJSON      string   `json:"settings_json,omitempty"`
	HasAgentsMD       bool     `json:"has_agents_md,omitempty"`
	SystemAppend      string   `json:"system_append,omitempty"`
	HasMeta           bool     `json:"has_meta,omitempty"`
	MCPServersCount   int      `json:"mcp_servers_count,omitempty"`
	SessionID         string   `json:"session_id,omitempty"`
	Model             string   `json:"model,omitempty"`
	Effort            string   `json:"effort,omitempty"`
	Prompt            string   `json:"prompt,omitempty"`
	AuthMethod        string   `json:"auth_method,omitempty"`
	ClientReply       string   `json:"client_reply,omitempty"`
	GeminiKey         string   `json:"gemini_key,omitempty"`
	GeminiBaseURL     string   `json:"gemini_base_url,omitempty"`
}

func AppendTrace(path string, ev TraceEvent) {
	if path == "" {
		return
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(b, '\n'))
	_ = f.Close()
}

func Run(args []string) int {
	// Strip Go test flags before "--".
	if idx := slices.Index(args, "--"); idx >= 0 {
		args = args[idx+1:]
	}
	tracePath := os.Getenv("FAKE_ACP_TRACE")
	pid := os.Getpid()
	cwd, _ := os.Getwd()
	home := os.Getenv("HOME")

	// The folder agy keeps its files in: --gemini_dir (top level) or --gemini-dir (acp), else HOME/.gemini. An agy
	// older than the flag (FAKE_AGY_NO_GEMINI_DIR=1) leaves it out of `acp --help` and refuses it, as agy's parser does.
	legacy, geminiDir := os.Getenv("FAKE_AGY_NO_GEMINI_DIR") == "1", filepath.Join(home, ".gemini")
	if len(args) >= 2 && args[0] == "acp" && args[1] == "--help" {
		fmt.Fprintln(os.Stdout, map[bool]string{false: "  --gemini-dir  Path", true: "  --agent  Agent"}[legacy])
		return 0
	}
	for i, a := range args {
		if (a == agygeminidir.TopFlag || a == agygeminidir.ACPFlag) && i+1 < len(args) && legacy {
			fmt.Fprintln(os.Stderr, "flags provided but not defined: -gemini_dir")
			return 2
		} else if (a == agygeminidir.TopFlag || a == agygeminidir.ACPFlag) && i+1 < len(args) {
			geminiDir = args[i+1]
		}
	}

	// Cold CLI path when not invoked with `acp` subcommand.
	if len(args) == 0 || args[0] != "acp" {
		inBytes, _ := io.ReadAll(os.Stdin)
		var userMsg struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		_ = json.Unmarshal(bytesTrimSpace(inBytes), &userMsg)
		model := ""
		effort := ""
		for i := 0; i < len(args); i++ {
			if args[i] == "--model" && i+1 < len(args) {
				model = args[i+1]
			}
			if args[i] == "--effort" && i+1 < len(args) {
				effort = args[i+1]
			}
		}
		AppendTrace(tracePath, TraceEvent{
			Mode:      "cold",
			PID:       pid,
			Method:    "cold_run",
			Args:      args,
			Home:      home,
			GeminiDir: geminiDir,
			Cwd:       cwd,
			Model:     model,
			Effort:    effort,
			Prompt:    userMsg.Message.Content,
		})
		if model != "" && effort != "" && strings.HasSuffix(model, "-low") && effort != "low" {
			fmt.Fprintf(os.Stdout, `{"status":"ERROR","error":"--model %s conflicts with --effort=%s"}`+"\n", model, effort)
			return 1
		}
		if model == "" {
			model = "gemini-3.8-flash-low"
		}
		coldResp := "cold:" + userMsg.Message.Content
		if userMsg.Message.Content == "TRIGGER_EMPTY_BOTH" {
			coldResp = ""
		}
		respObj := map[string]any{
			"event": "result",
			"result": map[string]any{
				"conversation_id": "cold-1",
				"status":          "SUCCESS",
				"response":        coldResp,
				"num_turns":       1,
				"usage": map[string]any{
					"input_tokens":      11,
					"output_tokens":     7,
					"cache_read_tokens": 3,
				},
			},
		}
		fmt.Fprintf(os.Stdout, `{"event":"init","conversation_id":"cold-1","init":{"model":%q}}`+"\n", model)
		b, _ := json.Marshal(respObj)
		fmt.Fprintln(os.Stdout, string(b))
		return 0
	}

	// ACP server mode.
	agentMDBytes, _ := os.ReadFile(filepath.Join(cwd, ".agents", "agents", modelpool.AgyModelRunAgentName, "agent.md"))
	settingsBytes, _ := os.ReadFile(filepath.Join(geminiDir, "antigravity-cli", "settings.json"))
	_, agentsMDErr := os.Stat(filepath.Join(cwd, "AGENTS.md"))
	AppendTrace(tracePath, TraceEvent{
		Mode:              "acp",
		PID:               pid,
		Method:            "startup",
		Args:              args,
		Home:              home,
		GeminiDir:         geminiDir,
		Cwd:               cwd,
		DisableAutoUpdate: os.Getenv("AGY_CLI_DISABLE_AUTO_UPDATE"),
		ConfigDirEnv:      os.Getenv("ANTIGRAVITY_CLI_CONFIG_DIR"),
		Profile:           os.Getenv("PERSONA_AGY_PROFILE"),
		AgentMD:           string(agentMDBytes),
		SettingsJSON:      string(settingsBytes),
		HasAgentsMD:       agentsMDErr == nil,
		GeminiKey:         os.Getenv("GEMINI_API_KEY"),
		GeminiBaseURL:     os.Getenv("GOOGLE_GEMINI_BASE_URL"),
	})

	mode := os.Getenv("FAKE_ACP_MODE")
	onceFile := os.Getenv("FAKE_ACP_ONCE_FILE")
	dynCmds := strings.Split(os.Getenv("FAKE_ACP_DYNAMIC_CMDS"), ",")
	gateAddr := os.Getenv("FAKE_ACP_GATE_ADDR")
	gateToken := os.Getenv("FAKE_ACP_GATE_TOKEN")

	claimOnce := func() bool {
		if onceFile == "" {
			return false
		}
		f, err := os.OpenFile(onceFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return false
		}
		_ = f.Close()
		return true
	}

	if mode == "init_unknown_subcommand" {
		fmt.Fprintln(os.Stderr, `unknown command "acp" for "agy"`)
		return 2
	}
	if mode == "init_transient_crash_once" && claimOnce() {
		fmt.Fprintln(os.Stderr, "temporary startup I/O error")
		return 1
	}

	var writeMu sync.Mutex
	send := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		writeMu.Unlock()
	}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)

	sessionSeq := 0
	sessionSystems := map[string]string{}
	sessionModels := map[string]string{}
	sessionEfforts := map[string]string{}
	pendingServerReply := map[string]chan string{}
	var replyMu sync.Mutex

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}

		// Reply from client to a server->client request (permission/elicitation).
		if req.Method == "" && len(req.ID) > 0 {
			switch string(req.ID) {
			case `"perm-1"`:
				AppendTrace(tracePath, TraceEvent{Mode: "acp", PID: pid, Method: "permission_reply", ClientReply: line})
			case `"elicit-1"`:
				AppendTrace(tracePath, TraceEvent{Mode: "acp", PID: pid, Method: "elicitation_reply", ClientReply: line})
			}
			replyMu.Lock()
			ch := pendingServerReply[string(req.ID)]
			delete(pendingServerReply, string(req.ID))
			replyMu.Unlock()
			if ch != nil {
				ch <- line
			}
			continue
		}

		switch req.Method {
		case "initialize":
			AppendTrace(tracePath, TraceEvent{Mode: "acp", PID: pid, Method: "initialize"})
			if mode == "init_method_not_found" {
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error":   map[string]any{"code": -32601, "message": "Method not found: initialize"},
				})
				continue
			}
			if mode == "init_auth_once" && claimOnce() {
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error":   map[string]any{"code": -32000, "message": "Authentication required"},
				})
				continue
			}
			appendCap := mode != "no_cap"
			version := 1
			if mode == "wrong_protocol" {
				version = 2
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": version,
					"agentInfo":       map[string]any{"name": "fake-agy", "version": "1.5.18-fake"},
					"authMethods":     []map[string]any{{"id": "gemini-api-key"}},
					"agentCapabilities": map[string]any{
						"_meta": map[string]any{
							"antigravity": map[string]any{
								"systemPrompt": map[string]any{
									"append": appendCap,
								},
							},
						},
					},
				},
			})

		case "authenticate":
			var p struct {
				MethodID string `json:"methodId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			AppendTrace(tracePath, TraceEvent{Mode: "acp", PID: pid, Method: "authenticate", AuthMethod: p.MethodID})
			send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})

		case "session/new":
			var p struct {
				Cwd        string            `json:"cwd"`
				MCPServers []json.RawMessage `json:"mcpServers"`
				Meta       *struct {
					Antigravity *struct {
						SystemPrompt *struct {
							Append string `json:"append"`
						} `json:"systemPrompt"`
					} `json:"antigravity"`
				} `json:"_meta"`
			}
			_ = json.Unmarshal(req.Params, &p)
			sessionSeq++
			sid := fmt.Sprintf("sid-%d-%d", pid, sessionSeq)
			sysText := ""
			if p.Meta != nil && p.Meta.Antigravity != nil && p.Meta.Antigravity.SystemPrompt != nil {
				sysText = p.Meta.Antigravity.SystemPrompt.Append
			}
			sessionSystems[sid] = sysText
			newConfigOpts := []map[string]any{}
			switch mode {
			case "no_thought_level":
				sessionModels[sid] = "gemini-2.5-flash"
				newConfigOpts = []map[string]any{
					{"id": "model", "category": "model", "currentValue": sessionModels[sid]},
				}
			case "thought_options_no_low":
				sessionModels[sid] = "gemini-4-pro"
				newConfigOpts = []map[string]any{
					{"id": "model", "category": "model", "currentValue": sessionModels[sid]},
					{"id": "thought_level", "category": "thought_level", "currentValue": "medium", "options": []map[string]any{
						{"value": "medium", "name": "Medium"},
						{"value": "high", "name": "High"},
					}},
				}
			case "thought_medium_default":
				sessionModels[sid] = "gemini-4-hydrogen-medium"
				newConfigOpts = []map[string]any{
					{"id": "model", "category": "model", "currentValue": "gemini-4-hydrogen"},
					{"id": "thought_level", "category": "thought_level", "currentValue": "medium", "options": []map[string]any{
						{"value": "low", "name": "Low"},
						{"value": "medium", "name": "Medium"},
						{"value": "high", "name": "High"},
					}},
				}
			case "orchestrator_default":
				sessionModels[sid] = "gemini-pro-orchestrator-neon"
				newConfigOpts = []map[string]any{
					{"id": "model", "category": "model", "currentValue": sessionModels[sid]},
					{"id": "thought_level", "category": "thought_level", "currentValue": "medium"},
				}
			case "reject_thought_level":
				sessionModels[sid] = "gemini-4-custom"
				newConfigOpts = []map[string]any{
					{"id": "model", "category": "model", "currentValue": sessionModels[sid]},
					{"id": "thought_level", "category": "thought_level", "currentValue": "medium"},
				}
			default:
				sessionModels[sid] = "gemini-3.8-flash-low"
				newConfigOpts = []map[string]any{
					{"id": "model", "category": "model", "currentValue": sessionModels[sid]},
					{"id": "thought_level", "category": "thought_level", "currentValue": "low"},
				}
			}

			// Simulate per-session files on disk inside the isolated folder to verify Guardrail ③ cleanup.
			isoData := filepath.Join(geminiDir, "antigravity-cli")
			_ = os.MkdirAll(filepath.Join(isoData, "brain", sid), 0o700)
			_ = os.WriteFile(filepath.Join(isoData, "brain", sid, "scratch.txt"), []byte("ephemeral"), 0o600)
			_ = os.MkdirAll(filepath.Join(isoData, "conversations"), 0o700)
			_ = os.WriteFile(filepath.Join(isoData, "conversations", sid+".db"), []byte("sqlite"), 0o600)
			_ = os.WriteFile(filepath.Join(isoData, "conversations", sid+".db-wal"), []byte("wal"), 0o600)
			_ = os.MkdirAll(filepath.Join(isoData, "annotations"), 0o700)
			_ = os.WriteFile(filepath.Join(isoData, "annotations", sid+".pbtxt"), []byte("ann"), 0o600)

			AppendTrace(tracePath, TraceEvent{
				Mode:            "acp",
				PID:             pid,
				Method:          "session/new",
				SessionID:       sid,
				SystemAppend:    sysText,
				HasMeta:         p.Meta != nil,
				MCPServersCount: len(p.MCPServers),
			})

			// Emit available_commands_update before returning session/new result.
			var cmds []map[string]any
			for _, c := range dynCmds {
				if c = strings.TrimSpace(c); c != "" {
					cmds = append(cmds, map[string]any{"name": c})
				}
			}
			if len(cmds) > 0 {
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sid,
						"update": map[string]any{
							"sessionUpdate":     "available_commands_update",
							"availableCommands": cmds,
						},
					},
				})
			}

			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"sessionId":     sid,
					"models":        map[string]any{"currentModelId": sessionModels[sid]},
					"configOptions": newConfigOpts,
				},
			})
			if mode == "block_stdin_after_session_new" {
				if gateAddr != "" {
					if conn, err := agytest.DialFakeAgyGate(gateAddr, gateToken); err == nil {
						_ = conn.Close()
					}
				}
				// Stop reading stdin until the node ends this process, so a large subsequent write fills the OS pipe
				// buffer. Wait for its termination signal, not in select {}: with every goroutine parked and no timer
				// or network waiter, Go on Linux ends such a process as a deadlock, a dead worker instead of a stalled
				// one (#17725). A goroutine waiting for a signal never counts as one.
				stop := make(chan os.Signal, 1)
				signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
				<-stop
				return 0
			}

		case "session/set_model":
			var p struct {
				SessionID string `json:"sessionId"`
				ModelID   string `json:"modelId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			sessionModels[p.SessionID] = p.ModelID
			AppendTrace(tracePath, TraceEvent{Mode: "acp", PID: pid, Method: "session/set_model", SessionID: p.SessionID, Model: p.ModelID})
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"configOptions": []map[string]any{
						{"id": "model", "category": "model", "currentValue": p.ModelID},
					},
				},
			})

		case "session/set_config_option":
			var p struct {
				SessionID string `json:"sessionId"`
				ConfigID  string `json:"configId"`
				Value     string `json:"value"`
			}
			_ = json.Unmarshal(req.Params, &p)
			AppendTrace(tracePath, TraceEvent{Mode: "acp", PID: pid, Method: "session/set_config_option", SessionID: p.SessionID, Effort: p.Value})
			if mode == "reject_thought_level" {
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error":   map[string]any{"code": -32602, "message": "thought_level '" + p.Value + "' is not supported for this model"},
				})
				continue
			}
			sessionEfforts[p.SessionID] = p.Value
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"configOptions": []map[string]any{
						{"id": "model", "category": "model", "currentValue": sessionModels[p.SessionID]},
						{"id": "thought_level", "category": "thought_level", "currentValue": p.Value},
					},
				},
			})

		case "session/prompt":
			var p struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(req.Params, &p)
			promptText := ""
			if len(p.Prompt) > 0 {
				promptText = p.Prompt[0].Text
			}
			AppendTrace(tracePath, TraceEvent{
				Mode:      "acp",
				PID:       pid,
				Method:    "session/prompt",
				SessionID: p.SessionID,
				Prompt:    promptText,
				Model:     sessionModels[p.SessionID],
				Effort:    sessionEfforts[p.SessionID],
			})

			switch {
			case strings.HasPrefix(promptText, "STOP_REASON:"):
				reason := strings.TrimPrefix(promptText, "STOP_REASON:")
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "partial:" + reason},
						},
					},
				})
				res := map[string]any{
					"usage": map[string]any{
						"inputTokens":      42,
						"outputTokens":     18,
						"cachedReadTokens": 10,
					},
				}
				if reason != "OMITTED" {
					res["stopReason"] = reason
				}
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  res,
				})
				continue

			case promptText == "TRIGGER_AUTH_ERR":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error":   map[string]any{"code": -32000, "message": "Authentication required"},
				})
				continue

			case promptText == "TRIGGER_CRASH":
				return 1

			case promptText == "TRIGGER_QUOTA_LINE":
				// agy streams an account error as one line and ends the turn normally (#17860).
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 118h."},
						},
					},
				})
				send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"stopReason": "end_turn"}})
				continue

			case strings.HasPrefix(promptText, "TRIGGER_CLI_ERROR:"):
				errLine := strings.TrimPrefix(promptText, "TRIGGER_CLI_ERROR:")
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": errLine},
						},
					},
				})
				send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"stopReason": "end_turn"}})
				continue

			case promptText == "TRIGGER_EMPTY_ZERO_USAGE" || promptText == "TRIGGER_EMPTY_BOTH":
				send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"stopReason": "end_turn"}})
				continue

			case promptText == "TRIGGER_EMPTY_WITH_USAGE":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"stopReason": "end_turn",
						"usage":      map[string]any{"inputTokens": 30, "outputTokens": 5},
					},
				})
				continue

			case promptText == "TRIGGER_EMPTY_MAX_TOKENS_WITH_USAGE":
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"stopReason": "max_tokens",
						"usage":      map[string]any{"inputTokens": 30, "outputTokens": 256},
					},
				})
				continue

			case promptText == "TRIGGER_PERMISSION":
				srvID := `"perm-1"`
				ch := make(chan string, 1)
				replyMu.Lock()
				pendingServerReply[srvID] = ch
				replyMu.Unlock()
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      "perm-1",
					"method":  "session/request_permission",
					"params":  map[string]any{"sessionId": p.SessionID},
				})
				// Wait in goroutine so scanner keeps reading the client's cancellation reply.
				go func(rid json.RawMessage) {
					<-ch
					send(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"stopReason": "end_turn"}})
				}(req.ID)
				continue

			case promptText == "TRIGGER_ELICITATION":
				srvID := `"elicit-1"`
				ch := make(chan string, 1)
				replyMu.Lock()
				pendingServerReply[srvID] = ch
				replyMu.Unlock()
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      "elicit-1",
					"method":  "elicitation/create",
					"params":  map[string]any{"sessionId": p.SessionID},
				})
				go func(rid json.RawMessage) {
					<-ch
					send(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"stopReason": "end_turn"}})
				}(req.ID)
				continue

			case promptText == "TRIGGER_TOOL_CALL":
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"name":          "run_command",
							"_meta":         map[string]any{"toolName": "run_command"},
						},
					},
				})
				send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"stopReason": "end_turn"}})
				continue

			case promptText == "TRIGGER_MANAGE_TASK":
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"_meta":         map[string]any{"toolName": "manage_task"},
						},
					},
				})

			case strings.HasPrefix(promptText, "BLOCK_GATE") && gateAddr != "":
				// Handle asynchronously so session/cancel notification can still be read on stdin.
				go func(rid json.RawMessage, sid, pt string) {
					conn, err := agytest.DialFakeAgyGate(gateAddr, gateToken)
					if err == nil {
						var b [1]byte
						_, _ = conn.Read(b[:])
						_ = conn.Close()
					}
					send(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "warm-gated:" + pt},
							},
						},
					})
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      rid,
						"result": map[string]any{
							"stopReason": "end_turn",
							"usage": map[string]any{
								"inputTokens":       20,
								"outputTokens":      10,
								"cachedReadTokens":  5,
								"cachedWriteTokens": 2,
							},
						},
					})
				}(req.ID, p.SessionID, promptText)
				continue
			}

			// Emit ignored thought chunk followed by split message chunks.
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_thought_chunk",
						"content":       map[string]any{"type": "text", "text": "SECRET_THOUGHT_MUST_NOT_LEAK"},
					},
				},
			})
			replyText := fmt.Sprintf("warm(sys=%s):%s", sessionSystems[p.SessionID], promptText)
			mid := len(replyText) / 2
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": replyText[:mid]},
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": replyText[mid:] + "\n"},
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"stopReason": "end_turn",
					"usage": map[string]any{
						"inputTokens":       120,
						"outputTokens":      35,
						"cachedReadTokens":  400,
						"cachedWriteTokens": 15,
					},
				},
			})

		case "session/cancel":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			AppendTrace(tracePath, TraceEvent{Mode: "acp", PID: pid, Method: "session/cancel", SessionID: p.SessionID})

		case "session/close":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			AppendTrace(tracePath, TraceEvent{Mode: "acp", PID: pid, Method: "session/close", SessionID: p.SessionID})
			send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		}
	}
	return 0
}

func ReadTrace(t testing.TB, path string) []TraceEvent {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []TraceEvent
	for line := range strings.SplitSeq(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev TraceEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("bad trace line %q: %v", line, err)
		}
		out = append(out, ev)
	}
	return out
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}
