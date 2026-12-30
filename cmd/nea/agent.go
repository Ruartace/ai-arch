package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	agentMaxSteps = 8
	maxToolChars  = 1200
	maxReadBytes  = 64 * 1024
	agentLogFile  = "agent-log.jsonl"
)

const agentPolicy = "\n\n[agent 规则] 工具报错不要放弃、别反问用户，按错误提示（含 Did you mean/父目录列表）重试；改文件优先 fs_edit，整文件 fs_write，删用 fs_trash（都能 nea undo）；查状态用 run_cmd；用户给了路径就用它别换成~；没调工具别声称做了。"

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
	t := func(name, desc string, props map[string]any, req ...string) map[string]any {
		params := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			params["required"] = req
		}
		return map[string]any{"type": "function", "function": map[string]any{
			"name": name, "description": desc, "parameters": params,
		}}
	}
	return []map[string]any{
		t("fs_list", "List a directory (read-only).",
			map[string]any{"path": map[string]any{"type": "string"}}, "path"),
		t("fs_read", "Read a text file (read-only, truncated).",
			map[string]any{"path": map[string]any{"type": "string"}}, "path"),
		t("fs_search", "Find file names containing pattern under a directory (read-only).",
			map[string]any{"path": map[string]any{"type": "string", "description": "root dir, default ~; use the user's dir"},
				"pattern": map[string]any{"type": "string"}}, "pattern"),
		t("sys_info", "System info: load/memory/disk (read-only).", map[string]any{}),
		t("fs_write", "Write whole file inside workspace roots (~/Projects); undoable.",
			map[string]any{"path": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}}, "path", "content"),
		t("fs_edit", "Replace one unique old text with new in a file (prefer for edits); undoable.",
			map[string]any{"path": map[string]any{"type": "string"}, "old": map[string]any{"type": "string"}, "new": map[string]any{"type": "string"}}, "path", "old", "new"),
		t("fs_trash", "Move file/dir to undoable trash (workspace roots only).",
			map[string]any{"path": map[string]any{"type": "string"}}, "path"),
		t("run_cmd", "Run whitelisted read-only cmd argv (no shell): systemctl --user status <unit> | --failed, free -h, df -h, uname -a, ip addr, ss -tlnp, ps aux, git status/log/diff.",
			map[string]any{"argv": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}, "argv"),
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
	if strings.HasPrefix(p, "~") && len(p) > 1 {
		h, _ := os.UserHomeDir()
		return filepath.Join(h, p[1:])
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
		if os.IsNotExist(err) {
			return "", fmt.Errorf("no such directory: %s%s", abs, parentListingHint(abs))
		}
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
		if os.IsNotExist(err) {
			return "", fmt.Errorf("no such file: %s%s", abs, parentListingHint(abs))
		}
		return "", err
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, maxReadBytes))
	return string(b), nil
}

func cropRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + fmt.Sprintf("\n(truncated; total %d chars)", len(r))
}

func humanBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func utsString(arr []int8) string {
	bs := make([]byte, 0, len(arr))
	for _, c := range arr {
		if c == 0 {
			break
		}
		bs = append(bs, byte(c))
	}
	return string(bs)
}

