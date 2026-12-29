package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ---------- config ----------

type LocalCfg struct {
	LlamaServer     string   `json:"llama_server"`
	Model           string   `json:"model"`
	Port            int      `json:"port"`
	ExtraArgs       []string `json:"extra_args"`
	DisableThinking bool     `json:"disable_thinking"`
	MaxTokens       int      `json:"max_tokens"`
	IdleTimeoutMin  int      `json:"idle_timeout_min"`
	StartTimeoutSec int      `json:"start_timeout_sec"`
}

type CloudCfg struct {
	BaseURL   string `json:"base_url"`
	Model     string `json:"model"`
	APIKeyEnv string `json:"api_key_env"`
}

type BudgetCfg struct {
	MonthlyCloudTokenLimit int64 `json:"monthly_cloud_token_limit"`
}

type AutoCfg struct {
	CloudWhenCharsOver int `json:"cloud_when_chars_over"`
}

type RoleCfg struct {
	SystemSuffix string `json:"system_suffix"`
	Route        string `json:"route"`
	MaxTokens    int    `json:"max_tokens"`
}

type Config struct {
	Listen  string             `json:"listen"`
	DataDir string             `json:"data_dir"`
	Local   LocalCfg           `json:"local"`
	Cloud   CloudCfg           `json:"cloud"`
	Budget  BudgetCfg          `json:"budget"`
	Auto    AutoCfg            `json:"auto"`
	Roles   map[string]RoleCfg `json:"roles"`
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

func loadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg := &Config{}
	if err := json.Unmarshal(b, cfg); err != nil {
		return nil, err
	}
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:8787"
	}
	if cfg.Local.Port == 0 {
		cfg.Local.Port = 8080
	}
	if cfg.Local.MaxTokens == 0 {
		cfg.Local.MaxTokens = 384
	}
	if cfg.Local.IdleTimeoutMin == 0 {
		cfg.Local.IdleTimeoutMin = 10
	}
	if cfg.Local.StartTimeoutSec == 0 {
		cfg.Local.StartTimeoutSec = 120
	}
	if cfg.Cloud.APIKeyEnv == "" {
		cfg.Cloud.APIKeyEnv = "NEA_CLOUD_KEY"
	}
	if cfg.Auto.CloudWhenCharsOver == 0 {
		cfg.Auto.CloudWhenCharsOver = 1200
	}
	if cfg.DataDir == "" {
		h, _ := os.UserHomeDir()
		cfg.DataDir = filepath.Join(h, ".local", "share", "nea")
	}
	cfg.DataDir = expandHome(cfg.DataDir)
	cfg.Local.LlamaServer = expandHome(cfg.Local.LlamaServer)
	cfg.Local.Model = expandHome(cfg.Local.Model)
	return cfg, nil
}

// ---------- local llama-server manager ----------

type procHandle struct {
	cmd  *exec.Cmd
	done chan struct{}
}

type LocalManager struct {
	cfg      *Config
	logPath  string
	mu       sync.Mutex
	p        *procHandle
	lastUsed time.Time
}

func newLocalManager(cfg *Config) *LocalManager {
	return &LocalManager{cfg: cfg, logPath: filepath.Join(cfg.DataDir, "llama-server.log")}
}

func (m *LocalManager) base() string {
	return fmt.Sprintf("http://127.0.0.1:%d", m.cfg.Local.Port)
}

func (m *LocalManager) healthy() bool {
	c := &http.Client{Timeout: 1500 * time.Millisecond}
	r, err := c.Get(m.base() + "/health")
	if err != nil {
		return false
	}
	defer r.Body.Close()
	io.Copy(io.Discard, r.Body)
	return r.StatusCode == 200
}

func (m *LocalManager) Up() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.healthy()
}

