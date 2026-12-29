package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	agentMaxSteps   = 6
	maxToolChars    = 2000
	maxReadBytes    = 64 * 1024
	agentLogFile    = "agent-log.jsonl"
)

type apiToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type apiMessage struct {
	Role       string        `json:"role"`
	Content    any           `json:"content"`
	ToolCalls  []apiToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
}

type agentReq struct {
	Model       string           `json:"model"`
	Messages    []apiMessage     `json:"messages"`
	Tools       []map[string]any `json:"tools"`
	Stream      bool             `json:"stream"`
	Temperature float64          `json:"temperature"`
}

type agentResp struct {
	Choices []struct {
		Message apiMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func agentTools() []map[string]any {
	return []map[string]any{
		{
			"type": "function",
			"function": map[string]any{
				"name":        "fs_list",
				"description": "List files and directories at a path. Read-only.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string", "description": "Directory path, ~ allowed"},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "fs_read",
				"description": "Read a text file (max 2000 chars returned). Read-only.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string", "description": "File path, ~ allowed"},
					},
					"required": []string{"path"},
				},
			},
		},
	}
}

func expandTilde(p string) string {
	if p == "~" {
		h, _ := os.UserHomeDir()
		return h
	}
	if strings.HasPrefix(p, "~/") {
		h, _ := os.UserHomeDir()
		return filepath.Join(h, p[2:])
	}
	return p
}

func isSensitivePath(abs string) bool {
	deny := []string{"/.ssh", "/.gnupg", "/.config/nea/env", "/.local/share/nea/", "/id_rsa", "/id_ed25519", ".pem"}
	for _, d := range deny {
		if strings.Contains(abs, d) {
			return true
		}
	}
	return false
}

func toolFSList(args map[string]any) (string, error) {
	p, _ := args["path"].(string)
	if p == "" {
		p = "~"
	}
	abs, err := filepath.Abs(expandTilde(p))
	if err != nil {
		return "", err
	}
	if isSensitivePath(abs) {
		return "", fmt.Errorf("sensitive path denied: %s", abs)
	}
	ents, err := os.ReadDir(abs)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	for i, e := range ents {
		if i >= 100 {
			sb.WriteString("... (more entries omitted)\n")
			break
		}
		kind := "f"
		if e.IsDir() {
			kind = "d"
		}
		var size int64
		if info, err := e.Info(); err == nil {
			size = info.Size()
		}
		fmt.Fprintf(&sb, "%s %10d %s\n", kind, size, e.Name())
	}
	return sb.String(), nil
}

func toolFSRead(args map[string]any) (string, error) {
	p, _ := args["path"].(string)
	if p == "" {
		return "", fmt.Errorf("path required")
	}
	abs, err := filepath.Abs(expandTilde(p))
	if err != nil {
		return "", err
	}
	if isSensitivePath(abs) {
		return "", fmt.Errorf("sensitive path denied: %s", abs)
	}
	f, err := os.Open(abs)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, maxReadBytes))
	s := string(b)
	r := []rune(s)
	if len(r) > maxToolChars {
		s = string(r[:maxToolChars]) + fmt.Sprintf("\n(truncated, file read %d bytes)", len(b))
	}
	return s, nil
}

func runTool(name, rawArgs string) string {
	var m map[string]any
	if rawArgs != "" {
		if err := json.Unmarshal([]byte(rawArgs), &m); err != nil {
			return "ERROR: bad arguments json: " + err.Error()
		}
	}
	var out string
	var err error
	switch name {
	case "fs_list":
		out, err = toolFSList(m)
	case "fs_read":
		out, err = toolFSRead(m)
	default:
		err = fmt.Errorf("unknown tool: %s", name)
	}
	if err != nil {
		return fmt.Sprintf("ERROR: %v. Hint: check the path and retry with an exact existing path.", err)
	}
	return out
}

func logAgent(entry map[string]any) {
	entry["ts"] = time.Now().Format(time.RFC3339)
	os.MkdirAll(dataDir(), 0o755)
	f, err := os.OpenFile(filepath.Join(dataDir(), agentLogFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(entry)
	f.Write(append(b, '\n'))
}

func agentRun(route string, task string) {
	if task == "" {
		fmt.Println("用法: nea do [-m auto|local|cloud] \"任务描述\"")
		return
	}
	msgs := []apiMessage{
		{Role: "system", Content: systemPrompt()},
		{Role: "user", Content: task},
	}
	tools := agentTools()
	for step := 1; step <= agentMaxSteps; step++ {
		req := agentReq{Model: routeModel(route), Messages: msgs, Tools: tools, Stream: false, Temperature: 0}
		b, _ := json.Marshal(req)
		resp, err := http.Post(gatewayURL(), "application/json", bytes.NewReader(b))
		if err != nil {
			fmt.Println("[错误] 连不上 nead:", err)
			return
		}
		rb, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var ar agentResp
		if err := json.Unmarshal(rb, &ar); err != nil {
			fmt.Println("[错误] 响应解析失败:", err, string(rb))
			return
		}
		if ar.Error != nil {
			fmt.Println("[错误]", ar.Error.Message)
			return
		}
		if len(ar.Choices) == 0 {
			fmt.Println("[错误] 空响应:", string(rb))
			return
		}
		m := ar.Choices[0].Message
		if len(m.ToolCalls) == 0 {
			if c, ok := m.Content.(string); ok {
				fmt.Println(c)
			} else {
				fmt.Println("(空)")
			}
			logAgent(map[string]any{"type": "final", "steps": step})
			return
		}
		msgs = append(msgs, apiMessage{Role: "assistant", Content: m.Content, ToolCalls: m.ToolCalls})
		for _, tc := range m.ToolCalls {
			fmt.Printf("[step %d] %s %s → ", step, tc.Function.Name, tc.Function.Arguments)
			out := runTool(tc.Function.Name, tc.Function.Arguments)
			short := strings.ReplaceAll(out, "\n", " ⏎ ")
			if r := []rune(short); len(r) > 60 {
				short = string(r[:60]) + "…"
			}
			fmt.Println(short)
			logAgent(map[string]any{"type": "tool", "step": step, "name": tc.Function.Name, "args": tc.Function.Arguments, "out_len": len(out)})
			msgs = append(msgs, apiMessage{Role: "tool", ToolCallID: tc.ID, Content: out})
		}
	}
	fmt.Println("[达到步数上限，停]")
	logAgent(map[string]any{"type": "max_steps"})
}
