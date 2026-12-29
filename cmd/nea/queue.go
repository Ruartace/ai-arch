package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type queueTask struct {
	ID         string `json:"id"`
	Task       string `json:"task"`
	Route      string `json:"route,omitempty"`
	Created    string `json:"created"`
	Status     string `json:"status"`
	Started    string `json:"started,omitempty"`
	Finished   string `json:"finished,omitempty"`
	Error      string `json:"error,omitempty"`
	ResultFile string `json:"result_file,omitempty"`
}

func queueDir() string        { return filepath.Join(dataDir(), "queue") }
func queueFile() string       { return filepath.Join(queueDir(), "queue.jsonl") }
func queueResultsDir() string { return filepath.Join(queueDir(), "results") }

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func loadQueue() []queueTask {
	b, err := os.ReadFile(queueFile())
	if err != nil {
		return nil
	}
	var out []queueTask
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var t queueTask
		if json.Unmarshal([]byte(line), &t) == nil && t.ID != "" {
			out = append(out, t)
		}
	}
	return out
}

func saveQueue(tasks []queueTask) error {
	os.MkdirAll(queueDir(), 0o755)
	tmp := queueFile() + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		b, _ := json.Marshal(t)
		f.Write(b)
		f.Write([]byte("\n"))
	}
	f.Close()
	return os.Rename(tmp, queueFile())
}

func runQueue(args []string) {
	if len(args) == 0 {
		fmt.Println("用法: nea queue add [-m route] [-r 角色] \"任务\" | nea queue list | nea queue run [--allow-write]")
		return
	}
	switch args[0] {
	case "add":
		route := ""
		var parts []string
		rest := args[1:]
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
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
		taskText := strings.TrimSpace(strings.Join(parts, " "))
		if taskText == "" {
			fmt.Println("任务内容为空")
			return
		}
		tasks := loadQueue()
		now := time.Now()
		id := fmt.Sprintf("%s-%03d", now.Format("20060102-150405"), now.Nanosecond()/1e6)
		for _, t := range tasks {
			if t.ID == id {
				id += "b"
			}
		}
		t := queueTask{ID: id, Task: taskText, Route: route, Created: now.Format(time.RFC3339), Status: "pending"}
		tasks = append(tasks, t)
		if err := saveQueue(tasks); err != nil {
			fmt.Println("写入队列失败:", err)
			os.Exit(1)
		}
		fmt.Printf("已入队 %s：%s\n", t.ID, t.Task)
	case "list", "ls":
		tasks := loadQueue()
		if len(tasks) == 0 {
			fmt.Println("(队列为空)")
			return
		}
		for _, t := range tasks {
			line := fmt.Sprintf("%s  %-7s  %-6s  %s", t.ID, t.Status, t.Route, truncRunes(t.Task, 50))
			if t.ResultFile != "" {
				line += "  → " + t.ResultFile
			}
			if t.Error != "" {
				line += "  ERR: " + truncRunes(t.Error, 40)
			}
			fmt.Println(line)
		}
	case "run":
		runWorker(append([]string{"--once"}, args[1:]...))
	default:
		fmt.Println("用法: nea queue add ... | nea queue list | nea queue run [--allow-write]")
	}
}

func runWorker(args []string) {
	once := false
	allowWrite := false
	interval := 30
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--once":
			once = true
		case "--allow-write":
			allowWrite = true
		case "--interval":
			if i+1 < len(args) {
				fmt.Sscanf(args[i+1], "%d", &interval)
				i++
			}
		}
	}
	if interval < 1 {
		interval = 1
	}
	os.MkdirAll(queueDir(), 0o755)
	lockPath := filepath.Join(queueDir(), "worker.lock")
	for {
		if info, err := os.Stat(lockPath); err == nil {
			if time.Since(info.ModTime()) < 2*time.Hour {
				fmt.Println("已有 worker 在运行（worker.lock）；若确认没有，删掉锁文件再试")
				return
			}
			os.Remove(lockPath)
		}
		if err := os.WriteFile(lockPath, []byte(fmt.Sprintf("pid=%d\n", os.Getpid())), 0o644); err != nil {
			fmt.Println("取锁失败:", err)
			return
		}
		drainQueue(allowWrite)
		os.Remove(lockPath)
		if once {
			return
		}
		time.Sleep(time.Duration(interval) * time.Second)
	}
}

func drainQueue(allowWrite bool) int {
	processed := 0
	for {
		tasks := loadQueue()
		idx := -1
		for i, t := range tasks {
			if t.Status == "pending" {
				idx = i
				break
			}
		}
		if idx == -1 {
			return processed
		}
		t := tasks[idx]
		t.Status = "running"
		t.Started = time.Now().Format(time.RFC3339)
		tasks[idx] = t
		saveQueue(tasks)
		fmt.Printf("[queue] 开始 %s：%s\n", t.ID, truncRunes(t.Task, 40))
		route := t.Route
		if route == "" {
			route = "auto"
		}
		answer, err := agentExec(route, t.Task, allowWrite, false)
		t.Finished = time.Now().Format(time.RFC3339)
		if err != nil {
			t.Status = "failed"
			t.Error = err.Error()
			fmt.Printf("[queue] 失败 %s：%v\n", t.ID, err)
		} else {
			t.Status = "done"
			os.MkdirAll(queueResultsDir(), 0o755)
			rf := filepath.Join(queueResultsDir(), t.ID+".md")
			content := fmt.Sprintf("# 队列任务 %s\n\n- 任务：%s\n- 路由：%s\n- 完成：%s\n\n---\n\n%s\n", t.ID, t.Task, route, t.Finished, answer)
			if werr := os.WriteFile(rf, []byte(content), 0o644); werr == nil {
				t.ResultFile = rf
			}
			fmt.Printf("[queue] 完成 %s（答案 %d 字，结果 %s）\n", t.ID, len([]rune(answer)), rf)
		}
		tasks2 := loadQueue()
		for i := range tasks2 {
			if tasks2[i].ID == t.ID {
				tasks2[i] = t
				break
			}
		}
		saveQueue(tasks2)
		processed++
	}
}