// Ensure makes sure llama-server is running and ready, spawning it if needed.
func (m *LocalManager) Ensure() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.healthy() {
		m.lastUsed = time.Now()
		return nil
	}
	if m.p == nil {
		if _, err := os.Stat(m.cfg.Local.LlamaServer); err != nil {
			return fmt.Errorf("llama-server not found: %s (build it: bash scripts/bootstrap.sh)", m.cfg.Local.LlamaServer)
		}
		if _, err := os.Stat(m.cfg.Local.Model); err != nil {
			return fmt.Errorf("model not found: %s (run: ai-models list)", m.cfg.Local.Model)
		}
		lf, err := os.OpenFile(m.logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		args := []string{"-m", m.cfg.Local.Model, "--host", "127.0.0.1", "--port", fmt.Sprint(m.cfg.Local.Port)}
		args = append(args, m.cfg.Local.ExtraArgs...)
		c := exec.Command(m.cfg.Local.LlamaServer, args...)
		c.Stdout = lf
		c.Stderr = lf
		if err := c.Start(); err != nil {
			lf.Close()
			return err
		}
		p := &procHandle{cmd: c, done: make(chan struct{})}
		m.p = p
		go func() {
			c.Wait()
			lf.Close()
			close(p.done)
			m.mu.Lock()
			if m.p == p {
				m.p = nil
			}
			m.mu.Unlock()
		}()
		log.Printf("local: started llama-server pid=%d", c.Process.Pid)
	}
	p := m.p
	deadline := time.Now().Add(time.Duration(m.cfg.Local.StartTimeoutSec) * time.Second)
	for {
		select {
		case <-p.done:
			return errors.New("llama-server exited during startup (see llama-server.log)")
		default:
		}
		if m.healthy() {
			m.lastUsed = time.Now()
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("llama-server start timeout")
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (m *LocalManager) stopLocked() {
	p := m.p
	if p == nil || p.cmd.Process == nil {
		return
	}
	p.cmd.Process.Signal(syscall.SIGTERM)
	go func() {
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			p.cmd.Process.Kill()
		}
	}()
	log.Printf("local: stop requested pid=%d", p.cmd.Process.Pid)
}

func (m *LocalManager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked()
}

// HardKill kills any llama-server serving our model (managed or orphaned) and clears state.
func (m *LocalManager) HardKill() {
	if m.cfg.Local.Model != "" {
		exec.Command("pkill", "-f", m.cfg.Local.Model).Run()
	}
	m.mu.Lock()
	p := m.p
	m.p = nil
	m.mu.Unlock()
	if p != nil {
		<-p.done
	}
}

func (m *LocalManager) Janitor(stop <-chan struct{}) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			m.mu.Lock()
			if m.p != nil && time.Since(m.lastUsed) > time.Duration(m.cfg.Local.IdleTimeoutMin)*time.Minute {
				log.Printf("local: idle for %s, stopping", time.Since(m.lastUsed).Round(time.Second))
				m.stopLocked()
			}
			m.mu.Unlock()
		}
	}
}

// ---------- usage store ----------

type usageRec struct {
	TS               string `json:"ts"`
	Route            string `json:"route"`
	Model            string `json:"model"`
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
}

type usageStore struct {
	mu   sync.Mutex
	path string
}

func newUsageStore(dataDir string) *usageStore {
	return &usageStore{path: filepath.Join(dataDir, "usage.jsonl")}
}

func (u *usageStore) Append(rec usageRec) {
	u.mu.Lock()
	defer u.mu.Unlock()
	f, err := os.OpenFile(u.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("usage: write failed: %v", err)
		return
	}
	defer f.Close()
	b, _ := json.Marshal(rec)
	f.Write(append(b, '\n'))
}

func (u *usageStore) MonthCloudTokens() int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	f, err := os.Open(u.path)
	if err != nil {
		return 0
	}
	defer f.Close()
	prefix := time.Now().Format("2006-01")
	var total int64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r usageRec
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		if r.Route == "cloud" && strings.HasPrefix(r.TS, prefix) {
			total += int64(r.PromptTokens + r.CompletionTokens)
		}
	}
	return total
}

// ---------- server ----------

type usageBlock struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

type usageWrap struct {
	Usage *usageBlock `json:"usage"`
}

type server struct {
	cfg         *Config
	lm          *LocalManager
	usage       *usageStore
	client      *http.Client
	cloudClient *http.Client
	apiKey      string
}

func (s *server) cloudReady() bool { return s.apiKey != "" && s.cfg.Cloud.BaseURL != "" }

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"message": msg, "type": "nea_gateway_error"},
	})
}

