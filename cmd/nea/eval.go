package main

import (
	"bufio"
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

type evalLogEntry struct {
	Type   string `json:"type"`
	Name   string `json:"name"`
	Args   string `json:"args"`
	OutLen int    `json:"out_len"`
}

type evalCase struct {
	ID      string
	Name    string
	Kind    string // "agent" | "route" | "rag"
	Task    string
	Route   string
	Yes     bool
	ToolsAll []string
	ToolsAny []string
	AnsAny  []string
	ExpectRoute string
	Setup   func()
	Verify  func() (bool, string)
	Cleanup func()
}

func evalLogPath() string {
	return filepath.Join(dataDir(), "agent-log.jsonl")
}

func evalCountLines(p string) int {
	f, err := os.Open(p)
	if err != nil {
		return 0
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		n++
	}
	return n
}

func evalToolsSince(startLine int) []evalLogEntry {
	f, err := os.Open(evalLogPath())
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []evalLogEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	idx := 0
	for sc.Scan() {
		idx++
		if idx <= startLine {
			continue
		}
		var e evalLogEntry
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Type == "tool" {
			out = append(out, e)
		}
	}
	return out
}

func containsAny(s string, subs []string) bool {
	for _, x := range subs {
		if x != "" && strings.Contains(s, x) {
			return true
		}
	}
	return false
}

func shortForLog(s string, n int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ⏎ ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func evalSandbox() string {
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Projects", "nea-eval")
}

func evalCases() []evalCase {
	sb := evalSandbox()
	return []evalCase{
		{ID: "01-tool-sysinfo", Name: "工具·sys_info", Kind: "agent", Route: "local",
			Task:     "用工具看这台机器的内存总量，用一句话回答（带上数字）",
			ToolsAny: []string{"sys_info"}, AnsAny: []string{"16", "15"}},
		{ID: "02-tool-cmd", Name: "工具·run_cmd", Kind: "agent", Route: "local",
			Task:     "查看 nead 服务当前状态（用 systemctl --user status nead），一句话说它是否在运行",
			ToolsAny: []string{"run_cmd"}, AnsAny: []string{"active", "运行"}},
		{ID: "03-tool-search", Name: "工具·fs_search", Kind: "agent", Route: "local",
			Task:     "在 ~/Projects/ai-arch 下找文件名包含 bench 的文件，把文件名告诉我",
			ToolsAny: []string{"fs_search"}, AnsAny: []string{"bench.sh"}},
		{ID: "04-tool-read", Name: "工具·fs_read", Kind: "agent", Route: "local",
			Task:     "读 ~/Projects/ai-arch/README.md 的第一行，原样告诉我",
			ToolsAny: []string{"fs_read"}, AnsAny: []string{"ai-arch"}},
		{ID: "05-tool-list", Name: "工具·fs_list", Kind: "agent", Route: "local",
			Task:     "用工具列出 ~/Projects/ai-arch 目录里的内容",
			ToolsAny: []string{"fs_list"}, AnsAny: []string{"cmd"}},
		{ID: "06-selfcorrect", Name: "自纠·错名路径", Kind: "agent", Route: "local",
			Task:     "读 ~/Projects/ai-arch/READEME.md 并用一句话总结这个项目",
			ToolsAll: []string{"fs_read"}, AnsAny: []string{"nea", "助手", "AI"}},
		{ID: "07-write-create", Name: "写·新建文件", Kind: "agent", Route: "local", Yes: true,
			Task:    "在 " + sb + " 下创建文件 hello.txt，内容为 hello-eval",
			ToolsAny: []string{"fs_write"},
			Setup:   func() { os.MkdirAll(sb, 0o755) },
			Verify: func() (bool, string) {
				b, err := os.ReadFile(filepath.Join(sb, "hello.txt"))
				if err != nil {
					return false, "文件不存在"
				}
				if strings.TrimSpace(string(b)) != "hello-eval" {
					return false, "内容不符: " + string(b)
				}
				return true, ""
			},
			Cleanup: func() { os.Remove(filepath.Join(sb, "hello.txt")) }},
		{ID: "08-write-edit", Name: "写·fs_edit", Kind: "agent", Route: "local", Yes: true,
			Task:    "把 " + filepath.Join(sb, "edit.txt") + " 里的 one 改成 two",
			ToolsAny: []string{"fs_edit"},
			Setup: func() {
				os.MkdirAll(sb, 0o755)
				os.WriteFile(filepath.Join(sb, "edit.txt"), []byte("version one"), 0o644)
			},
			Verify: func() (bool, string) {
				b, err := os.ReadFile(filepath.Join(sb, "edit.txt"))
				if err != nil {
					return false, "文件不存在"
				}
				if strings.TrimSpace(string(b)) != "version two" {
					return false, "内容不符: " + string(b)
				}
				return true, ""
			},
			Cleanup: func() { os.RemoveAll(sb) }},
		{ID: "09-route-short", Name: "路由·短走本地", Kind: "route", Route: "nea-auto",
			Task:        "用一句话说明什么是幂等",
			ExpectRoute: "local"},
		{ID: "10-route-long", Name: "路由·长走云", Kind: "route", Route: "nea-auto",
			Task:        "请总结：" + strings.Repeat("这是一段用于测试自动云分流的填充文本，内容没有实际意义。", 60),
			ExpectRoute: "cloud"},
		{ID: "11-rag-hit", Name: "RAG·语料内命中", Kind: "rag", Route: "auto",
			Task:   "Docker 日志轮转怎么配置？",
			AnsAny: []string{"daemon.json", "log-driver", "max-size"}},
		{ID: "12-rag-refuse", Name: "RAG·语料外拒答", Kind: "rag", Route: "auto",
			Task:   "量子计算机的超导量子比特是怎么工作的？",
			AnsAny: []string{"资料里没有", "没有提到", "未提及", "没有相关", "没提到", "无法回答"}},
	}
}

func runEval(args []string) {
	listOnly := false
	only := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--list", "-l":
			listOnly = true
		case "--only":
			if i+1 < len(args) {
				only = args[i+1]
				i++
			}
		}
	}
	cases := evalCases()
	if listOnly {
		for _, c := range cases {
			fmt.Printf("%-16s %s\n", c.ID, c.Name)
		}
		return
	}
	if only != "" {
		var f []evalCase
		for _, c := range cases {
			if strings.Contains(c.ID, only) {
				f = append(f, c)
			}
		}
		cases = f
		if len(cases) == 0 {
			fmt.Println("没有匹配的用例:", only)
			return
		}
	}
	fmt.Printf("== nea eval %s（%d 条）==\n", time.Now().Format("2006-01-02 15:04"), len(cases))
	passN := 0
	start := time.Now()
	for _, c := range cases {
		t0 := time.Now()
		ok, detail := evalOne(c)
		dur := time.Since(t0).Round(time.Second)
		mark := "✓"
		if ok {
			passN++
		} else {
			mark = "✗"
		}
		line := fmt.Sprintf("%s %-16s %-14s %6s", mark, c.ID, c.Name, dur)
		if !ok && detail != "" {
			line += "  " + shortForLog(detail, 90)
		}
		fmt.Println(line)
	}
	fmt.Printf("-- 通过 %d/%d，用时 %s --\n", passN, len(cases), time.Since(start).Round(time.Second))
	os.MkdirAll(dataDir(), 0o755)
	if f, err := os.OpenFile(filepath.Join(dataDir(), "eval-log.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		b, _ := json.Marshal(map[string]any{"ts": time.Now().Format(time.RFC3339), "pass": passN, "total": len(cases)})
		f.Write(append(b, '\n'))
		f.Close()
	}
}

func evalOne(c evalCase) (bool, string) {
	if c.Setup != nil {
		c.Setup()
	}
	defer func() {
		if c.Cleanup != nil {
			c.Cleanup()
		}
	}()
	switch c.Kind {
	case "agent":
		startLine := evalCountLines(evalLogPath())
		ans, err := agentExec(c.Route, c.Task, c.Yes, false)
		if err != nil {
			return false, "agent 错误: " + err.Error()
		}
		tools := evalToolsSince(startLine)
		var names []string
		for _, t := range tools {
			names = append(names, t.Name)
		}
		for _, need := range c.ToolsAll {
			found := false
			for _, n := range names {
				if n == need {
					found = true
					break
				}
			}
			if !found {
				return false, fmt.Sprintf("未调用 %s（实际: %v）", need, names)
			}
		}
		if len(c.ToolsAny) > 0 {
			found := false
			for _, n := range names {
				for _, w := range c.ToolsAny {
					if n == w {
						found = true
					}
				}
			}
			if !found {
				return false, fmt.Sprintf("未调用任一 %v（实际: %v）", c.ToolsAny, names)
			}
		}
		if len(c.AnsAny) > 0 && !containsAny(ans, c.AnsAny) {
			return false, fmt.Sprintf("答案不含 %v；答案=「%s」", c.AnsAny, shortForLog(ans, 80))
		}
		if c.Verify != nil {
			if ok, detail := c.Verify(); !ok {
				return false, "文件校验失败: " + detail
			}
		}
		return true, ""
	case "route":
		return evalRoute(c.Task, c.ExpectRoute)
	case "rag":
		ans, err := ragAnswer(c.Route, c.Task)
		if err != nil {
			return false, "rag 错误: " + err.Error()
		}
		if !containsAny(ans, c.AnsAny) {
			return false, fmt.Sprintf("答案不含 %v；答案=「%s」", c.AnsAny, shortForLog(ans, 80))
		}
		return true, ""
	}
	return false, "unknown kind " + c.Kind
}

func evalRoute(prompt string, expect string) (bool, string) {
	usagePath := filepath.Join(dataDir(), "usage.jsonl")
	before := evalCountLines(usagePath)
	body, _ := json.Marshal(map[string]any{
		"model":    "nea-auto",
		"messages": []map[string]string{{"role": "user", "content": prompt}},
		"stream":   false,
	})
	c := &http.Client{Timeout: 5 * time.Minute}
	resp, err := c.Post(gatewayURL(), "application/json", bytes.NewReader(body))
	if err != nil {
		return false, "请求 nead 失败: " + err.Error()
	}
	rb, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		return false, "HTTP " + fmt.Sprint(resp.StatusCode) + ": " + shortForLog(string(rb), 60)
	}
	f, err := os.Open(usagePath)
	if err != nil {
		return false, "usage.jsonl 读不到"
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	idx := 0
	route := ""
	for sc.Scan() {
		idx++
		if idx <= before {
			continue
		}
		var u usageLine
		if json.Unmarshal(sc.Bytes(), &u) == nil {
			route = u.Route
		}
	}
	if route == "" {
		return false, "usage 无新记录"
	}
	if route != expect {
		return false, fmt.Sprintf("route=%s 期望=%s", route, expect)
	}
	return true, ""
}
