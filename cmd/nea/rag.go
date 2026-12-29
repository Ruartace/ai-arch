package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const ragEmbedURL = "http://127.0.0.1:18090"

const (
	ragMaxChunkRunes = 420
	ragOverlapRunes  = 60
	ragTopK          = 3
)

type ragChunk struct {
	Path string    `json:"path"`
	Idx  int       `json:"idx"`
	Text string    `json:"text"`
	Vec  []float32 `json:"vec"`
}

func ragIndexPath() string { return filepath.Join(dataDir(), "rag", "index.jsonl") }

func defaultRagDirs() []string {
	var cfg struct {
		Dirs []string `json:"dirs"`
	}
	if b, err := os.ReadFile(filepath.Join(configDir(), "rag.json")); err == nil {
		if json.Unmarshal(b, &cfg) == nil && len(cfg.Dirs) > 0 {
			return cfg.Dirs
		}
	}
	h, _ := os.UserHomeDir()
	return []string{filepath.Join(h, "devops"), filepath.Join(h, "Projects", "ai-arch", "docs")}
}

func collectRagFiles(dirs []string) []string {
	var out []string
	for _, d := range dirs {
		root := expandTilde(d)
		filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if e.IsDir() {
				if p != root && strings.HasPrefix(e.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			ext := strings.ToLower(filepath.Ext(p))
			if ext == ".md" || ext == ".txt" {
				out = append(out, p)
			}
			return nil
		})
	}
	return out
}

func chunkText(text string, maxRunes, overlap int) []string {
	r := []rune(strings.TrimSpace(text))
	if len(r) == 0 {
		return nil
	}
	if len(r) <= maxRunes {
		return []string{string(r)}
	}
	step := maxRunes - overlap
	if step <= 0 {
		step = maxRunes
	}
	var out []string
	for start := 0; start < len(r); start += step {
		end := start + maxRunes
		if end > len(r) {
			end = len(r)
		}
		out = append(out, string(r[start:end]))
		if end == len(r) {
			break
		}
	}
	return out
}

func normalizeVec(v []float32) []float32 {
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	if s == 0 {
		return v
	}
	n := float32(1 / math.Sqrt(s))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x * n
	}
	return out
}