func (s *server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"ok":                      true,
		"local_up":                s.lm.Up(),
		"cloud_ready":             s.cloudReady(),
		"cloud_base_set":          s.cfg.Cloud.BaseURL != "",
		"cloud_key_set":           s.apiKey != "",
		"cloud_tokens_this_month": s.usage.MonthCloudTokens(),
	})
}

func promptChars(req map[string]any) int {
	total := 0
	msgs, _ := req["messages"].([]any)
	for _, m := range msgs {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		switch c := mm["content"].(type) {
		case string:
			total += len([]rune(c))
		case []any:
			for _, part := range c {
				if pm, ok := part.(map[string]any); ok {
					if t, ok := pm["text"].(string); ok {
						total += len([]rune(t))
					}
				}
			}
		}
	}
	return total
}

func appendSystemSuffix(req map[string]any, suffix string) {
	msgs, _ := req["messages"].([]any)
	for i, m := range msgs {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		if r, _ := mm["role"].(string); r == "system" {
			if c, ok := mm["content"].(string); ok {
				mm["content"] = c + "\n\n" + suffix
			} else {
				mm["content"] = suffix
			}
			msgs[i] = mm
			req["messages"] = msgs
			return
		}
	}
	req["messages"] = append([]any{map[string]any{"role": "system", "content": suffix}}, msgs...)
}

func (s *server) chat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	model, _ := req["model"].(string)
	route := "auto"
	switch model {
	case "nea-local":
		route = "local"
	case "nea-cloud":
		route = "cloud"
	}
	var roleCfg *RoleCfg
	if strings.HasPrefix(model, "nea-role:") {
		name := strings.TrimPrefix(model, "nea-role:")
		if rc, ok := s.cfg.Roles[name]; ok {
			c := rc
			roleCfg = &c
			if c.Route != "" {
				route = c.Route
			}
		} else {
			writeErr(w, http.StatusBadRequest, "unknown role: "+name)
			return
		}
	}
	stream, _ := req["stream"].(bool)
	if roleCfg != nil {
		if roleCfg.SystemSuffix != "" {
			appendSystemSuffix(req, roleCfg.SystemSuffix)
		}
		if roleCfg.MaxTokens > 0 {
			if _, ok := req["max_tokens"]; !ok {
				req["max_tokens"] = roleCfg.MaxTokens
			}
		}
	}

	resolved := ""
	pc := promptChars(req)
	if route == "cloud" {
		resolved = "cloud"
	} else if route == "auto" && s.cloudReady() && s.cfg.Auto.CloudWhenCharsOver > 0 && pc > s.cfg.Auto.CloudWhenCharsOver {
		log.Printf("auto: prompt %d chars > %d, routing to cloud", pc, s.cfg.Auto.CloudWhenCharsOver)
		resolved = "cloud"
	} else if err := s.lm.Ensure(); err == nil {
		resolved = "local"
	} else if route == "auto" && s.cloudReady() {
		log.Printf("auto: local unavailable (%v), falling back to cloud", err)
		resolved = "cloud"
	} else {
		writeErr(w, http.StatusBadGateway, "local unavailable: "+err.Error())
		return
	}

	if resolved == "cloud" {
		if !s.cloudReady() {
			writeErr(w, http.StatusServiceUnavailable, "cloud not configured: set cloud.base_url/model in nead.json and NEA_CLOUD_KEY in env")
			return
		}
		if lim := s.cfg.Budget.MonthlyCloudTokenLimit; lim > 0 {
			if used := s.usage.MonthCloudTokens(); used >= lim {
				writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("budget exceeded: %d/%d cloud tokens this month", used, lim))
				return
			}
		}
	}

	var url, authHeader string
	if resolved == "local" {
		req["model"] = "nea-local"
		if s.cfg.Local.DisableThinking {
			if _, ok := req["chat_template_kwargs"]; !ok {
				req["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
			}
		}
		if _, ok := req["max_tokens"]; !ok {
			req["max_tokens"] = s.cfg.Local.MaxTokens
		}
		if stream {
			if _, ok := req["stream_options"]; !ok {
				req["stream_options"] = map[string]any{"include_usage": true}
			}
		}
		url = s.lm.base() + "/v1/chat/completions"
	} else {
		if s.cfg.Cloud.Model != "" {
			req["model"] = s.cfg.Cloud.Model
		}
		url = strings.TrimRight(s.cfg.Cloud.BaseURL, "/") + "/chat/completions"
		authHeader = "Bearer " + s.apiKey
		if stream {
			if _, ok := req["stream_options"]; !ok {
				req["stream_options"] = map[string]any{"include_usage": true}
			}
		}
	}

	upBody, _ := json.Marshal(req)
	doUpstream := func() (*http.Response, error) {
		hreq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(upBody))
		if err != nil {
			return nil, err
		}
		hreq.Header.Set("Content-Type", "application/json")
		if authHeader != "" {
			hreq.Header.Set("Authorization", authHeader)
		}
		if resolved == "cloud" {
			return s.cloudClient.Do(hreq)
		}
		return s.client.Do(hreq)
	}
	resp, err := doUpstream()
	if err != nil {
		writeErr(w, http.StatusBadGateway, "upstream: "+err.Error())
		return
	}
	if resolved == "local" && resp.StatusCode >= 500 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if strings.Contains(string(errBody), "Compute error") {
			log.Printf("local: compute error (vulkan?), hard-killing llama-server and retrying once")
			s.lm.HardKill()
			if eerr := s.lm.Ensure(); eerr != nil {
				writeErr(w, http.StatusBadGateway, "local restart failed: "+eerr.Error())
				return
			}
			resp, err = doUpstream()
			if err != nil {
				writeErr(w, http.StatusBadGateway, "upstream retry: "+err.Error())
				return
			}
		} else {
			w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
			w.WriteHeader(resp.StatusCode)
			w.Write(errBody)
			return
		}
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(resp.StatusCode)

	pt, ctok := 0, 0
	if strings.Contains(ct, "text/event-stream") {
		fl, _ := w.(http.Flusher)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			w.Write([]byte(line + "\n"))
			if fl != nil {
				fl.Flush()
			}
			if strings.HasPrefix(line, "data: ") {
				data := strings.TrimPrefix(line, "data: ")
				if strings.Contains(data, "\"usage\"") {
					var wrap usageWrap
					if json.Unmarshal([]byte(data), &wrap) == nil && wrap.Usage != nil {
						pt, ctok = wrap.Usage.PromptTokens, wrap.Usage.CompletionTokens
					}
				}
			}
		}
	} else {
		rb, _ := io.ReadAll(resp.Body)
		w.Write(rb)
		var wrap usageWrap
		if json.Unmarshal(rb, &wrap) == nil && wrap.Usage != nil {
			pt, ctok = wrap.Usage.PromptTokens, wrap.Usage.CompletionTokens
		}
	}

	if pt > 0 || ctok > 0 {
		s.usage.Append(usageRec{
			TS:               time.Now().Format(time.RFC3339),
			Route:            resolved,
			Model:            model,
			PromptTokens:     pt,
			CompletionTokens: ctok,
		})
	}
	log.Printf("chat route=%s status=%d stream=%v pt=%d ct=%d", resolved, resp.StatusCode, stream, pt, ctok)
}