func toolSysInfo(args map[string]any) (string, error) {
	var b strings.Builder
	if h, err := os.Hostname(); err == nil {
		fmt.Fprintf(&b, "hostname: %s\n", h)
	}
	var u syscall.Utsname
	if syscall.Uname(&u) == nil {
		fmt.Fprintf(&b, "kernel: %s %s\n", utsString(u.Sysname[:]), utsString(u.Release[:]))
	}
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) > 0 {
			if secs, err := strconv.ParseFloat(fields[0], 64); err == nil {
				fmt.Fprintf(&b, "uptime: %s\n", time.Duration(secs*float64(time.Second)).Round(time.Second))
			}
		}
	}
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) >= 3 {
			fmt.Fprintf(&b, "load: %s %s %s\n", fields[0], fields[1], fields[2])
		}
	}
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		var total, avail string
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "MemTotal:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					total = fields[1] + " kB"
				}
			}
			if strings.HasPrefix(line, "MemAvailable:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					avail = fields[1] + " kB"
				}
			}
		}
		fmt.Fprintf(&b, "mem: total %s, available %s\n", total, avail)
	}
	for _, mp := range []string{"/", "/home"} {
		var st syscall.Statfs_t
		if err := syscall.Statfs(mp, &st); err == nil {
			total := uint64(st.Blocks) * uint64(st.Bsize)
			free := uint64(st.Bavail) * uint64(st.Bsize)
			fmt.Fprintf(&b, "disk %s: total %s, free %s\n", mp, humanBytes(total), humanBytes(free))
		}
	}
	fmt.Fprintf(&b, "cpu: %d cores\n", runtime.NumCPU())
	return b.String(), nil
}

func levenshtein(a, b string) int {
	la, lb := len(a), len(b)
	prev := make([]int, lb+1)
	cur := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		cur[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			m := prev[j] + 1
			if v := cur[j-1] + 1; v < m {
				m = v
			}
			if v := prev[j-1] + cost; v < m {
				m = v
			}
			cur[j] = m
		}
		prev, cur = cur, prev
	}
	return prev[lb]
}

func parentListingHint(abs string) string {
	dir := filepath.Dir(abs)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	baseLower := strings.ToLower(filepath.Base(abs))
	best, bestD := "", 1<<30
	var names []string
	for _, e := range ents {
		n := e.Name()
		if d := levenshtein(baseLower, strings.ToLower(n)); d < bestD {
			bestD, best = d, n
		}
		names = append(names, n)
		if len(names) >= 15 {
			names = append(names, "...")
			break
		}
	}
	if len(names) == 0 {
		return ""
	}
	msg := fmt.Sprintf(" (parent dir %s contains: %s)", dir, strings.Join(names, ", "))
	if best != "" && bestD <= 3 {
		msg += fmt.Sprintf(" Did you mean: %s?", filepath.Join(dir, best))
	}
	return msg
}

func toolFSSearch(args map[string]any) (string, error) {
	root, _ := args["path"].(string)
	if strings.TrimSpace(root) == "" {
		root = "~"
	}
	pattern, _ := args["pattern"].(string)
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return "", fmt.Errorf("pattern required")
	}
	abs, err := filepath.Abs(expandTilde(root))
	if err != nil {
		return "", err
	}
	if isSensitivePath(abs) {
		return "", fmt.Errorf("sensitive path denied: %s", abs)
	}
	st, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("no such directory: %s%s", abs, parentListingHint(abs))
		}
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("not a directory: %s", abs)
	}
	needle := strings.ToLower(pattern)
	skipDirs := map[string]bool{
		".git": true, "node_modules": true, ".cache": true, ".venv": true,
		"venv": true, "__pycache__": true, ".npm": true, ".mozilla": true, ".local": true,
	}
	const maxResults = 40
	const maxVisited = 20000
	var out []string
	visited := 0
	truncated := false
	_ = filepath.WalkDir(abs, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if isSensitivePath(p) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		visited++
		if visited > maxVisited {
			truncated = true
			return filepath.SkipAll
		}
		if d.IsDir() {
			if p != abs && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.Contains(strings.ToLower(d.Name()), needle) {
			rel, rerr := filepath.Rel(abs, p)
			if rerr != nil {
				rel = p
			}
			out = append(out, filepath.Join(strings.TrimRight(root, "/"), rel))
			if len(out) >= maxResults {
				truncated = true
				return filepath.SkipAll
			}
		}
		return nil
	})
	if len(out) == 0 {
		return fmt.Sprintf("no matches for %q under %s (visited %d entries)", pattern, root, visited), nil
	}
	sort.Slice(out, func(i, j int) bool {
		di, dj := strings.Count(out[i], "/"), strings.Count(out[j], "/")
		if di != dj {
			return di < dj
		}
		return len(out[i]) < len(out[j])
	})
	msg := strings.Join(out, "\n")
	if truncated {
		msg += fmt.Sprintf("\n(... results truncated: %d shown, visited %d entries)", len(out), visited)
	}
	return msg, nil
}