func embedTexts(texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	const batch = 16
	for i := 0; i < len(texts); i += batch {
		end := i + batch
		if end > len(texts) {
			end = len(texts)
		}
		part := texts[i:end]
		body, _ := json.Marshal(map[string]any{"input": part, "model": "bge"})
		client := &http.Client{Timeout: 120 * time.Second}
		resp, err := client.Post(ragEmbedURL+"/v1/embeddings", "application/json", bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("embedding 服务不可用（systemctl --user start nea-embed）: %v", err)
		}
		rb, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var r struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			} `json:"data"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rb, &r); err != nil || len(r.Data) != len(part) {
			cut := len(rb)
			if cut > 200 {
				cut = 200
			}
			return nil, fmt.Errorf("embedding 响应异常: %s", string(rb[:cut]))
		}
		sort.Slice(r.Data, func(a, b int) bool { return r.Data[a].Index < r.Data[b].Index })
		for _, d := range r.Data {
			out = append(out, normalizeVec(d.Embedding))
		}
	}
	return out, nil
}

func loadRagIndex() ([]ragChunk, error) {
	f, err := os.Open(ragIndexPath())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []ragChunk
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		var c ragChunk
		if json.Unmarshal(sc.Bytes(), &c) == nil && len(c.Vec) > 0 {
			out = append(out, c)
		}
	}
	return out, nil
}

func ragIndex(args []string) {
	dirs := defaultRagDirs()
	if len(args) > 0 {
		dirs = args
	}
	files := collectRagFiles(dirs)
	if len(files) == 0 {
		fmt.Println("没有找到可索引的 .md/.txt 文件")
		return
	}
	start := time.Now()
	type loc struct {
		path string
		idx  int
	}
	var texts []string
	var locs []loc
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		s := string(b)
		if len(s) > 200*1024 {
			s = s[:200*1024]
		}
		for i, c := range chunkText(s, ragMaxChunkRunes, ragOverlapRunes) {
			texts = append(texts, c)
			locs = append(locs, loc{f, i})
		}
	}
	if len(texts) == 0 {
		fmt.Println("没有可索引的内容")
		return
	}
	fmt.Printf("索引 %d 个文件 → %d 个分块，embedding 中（%d 批）...\n", len(files), len(texts), (len(texts)+15)/16)
	vecs, err := embedTexts(texts)
	if err != nil {
		fmt.Println("失败:", err)
		os.Exit(1)
	}
	os.MkdirAll(filepath.Dir(ragIndexPath()), 0o755)
	f, err := os.Create(ragIndexPath())
	if err != nil {
		fmt.Println("写索引失败:", err)
		os.Exit(1)
	}
	w := bufio.NewWriter(f)
	for i := range texts {
		c := ragChunk{Path: locs[i].path, Idx: locs[i].idx, Text: texts[i], Vec: vecs[i]}
		b, _ := json.Marshal(c)
		w.Write(b)
		w.WriteByte('\n')
	}
	w.Flush()
	f.Close()
	fmt.Printf("索引完成：%d 块，用时 %s，存于 %s\n", len(texts), time.Since(start).Round(time.Millisecond), ragIndexPath())
}

func ragStatus() {
	chunks, err := loadRagIndex()
	if err != nil || len(chunks) == 0 {
		fmt.Println("(还没有索引，先跑: nea rag index)")
		return
	}
	st, _ := os.Stat(ragIndexPath())
	files := map[string]bool{}
	for _, c := range chunks {
		files[c.Path] = true
	}
	fmt.Printf("RAG 索引：%d 块 / %d 文件，维度 %d，更新于 %s\n", len(chunks), len(files), len(chunks[0].Vec), st.ModTime().Format("2006-01-02 15:04"))
}

func ragDisplayPath(p string) string {
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, h) {
		return "~" + p[len(h):]
	}
	return p
}

func ragAnswer(route string, question string) (string, error) {
	chunks, err := loadRagIndex()
	if err != nil || len(chunks) == 0 {
		return "", fmt.Errorf("还没有索引，先跑: nea rag index")
	}
	qv, err := embedTexts([]string{question})
	if err != nil {
		return "", err
	}
	q := qv[0]
	type scored struct {
		i int
		s float32
	}
	var ss []scored
	for i := range chunks {
		if len(chunks[i].Vec) != len(q) {
			continue
		}
		var s float32
		for j := range q {
			s += q[j] * chunks[i].Vec[j]
		}
		ss = append(ss, scored{i, s})
	}
	sort.Slice(ss, func(a, b int) bool { return ss[a].s > ss[b].s })
	if len(ss) == 0 {
		return "", fmt.Errorf("检索失败：索引维度与当前 embedding 模型不一致？请重建索引: nea rag index")
	}
	var sb strings.Builder
	sb.WriteString("下面是从本地资料检索到的片段：\n")
	for n := 0; n < ragTopK && n < len(ss); n++ {
		c := chunks[ss[n].i]
		fmt.Fprintf(&sb, "\n[%d] 来源：%s\n%s\n", n+1, ragDisplayPath(c.Path), c.Text)
	}
	fmt.Fprintf(&sb, "\n问题：%s\n请只依据上面的资料回答（中文简短）；资料不足就直说“资料里没有”。", question)
	msgs := []msg{{Role: "system", Content: systemPrompt()}, {Role: "user", Content: sb.String()}}
	return streamChat(msgs, route)
}

func ragQuery(route string, question string) {
	if strings.TrimSpace(question) == "" {
		fmt.Println("用法: nea rag \"问题\" | nea rag index [dir...] | nea rag status")
		return
	}
	if _, err := ragAnswer(route, question); err != nil {
		fmt.Println("[错误]", err)
		os.Exit(1)
	}
}