func main() {
	confPath := os.Getenv("NEA_CONFIG")
	if confPath == "" {
		h, _ := os.UserHomeDir()
		confPath = filepath.Join(h, ".config", "nea", "nead.json")
	}
	cfg, err := loadConfig(confPath)
	if err != nil {
		log.Fatalf("config %s: %v", confPath, err)
	}
	os.MkdirAll(cfg.DataDir, 0o755)
	lm := newLocalManager(cfg)
	us := newUsageStore(cfg.DataDir)
	cloudClient := &http.Client{
		Transport: &http.Transport{
			ResponseHeaderTimeout: 90 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConnsPerHost:   4,
		},
	}
	s := &server{cfg: cfg, lm: lm, usage: us, client: &http.Client{}, cloudClient: cloudClient, apiKey: os.Getenv(cfg.Cloud.APIKeyEnv)}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.healthz)
	mux.HandleFunc("/v1/chat/completions", s.chat)

	stop := make(chan struct{})
	go lm.Janitor(stop)

	srv := &http.Server{Addr: cfg.Listen, Handler: mux}
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		log.Printf("shutting down")
		lm.Stop()
		close(stop)
		srv.Close()
		os.Exit(0)
	}()
	log.Printf("nead listening on %s (local llama-server :%d)", cfg.Listen, cfg.Local.Port)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