type agentCfg struct {
	WriteRoots    []string `json:"write_roots"`
	MaxSteps      int      `json:"max_steps"`
	MaxStepsCloud int      `json:"max_steps_cloud"`
}

func agentStepLimit(route string) int {
	limit := agentMaxSteps
	cloudLimit := 16
	if b, err := os.ReadFile(filepath.Join(configDir(), "agent.json")); err == nil {
		var c agentCfg
		if json.Unmarshal(b, &c) == nil {
			if c.MaxSteps > 0 {
				limit = c.MaxSteps
			}
			if c.MaxStepsCloud > 0 {
				cloudLimit = c.MaxStepsCloud
			}
		}
	}
	if route == "cloud" {
		limit = cloudLimit
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 30 {
		limit = 30
	}
	return limit
}

func writeRoots() []string {
	h, _ := os.UserHomeDir()
	raw := []string{filepath.Join(h, "Projects")}
	if b, err := os.ReadFile(filepath.Join(configDir(), "agent.json")); err == nil {
		var c agentCfg
		if json.Unmarshal(b, &c) == nil && len(c.WriteRoots) > 0 {
			raw = raw[:0]
			for _, r := range c.WriteRoots {
				raw = append(raw, expandTilde(r))
			}
		}
	}
	var out []string
	for _, r := range raw {
		if a, err := filepath.Abs(r); err == nil {
			out = append(out, a)
		} else {
			out = append(out, r)
		}
	}
	return out
}

func writeAllowed(abs string) error {
	probe := abs
	for {
		if _, err := os.Lstat(probe); err == nil {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	resolved := abs
	if r, err := filepath.EvalSymlinks(probe); err == nil {
		if rest, rerr := filepath.Rel(probe, abs); rerr == nil {
			resolved = filepath.Join(r, rest)
		}
	}
	for _, root := range writeRoots() {
		rel, err := filepath.Rel(root, resolved)
		if err != nil {
			continue
		}
		if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			continue
		}
		return nil
	}
	return fmt.Errorf("write denied: %s is outside allowed roots (%s)", abs, strings.Join(writeRoots(), ", "))
}

func isWriteTool(name string) bool {
	return name == "fs_write" || name == "fs_edit" || name == "fs_trash"
}

func toolFSWrite(args map[string]any) (string, error) {
	p, _ := args["path"].(string)
	content, _ := args["content"].(string)
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("path required")
	}
	if len(content) > 64*1024 {
		return "", fmt.Errorf("content too large (%d bytes > 64KB)", len(content))
	}
	abs, err := filepath.Abs(expandTilde(p))
	if err != nil {
		return "", err
	}
	if isSensitivePath(abs) {
		return "", fmt.Errorf("sensitive path denied: %s", abs)
	}
	if err := writeAllowed(abs); err != nil {
		return "", err
	}
	if st, err := os.Stat(abs); err == nil && st.IsDir() {
		return "", fmt.Errorf("is a directory: %s", abs)
	}
	meta, err := createTxnForWrite(abs)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return "", err
	}
	mode := os.FileMode(0o644)
	if meta.PrevExisted && meta.PrevMode != 0 {
		mode = os.FileMode(meta.PrevMode)
	}
	if err := atomicWrite(abs, []byte(content), mode); err != nil {
		return "", err
	}
	return fmt.Sprintf("OK: wrote %s (%d bytes, txn=%s). Undo anytime with: nea undo", abs, len(content), meta.ID), nil
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	os.MkdirAll(filepath.Dir(path), 0o755)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".nea-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func toolFSEdit(args map[string]any) (string, error) {
	p, _ := args["path"].(string)
	oldText, _ := args["old"].(string)
	newText, _ := args["new"].(string)
	if strings.TrimSpace(p) == "" || oldText == "" {
		return "", fmt.Errorf("path and non-empty old required")
	}
	abs, err := filepath.Abs(expandTilde(p))
	if err != nil {
		return "", err
	}
	if isSensitivePath(abs) {
		return "", fmt.Errorf("sensitive path denied: %s", abs)
	}
	if err := writeAllowed(abs); err != nil {
		return "", err
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("no such file: %s%s", abs, parentListingHint(abs))
		}
		return "", err
	}
	if len(b) > maxReadBytes {
		return "", fmt.Errorf("file too large to edit (>64KB): %s", abs)
	}
	s := string(b)
	cnt := strings.Count(s, oldText)
	if cnt == 0 {
		return "", fmt.Errorf("old text not found in %s (read the file first and copy the exact text)", abs)
	}
	if cnt > 1 {
		return "", fmt.Errorf("old text appears %d times in %s; include more context so it is unique", cnt, abs)
	}
	ns := strings.Replace(s, oldText, newText, 1)
	if len(ns) > 64*1024 {
		return "", fmt.Errorf("result too large (>64KB)")
	}
	meta, err := createTxnForWrite(abs)
	if err != nil {
		return "", err
	}
	mode := os.FileMode(0o644)
	if meta.PrevExisted && meta.PrevMode != 0 {
		mode = os.FileMode(meta.PrevMode)
	}
	if err := atomicWrite(abs, []byte(ns), mode); err != nil {
		return "", err
	}
	return fmt.Sprintf("OK: edited %s (1 replacement, txn=%s). Undo with: nea undo", abs, meta.ID), nil
}

