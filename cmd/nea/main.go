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
	"syscall"
	"time"
	"unsafe"
)

const defaultGateway = "http://127.0.0.1:8787"

type msg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model    string `json:"model"`
	Messages []msg  `json:"messages"`
	Stream   bool   `json:"stream"`
}

type sseChunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func home() string {
	h, _ := os.UserHomeDir()
	return h
}

func configDir() string { return filepath.Join(home(), ".config", "nea") }
func dataDir() string   { return filepath.Join(home(), ".local", "share", "nea") }

func gatewayAddr() string {
	if v := os.Getenv("NEA_GATEWAY"); v != "" {
		return v
	}
	return defaultGateway
}

func gatewayURL() string {
	return strings.TrimRight(gatewayAddr(), "/") + "/v1/chat/completions"
}

func routeModel(route string) string {
	switch route {
	case "cloud":
		return "nea-cloud"
	case "local":
		return "nea-local"
	default:
		if strings.HasPrefix(route, "role:") {
			return "nea-role:" + strings.TrimPrefix(route, "role:")
		}
		return "nea-auto"
	}
}

func readFileOr(path, def string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return def
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return def
	}
	return s
}

func systemPrompt() string {
	p := readFileOr(filepath.Join(configDir(), "profile.md"), "你是 nea，用户的个人 AI 助手。用中文简短回答。")
	mem := strings.TrimSpace(readFileOr(filepath.Join(dataDir(), "memory.md"), ""))
	if mem != "" {
		p = strings.TrimSpace(p) + "\n\n[长期记忆]\n" + mem
	}
	return p
}

func remember(text string) error {
	os.MkdirAll(dataDir(), 0o755)
	f, err := os.OpenFile(filepath.Join(dataDir(), "memory.md"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "- %s %s\n", time.Now().Format("2006-01-02"), text)
	return err
}

func stdinIsTTY() bool {
	var t syscall.Termios
	_, _, errno := syscall.Syscall6(syscall.SYS_IOCTL, os.Stdin.Fd(), uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&t)), 0, 0, 0)
	return errno == 0
}

func errorHint(msg string) string {
	if strings.Contains(msg, "local unavailable") {
		return " （本地不可用：看 ~/.local/share/nea/llama-server.log；或临时用 nea -m cloud）"
	}
	if strings.Contains(msg, "budget exceeded") {
		return " （本月云预算到顶；可在 ~/.config/nea/nead.json 调 budget.monthly_cloud_token_limit）"
	}
	if strings.Contains(msg, "cloud not configured") {
		return " （在 ~/.config/nea/nead.json 填 cloud.base_url/model，并在 ~/.config/nea/env 写 NEA_CLOUD_KEY）"
	}
	return ""
}

func streamChat(messages []msg, route string) (string, error) {
	reqBody := chatRequest{Model: routeModel(route), Messages: messages, Stream: true}
	b, _ := json.Marshal(reqBody)
	client := &http.Client{}
	resp, err := client.Post(gatewayURL(), "application/json", bytes.NewReader(b))
	if err != nil {
		return "", fmt.Errorf("无法连接 nead（%s）: %v —— 试试: systemctl --user start nead", gatewayAddr(), err)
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
				return "", fmt.Errorf("nead: %s%s", e.Error.Message, errorHint(e.Error.Message))
			}
			if e.Detail != "" {
				return "", fmt.Errorf("nead: %s", e.Detail)
			}
		}
		if resp.StatusCode >= 400 {
			cut := len(rb)
			if cut > 200 {
				cut = 200
			}
			return "", fmt.Errorf("nead HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rb[:cut])))
		}
		var c struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(rb, &c) == nil && len(c.Choices) > 0 && c.Choices[0].Message.Content != "" {
			fmt.Println(c.Choices[0].Message.Content)
			return c.Choices[0].Message.Content, nil
		}
		return string(rb), nil
	}
	var sb strings.Builder
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			break
		}
		var ch sseChunk
		if json.Unmarshal([]byte(data), &ch) != nil {
			continue
		}
		if ch.Error != nil {
			return sb.String(), fmt.Errorf("nead: %s", ch.Error.Message)
		}
		if len(ch.Choices) > 0 {
			if d := ch.Choices[0].Delta.Content; d != "" {
				fmt.Print(d)
				sb.WriteString(d)
			}
		}
	}
	fmt.Println()
	return sb.String(), nil
}

func trimHistory(h []msg) []msg {
	const maxMsgs = 8
	const maxChars = 1200
	if len(h) > maxMsgs {
		h = h[len(h)-maxMsgs:]
	}
	total := 0
	for _, m := range h {
		total += len(m.Content)
	}
	for len(h) > 1 && total > maxChars {
		total -= len(h[0].Content)
		h = h[1:]
	}
	return h
}