func toolFSTrash(args map[string]any) (string, error) {
	p, _ := args["path"].(string)
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("path required")
	}
	abs, err := filepath.Abs(expandTilde(p))
	if err != nil {
		return "", err
	}
	if isSensitivePath(abs) {
		return "", fmt.Errorf("sensitive path denied: %s", abs)
	}
	if err := writeAllowed(abs); err != nil {
		return "", err
	}
	st, err := os.Lstat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("no such file: %s%s", abs, parentListingHint(abs))
		}
		return "", err
	}
	if st.IsDir() {
		for _, root := range writeRoots() {
			if abs == root {
				return "", fmt.Errorf("refusing to trash an allowed root itself: %s", abs)
			}
		}
	}
	meta, err := createTxnForTrash(abs)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("OK: moved %s to trash (txn=%s). Undo with: nea undo", abs, meta.ID), nil
}

var defaultCmdAllow = []string{
	"systemctl status *",
	"systemctl --user status *",
	"systemctl --failed *",
	"systemctl --user list-units *",
	"systemctl --user is-active *",
	"uname *",
	"uptime",
	"free -h",
	"df -h *",
	"lsblk",
	"ip addr",
	"ip route",
	"ss -tlnp",
	"ps aux",
	"git status *",
	"git log *",
	"git diff *",
}

func cmdAllowList() []string {
	var cfg struct {
		CmdAllow []string `json:"cmd_allow"`
	}
	if b, err := os.ReadFile(filepath.Join(configDir(), "agent.json")); err == nil {
		if json.Unmarshal(b, &cfg) == nil && len(cfg.CmdAllow) > 0 {
			return cfg.CmdAllow
		}
	}
	return defaultCmdAllow
}

func cmdAllowed(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if strings.ContainsAny(argv[0], "/\\") {
		return false
	}
	for _, entry := range cmdAllowList() {
		toks := strings.Fields(entry)
		if len(toks) == 0 {
			continue
		}
		wild := toks[len(toks)-1] == "*"
		need := toks
		if wild {
			need = toks[:len(toks)-1]
		}
		if len(argv) < len(need) {
			continue
		}
		ok := true
		for i := range need {
			if argv[i] != need[i] {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if wild || len(argv) == len(need) {
			return true
		}
	}
	return false
}

func toolRunCmd(args map[string]any) (string, error) {
	rawArr, _ := args["argv"].([]any)
	var argv []string
	for _, item := range rawArr {
		if s, ok := item.(string); ok {
			argv = append(argv, s)
		}
	}
	if len(argv) == 0 {
		return "", fmt.Errorf("argv required, e.g. [\"systemctl\",\"--user\",\"status\",\"nead\"]")
	}
	if !cmdAllowed(argv) {
		return "", fmt.Errorf("command not allowed: %v (only whitelisted read-only commands, e.g. systemctl --user status <unit>, free -h, df -h, ip addr)", argv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if h, err := os.UserHomeDir(); err == nil {
		cmd.Dir = h
	}
	out, err := cmd.CombinedOutput()
	s := string(out)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("command timeout after 20s: %v", argv)
		}
		return cropRunes(s, maxToolChars) + "\n(exit error: " + err.Error() + ")", nil
	}
	if strings.TrimSpace(s) == "" {
		return "(no output)", nil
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
	case "fs_search":
		out, err = toolFSSearch(m)
	case "sys_info":
		out, err = toolSysInfo(m)
	case "fs_write":
		out, err = toolFSWrite(m)
	case "fs_edit":
		out, err = toolFSEdit(m)
	case "fs_trash":
		out, err = toolFSTrash(m)
	case "run_cmd":
		out, err = toolRunCmd(m)
	default:
		err = fmt.Errorf("unknown tool: %s", name)
	}
	if err != nil {
		hint := "Hint: check the arguments and retry."
		if strings.Contains(err.Error(), "no such file") || strings.Contains(err.Error(), "not exist") {
			hint = "Hint: path not found. Use fs_search or fs_list to locate it, then retry with an exact path."
		}
		return fmt.Sprintf("ERROR: %v. %s [下一步：按提示调用工具重试（如 fs_read 正确路径 / fs_search），不要询问用户]", err, hint)
	}
	return cropRunes(out, maxToolChars)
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

// parsePseudoToolCall 容错：小模型有时把工具调用写成普通文本 JSON，
// 这里识别并转成真正的 tool call 继续执行。
func parsePseudoToolCall(content string) (string, string, bool) {
	i := strings.Index(content, "{")
	j := strings.LastIndex(content, "}")
	if i < 0 || j <= i {
		return "", "", false
	}
	var probe struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if json.Unmarshal([]byte(content[i:j+1]), &probe) != nil || probe.Name == "" {
		return "", "", false
	}
	switch probe.Name {
	case "fs_list", "fs_read", "fs_search", "sys_info", "fs_write", "fs_edit", "fs_trash", "run_cmd":
	default:
		return "", "", false
	}
	args := "{}"
	if len(probe.Arguments) > 0 {
		if probe.Arguments[0] == '"' {
			var s string
			if json.Unmarshal(probe.Arguments, &s) == nil {
				args = s
			}
		} else {
			args = string(probe.Arguments)
		}
	}
	return probe.Name, args, true
}

func agentRun(route string, task string, yes bool) {
	if task == "" {
		fmt.Println("用法: nea do [-y] [-m auto|local|cloud] \"任务描述\"")
		return
	}
	if _, err := agentExec(route, task, yes, true); err != nil {
		fmt.Println("[错误]", err.Error()+errorHint(err.Error()))
	}
}

func agentExec(route string, task string, yes bool, verbose bool) (string, error) {
	msgs := []apiMessage{
		{Role: "system", Content: systemPrompt() + agentPolicy},
		{Role: "user", Content: task},
	}
	return agentLoopCore(route, msgs, yes, verbose, verbose, "")
}

func isJunkAnswer(s string) bool {
	t := strings.TrimSpace(s)
	t = strings.NewReplacer("＜", "<", "＞", ">", "\u200b", "", "\n", "").Replace(t)
	if t == "" || t == "(空)" {
		return true
	}
	return len(t) <= 24 && strings.Contains(t, "tool_call")
}

// streamAgentStep 发一次流式请求：verbose 时边收边打印正文，并聚合 tool_calls。
func streamAgentStep(route string, msgs []apiMessage, tools []map[string]any, printAnswer bool, answerPrefix string) (string, []apiToolCall, error) {
	req := agentReq{Model: routeModel(route), Messages: msgs, Tools: tools, Stream: true, Temperature: 0}
	b, _ := json.Marshal(req)
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Post(gatewayURL(), "application/json", bytes.NewReader(b))
	if err != nil {
		return "", nil, fmt.Errorf("连不上 nead: %v —— 试试: systemctl --user start nead", err)
	}
	defer resp.Body.Close()
	if !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		rb, _ := io.ReadAll(resp.Body)
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			Detail string `json:"detail"`
		}
		if json.Unmarshal(rb, &e) == nil {
			if e.Error.Message != "" {
				return "", nil, fmt.Errorf("nead: %s", e.Error.Message)
			}
			if e.Detail != "" {
				return "", nil, fmt.Errorf("nead: %s", e.Detail)
			}
		}
		if resp.StatusCode >= 400 {
			return "", nil, fmt.Errorf("nead HTTP %d: %s", resp.StatusCode, shortForLog(string(rb), 120))
		}
		var c struct {
			Choices []struct {
				Message apiMessage `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(rb, &c) == nil && len(c.Choices) > 0 {
			m := c.Choices[0].Message
			content := ""
			if s, ok := m.Content.(string); ok {
				content = s
			}
			if printAnswer && content != "" {
				fmt.Print(answerPrefix + content + "\n")
			}
			return content, m.ToolCalls, nil
		}
		return string(rb), nil, nil
	}
	var content strings.Builder
	tcMap := map[int]*apiToolCall{}
	printed := false
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			break
		}
		var ch struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(data), &ch) != nil {
			continue
		}
		if ch.Error != nil {
			return content.String(), nil, fmt.Errorf("nead: %s", ch.Error.Message)
		}
		if len(ch.Choices) == 0 {
			continue
		}
		d := ch.Choices[0].Delta
		if d.Content != "" {
			content.WriteString(d.Content)
			if printAnswer {
				if !printed {
					fmt.Print(answerPrefix)
					printed = true
				}
				fmt.Print(d.Content)
			}
		}
		for _, tc := range d.ToolCalls {
			cur, ok := tcMap[tc.Index]
			if !ok {
				cur = &apiToolCall{Type: "function"}
				tcMap[tc.Index] = cur
			}
			if tc.ID != "" {
				cur.ID = tc.ID
			}
			cur.Function.Name += tc.Function.Name
			cur.Function.Arguments += tc.Function.Arguments
		}
	}
	if printAnswer && printed {
		fmt.Println()
	}
	var tcs []apiToolCall
	for i := 0; ; i++ {
		cur, ok := tcMap[i]
		if !ok {
			break
		}
		if cur.ID == "" {
			cur.ID = fmt.Sprintf("call-%d", i)
		}
		tcs = append(tcs, *cur)
	}
	return content.String(), tcs, nil
}

// agentLoopCore 是带工具的多步循环：msgs 为完整对话起点（含 system/history/user）。
// answerPrefix 为流式正文前缀（chat 用 "nea> "，do 用 ""）。
func agentLoopCore(route string, msgs []apiMessage, yes bool, showTools bool, printAnswer bool, answerPrefix string) (string, error) {
	var ttyReader *bufio.Reader
	tools := agentTools()
	limit := agentStepLimit(route)
	for step := 1; step <= limit; step++ {
		content, tcs, err := streamAgentStep(route, msgs, tools, printAnswer, answerPrefix)
		if err != nil {
			return "", err
		}
		if len(tcs) == 0 {
			if name, args, ok2 := parsePseudoToolCall(content); ok2 {
				logAgent(map[string]any{"type": "pseudo_tool_call", "step": step, "name": name})
				tc := apiToolCall{ID: fmt.Sprintf("pseudo-%d", step), Type: "function"}
				tc.Function.Name = name
				tc.Function.Arguments = args
				tcs = []apiToolCall{tc}
				content = ""
			}
		}
		if len(tcs) == 0 {
			answer := content
			if strings.TrimSpace(answer) == "" {
				answer = "(空)"
			}
			if isJunkAnswer(answer) && step < limit {
				logAgent(map[string]any{"type": "junk_retry", "step": step})
				msgs = append(msgs,
					apiMessage{Role: "assistant", Content: answer},
					apiMessage{Role: "user", Content: "（格式错误：不要输出 <tool_call> 之类的标签字样。请直接给出最终答案，或发起工具调用。）"},
				)
				continue
			}
			logAgent(map[string]any{"type": "final", "steps": step})
			return answer, nil
		}
		msgs = append(msgs, apiMessage{Role: "assistant", Content: content, ToolCalls: tcs})
		for _, tc := range tcs {
			argPreview := tc.Function.Arguments
			if r := []rune(argPreview); len(r) > 120 {
				argPreview = string(r[:120]) + "…"
			}
			if showTools {
				fmt.Printf("[step %d] %s %s → ", step, tc.Function.Name, argPreview)
			}
			var out string
			if isWriteTool(tc.Function.Name) && !yes {
				if stdinIsTTY() {
					if ttyReader == nil {
						ttyReader = bufio.NewReader(os.Stdin)
					}
					fmt.Printf("\n  写操作预览：%s %s\n确认执行？[y/N] ", tc.Function.Name, argPreview)
					ans, _ := ttyReader.ReadString('\n')
					ans = strings.ToLower(strings.TrimSpace(ans))
					if ans == "y" || ans == "yes" {
						out = runTool(tc.Function.Name, tc.Function.Arguments)
					} else {
						out = "ERROR: user denied this write operation. Do not retry it."
					}
				} else {
					out = "ERROR: write tool requires confirmation. Non-interactive mode: ask the user to rerun with -y or do it interactively."
				}
			} else {
				out = runTool(tc.Function.Name, tc.Function.Arguments)
			}
			short := strings.ReplaceAll(out, "\n", " ⏎ ")
			if r := []rune(short); len(r) > 60 {
				short = string(r[:60]) + "…"
			}
			if showTools {
				fmt.Println(short)
			}
			logAgent(map[string]any{"type": "tool", "step": step, "name": tc.Function.Name, "args": tc.Function.Arguments, "out_len": len(out)})
			msgs = append(msgs, apiMessage{Role: "tool", ToolCallID: tc.ID, Content: out})
		}
	}
	if showTools {
		fmt.Println("[达到步数上限，停]")
	}
	logAgent(map[string]any{"type": "max_steps"})
	return "", fmt.Errorf("达到步数上限 (%d)", limit)
}

// chatAgentTurn 是 chat 的一轮：带工具、带历史（历史只含对话文本，不含中间工具消息）。
func chatAgentTurn(route string, history []msg, line string) (string, error) {
	msgs := []apiMessage{{Role: "system", Content: systemPrompt() + agentPolicy}}
	for _, h := range history {
		msgs = append(msgs, apiMessage{Role: h.Role, Content: h.Content})
	}
	msgs = append(msgs, apiMessage{Role: "user", Content: line})
	return agentLoopCore(route, msgs, false, false, true, "nea> ")
}