func chatLoop(route string) {
	sys := systemPrompt()
	var history []msg
	in := bufio.NewScanner(os.Stdin)
	fmt.Println("nea chat — /clear 清空 /remember <文字> 写长期记忆 /exit 退出")
	for {
		fmt.Print("\n你> ")
		if !in.Scan() {
			fmt.Println()
			return
		}
		line := strings.TrimSpace(in.Text())
		if line == "" {
			continue
		}
		switch {
		case line == "/exit" || line == "/quit":
			return
		case line == "/clear":
			history = nil
			fmt.Println("(已清空本轮上下文)")
			continue
		case strings.HasPrefix(line, "/remember "):
			text := strings.TrimSpace(strings.TrimPrefix(line, "/remember "))
			if text != "" {
				if err := remember(text); err != nil {
					fmt.Println("写入失败:", err)
				} else {
					fmt.Println("(已记住)")
				}
			}
			continue
		}
		msgs := []msg{{Role: "system", Content: sys}}
		msgs = append(msgs, history...)
		msgs = append(msgs, msg{Role: "user", Content: line})
		fmt.Print("nea> ")
		reply, err := streamChat(msgs, route)
		if err != nil {
			fmt.Println("[错误]", err)
			continue
		}
		history = append(history, msg{Role: "user", Content: line}, msg{Role: "assistant", Content: reply})
		history = trimHistory(history)
	}
}

func oneShot(route string, parts []string) {
	instruction := strings.Join(parts, " ")
	var content string
	if !stdinIsTTY() {
		b, _ := io.ReadAll(os.Stdin)
		input := strings.TrimSpace(string(b))
		if instruction == "" {
			instruction = "请处理以下输入"
		}
		if input == "" {
			content = instruction
		} else {
			r := []rune(input)
			if len(r) > 600 {
				input = "（输入过长，已截断，仅保留末尾 600 字）\n" + string(r[len(r)-600:])
			}
			content = instruction + "\n\n---\n" + input
		}
	} else {
		if instruction == "" {
			fmt.Println("用法: nea [-m auto|local|cloud] \"问题\" | nea chat | nea remember \"文字\"")
			return
		}
		content = instruction
	}
	msgs := []msg{{Role: "system", Content: systemPrompt()}, {Role: "user", Content: content}}
	if _, err := streamChat(msgs, route); err != nil {
		fmt.Println("[错误]", err)
		os.Exit(1)
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		fmt.Println("用法: nea [-m auto|local|cloud] \"问题\" | nea chat | nea remember \"文字\" | nea do [-y] \"任务\" | nea undo [--list|--prune|id] | nea snapshot [--list] | nea rollback [-y] <id>")
		return
	}
	route := "auto"
	if len(args) >= 2 && args[0] == "-m" {
		route = args[1]
		args = args[2:]
		if len(args) == 0 {
			fmt.Println("用法: nea [-m auto|local|cloud | -r 角色] \"问题\"")
			return
		}
	}
	if len(args) >= 2 && args[0] == "-r" {
		route = "role:" + args[1]
		args = args[2:]
		if len(args) == 0 {
			fmt.Println("用法: nea [-m auto|local|cloud | -r 角色] \"问题\"")
			return
		}
	}
	switch args[0] {
	case "chat":
		if len(args) >= 3 {
			switch args[1] {
			case "-m":
				route = args[2]
			case "-r":
				route = "role:" + args[2]
			}
		}
		chatLoop(route)
	case "remember":
		text := strings.Join(args[1:], " ")
		if text == "" {
			fmt.Println("用法: nea remember \"要记住的事\"")
			return
		}
		if err := remember(text); err != nil {
			fmt.Println("写入失败:", err)
			os.Exit(1)
		}
		fmt.Println("(已记住)")
	case "do":
		yes := false
		var parts []string
		rest := args[1:]
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-y", "--yes":
				yes = true
			case "-m":
				if i+1 < len(rest) {
					route = rest[i+1]
					i++
				}
			case "-r":
				if i+1 < len(rest) {
					route = "role:" + rest[i+1]
					i++
				}
			default:
				parts = append(parts, rest[i])
			}
		}
		agentRun(route, strings.Join(parts, " "), yes)
	case "undo":
		runUndo(args[1:])
	case "snapshot":
		runSnapshot(args[1:])
	case "rollback":
		runRollback(args[1:])
	case "stats":
		runStats(args[1:])
	case "doctor":
		runDoctor(args[1:])
	case "rag":
		if len(args) >= 2 && args[1] == "index" {
			ragIndex(args[2:])
		} else if len(args) >= 2 && args[1] == "status" {
			ragStatus()
		} else {
			ragQuery(route, strings.Join(args[1:], " "))
		}
	case "queue":
		runQueue(args[1:])
	case "worker":
		runWorker(args[1:])
	default:
		oneShot(route, args)
	}
}
